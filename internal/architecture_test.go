// SPDX-License-Identifier: Apache-2.0

package internal

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/Work-Fort/Uplink/"

// broken says what is wrong with a file of the package dir importing imp, or "".
// Dependencies point inward: cmd wires infra to app, and both know only domain.
func broken(dir, imp string) string {
	own, isOwn := strings.CutPrefix(imp, module)
	first, _, _ := strings.Cut(imp, "/")
	thirdParty := !isOwn && strings.Contains(first, ".")
	infrastructure := []string{"C", "database/sql", "database/sql/driver", "net/http", "os"}
	only := func(allowed ...string) string {
		if isOwn && !slices.Contains(allowed, own) {
			return "may not depend on " + own
		}
		return ""
	}
	switch {
	case dir == "internal/domain", dir == "internal/app":
		if thirdParty || slices.Contains(infrastructure, imp) {
			return "belongs behind a port"
		}
		if dir == "internal/domain" {
			return only()
		}
		return only("internal/domain")
	case dir == "internal/config":
		if thirdParty && imp != "github.com/spf13/pflag" && imp != "github.com/spf13/viper" {
			return "is not needed to read settings"
		}
		return only("internal/domain")
	case dir == "internal/infra/httpapi": // drives the app instead of serving it
		return only("internal/domain", "internal/app")
	case strings.HasPrefix(dir, "internal/infra/"):
		// mailmime reads and writes raw mail for the adapters, and bloblink signs links
		// for the file storage that has none of its own.
		return only("internal/domain", "internal/infra/mailmime", "internal/infra/bloblink")
	case dir == "internal/client", dir == "internal/cli": // use a running Uplink over its API, and share only the contract with it
		if dir == "internal/client" {
			return only()
		}
		return only("internal/client")
	case dir == "web": // only holds the built files
		if thirdParty {
			return "is not needed to embed files"
		}
		return only()
	case strings.HasPrefix(dir, "cmd/"):
		if thirdParty && imp != "github.com/spf13/cobra" {
			return "belongs behind a port"
		}
		if own == "internal/infra/dbtest" {
			return "is for tests"
		}
		return ""
	}
	return "is in a package without a rule: give it one"
}

func TestNothingGoesAroundThePorts(t *testing.T) {
	files := 0
	err := filepath.WalkDir("..", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".") && name != ".." {
			return fs.SkipDir
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel("..", name)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		files++
		for _, i := range f.Imports {
			imp, err := strconv.Unquote(i.Path.Value)
			if err != nil {
				return err
			}
			if why := broken(path.Dir(filepath.ToSlash(rel)), imp); why != "" {
				t.Errorf("%s: %s %s", rel, imp, why)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 25 {
		t.Fatalf("looked at only %d files", files)
	}
}

func TestTheBoundaryRulesRefuse(t *testing.T) {
	for _, c := range [][2]string{
		{"internal/domain", "net/http"},
		{"internal/domain", "C"},
		{"internal/domain", "database/sql/driver"},
		{"internal/domain", module + "internal/app"},
		{"internal/app", "C"},
		{"internal/app", "database/sql/driver"},
		{"internal/app", module + "internal/infra/sqlstore"},
		{"internal/app", "github.com/go-jose/go-jose/v4"},
		{"internal/config", module + "internal/infra/oidc"},
		{"internal/infra/hive", module + "internal/app"},
		{"internal/infra/ses", module + "internal/infra/resend"},
		{"internal/infra/httpapi", module + "internal/infra/sqlstore"},
		{"internal/client", module + "internal/domain"},
		{"internal/client", module + "internal/infra/httpapi"},
		{"internal/cli", module + "internal/app"},
		{"web", module + "internal/app"},
		{"web", "github.com/spf13/viper"},
		{"cmd/uplink", "github.com/jackc/pgx/v5"},
		{"internal/domain", "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"},
		{"pkg/new", "fmt"},
	} {
		if broken(c[0], c[1]) == "" {
			t.Errorf("%s may import %s", c[0], c[1])
		}
	}
}
