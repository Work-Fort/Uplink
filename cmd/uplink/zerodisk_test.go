// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/infra/cfworkertest"
	"github.com/Work-Fort/Uplink/internal/infra/dbtest"
)

// snapshot describes everything below root. A file that came and went again still
// shows, in the time of its directory.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	must(t, filepath.WalkDir(root, func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		out[name] = fmt.Sprintf("%s, %d bytes, changed %s", info.Mode(), info.Size(), info.ModTime().Format(time.RFC3339Nano))
		return nil
	}))
	return out
}

// With PostgreSQL and an object store, the daemon keeps nothing on the disk of its
// host. Not parallel: it changes the environment and the working directory.
func TestCloudModeZeroHostDisk(t *testing.T) {
	db := dbtest.Postgres(t)
	root := t.TempDir()
	dir := func(name string) string {
		p := filepath.Join(root, name)
		must(t, os.Mkdir(p, 0o700))
		return p
	}
	// The test's own files are written before anything is read-only.
	d := newDaemon(t, db, dir("secrets"))
	s3, secret := d.objectStore(), cfworkertest.Secret(db)
	must(t, os.WriteFile(filepath.Join(d.cfg.SecretsDir, "cf-main"), []byte(secret), 0o600))
	for _, name := range []string{"TMPDIR", "TEMP", "TMP", "HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME"} {
		t.Setenv(name, dir(name))
	}
	t.Chdir(dir("work")) // for relative paths
	chmod := func(mode fs.FileMode) {
		must(t, filepath.WalkDir(root, func(name string, e fs.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				err = os.Chmod(name, mode)
			}
			return err
		}))
	}
	t.Cleanup(func() { chmod(0o700) })
	chmod(0o500)
	// Root writes in spite of the modes, and only this finds it.
	before := snapshot(t, root)

	d.start()
	for path, want := range map[string]int{"/v1/health": 204, "/ui/health": 200, "/v1/files": 404} {
		if res, err := d.request("GET", path, "", nil); err != nil || res.code != want {
			t.Errorf("%s: %d, %v", path, res.code, err)
		}
	}
	in := d.admin("201", "POST", "/v1/providers", obj{"name": "In", "adapter_kind": "PROVIDER_ADAPTER_KIND_CLOUDFLARE_EMAIL_WORKER", "credential_ref": "cf-main", "enabled": true})["id"].(string)
	dom := d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com", "outbound_connection_id": d.provider("mail-main"), "inbound_connection_id": in})["id"].(string)
	id := d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Team", "mailbox_class": "MAILBOX_CLASS_HUMAN", "addresses": []string{"team@example.com"}})["id"].(string)
	sender := d.admin("201", "POST", "/v1/sender-identities", obj{"domain_id": dom, "address": "team@example.com", "mailbox_id": id, "enabled": true})["id"].(string)
	// These read and replace the shared policy.
	d.allow("writer", id, "uplink:mailbox:read", "uplink:mailbox:draft")
	d.allow("keeper", "", "uplink:quarantine:manage")

	drafts := "/v1/mailboxes/" + id + "/drafts"
	draft := d.as("writer", "201", "POST", drafts, obj{"sender_identity_id": sender, "to": []obj{{"address": "kim@example.org"}}, "subject": "Plans", "body_text": "Hello"})
	d.attach(s3.Server, "writer", drafts+"/"+draft["id"].(string), "1", strings.Repeat("synthetic file\n", 64<<10))
	stored := len(s3.Keys())
	if stored == 0 {
		t.Error("the file isn't in the object store")
	}

	// The domain isn't verified, so this goes to the quarantine. It is large enough
	// that something which spools large bodies would.
	raw := []byte(inbound + strings.Repeat("line\r\n", 200<<10))
	if got := d.webhook("/v1/webhooks/inbound/"+in, cfworkertest.Sign(secret, "event-0000000000000001", time.Now(), "kim@example.org", "team@example.com", raw), raw); got != 200 {
		t.Fatalf("inbound: %d", got)
	}
	var items []any
	for deadline := time.Now().Add(15 * time.Second); len(items) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the mail doesn't arrive")
		}
		items, _ = d.as("keeper", "200", "GET", "/v1/quarantine", nil)["items"].([]any)
	}
	d.as("keeper", "200", "GET", "/v1/quarantine/"+items[0].(obj)["id"].(string), nil)
	if len(s3.Keys()) <= stored {
		t.Error("the mail isn't in the object store")
	}
	d.admin("200", "GET", "/v1/storage/usage", nil)
	d.stop()

	after := snapshot(t, root)
	for name := range after {
		if before[name] != after[name] {
			t.Errorf("the daemon wrote to %s: %q, before %q", name, after[name], before[name])
		}
	}
	for name := range before {
		if _, there := after[name]; !there {
			t.Errorf("the daemon removed %s", name)
		}
	}
}

// diskWrites lists the calls of package os that write files, in the files of dir
// that aren't tests.
func diskWrites(t *testing.T, dir string) (out []string) {
	t.Helper()
	writes := []string{"WriteFile", "Create", "CreateTemp", "OpenFile", "Mkdir", "MkdirAll", "MkdirTemp", "Rename", "Link", "Symlink", "CopyFS"}
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	must(t, err)
	parsed := 0
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed++
		files := token.NewFileSet()
		f, err := parser.ParseFile(files, name, nil, 0)
		must(t, err)
		pkg := ""
		for _, i := range f.Imports {
			if i.Path.Value == `"os"` {
				if pkg = "os"; i.Name != nil {
					pkg = i.Name.Name
				}
			}
		}
		if pkg == "." {
			t.Errorf("%s: a dot import of os hides its calls", name)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := s.X.(*ast.Ident); ok && pkg != "" && x.Name == pkg && slices.Contains(writes, s.Sel.Name) {
					out = append(out, fmt.Sprintf("%s: os.%s", files.Position(s.Pos()), s.Sel.Name))
				}
			}
			return true
		})
	}
	if parsed == 0 {
		t.Errorf("no Go files in %s", dir)
	}
	return out
}

// blobfsOutside lists where f uses blobfs, besides the case of a switch for
// storage-backend fs, which only who sets it gets.
func blobfsOutside(files *token.FileSet, f *ast.File) (out []string, inside int) {
	ast.Inspect(f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CaseClause); ok && len(c.List) == 1 {
			if s, ok := c.List[0].(*ast.SelectorExpr); ok && s.Sel.Name == "StorageFS" {
				inside++
				return false
			}
		}
		if x, ok := n.(*ast.Ident); ok && x.Name == "blobfs" {
			out = append(out, files.Position(x.Pos()).String())
		}
		return true
	})
	return out, inside
}

// No package of the daemon writes files, besides the one that opens SQLite and the
// one for --storage-backend fs, which nothing else opens.
func TestDaemonNoLocalDiskFallback(t *testing.T) {
	const module, sqlite = "github.com/Work-Fort/Uplink/", "internal/infra/sqlstore"
	files := token.NewFileSet()
	f, err := parser.ParseFile(files, "daemon.go", nil, 0)
	must(t, err)
	dirs := []string{"cmd/uplink"}
	for _, i := range f.Imports {
		imp, err := strconv.Unquote(i.Path.Value)
		must(t, err)
		if dir, own := strings.CutPrefix(imp, module); own {
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range []string{"internal/infra/oidc", "internal/infra/hive", "internal/infra/blobs3", sqlite} {
		if !slices.Contains(dirs, dir) {
			t.Errorf("daemon.go doesn't import %s: change this test with it", dir)
		}
	}
	outside, inside := blobfsOutside(files, f)
	for _, at := range outside {
		t.Errorf("%s: blobfs keeps files on the disk, and is only for storage-backend fs", at)
	}
	if inside != 1 {
		t.Errorf("daemon.go has %d cases for storage-backend fs", inside)
	}
	for _, dir := range dirs {
		if dir == "internal/infra/blobfs" {
			continue
		}
		found := diskWrites(t, filepath.Join("..", "..", filepath.FromSlash(dir)))
		if dir == sqlite {
			if len(found) == 0 {
				t.Error("the check doesn't see how SQLite's file is made")
			}
			continue
		}
		for _, call := range found {
			t.Error(call)
		}
	}
}
