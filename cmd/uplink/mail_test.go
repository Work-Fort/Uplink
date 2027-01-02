// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Work-Fort/Uplink/internal/config"
	"github.com/Work-Fort/Uplink/internal/infra/s3test"
)

// withFiles restarts the daemon with an object store.
func (d *daemon) withFiles() *s3test.Server {
	d.Helper()
	d.stop()
	s3 := d.objectStore()
	d.start()
	return s3
}

// objectStore sets an object store for the next start.
func (d *daemon) objectStore() *s3test.Server {
	d.Helper()
	s3 := s3test.New(d.T)
	for name, value := range map[string]string{"s3-id": s3test.AccessKey, "s3-key": s3test.SecretKey} {
		must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, name), []byte(value), 0o600))
	}
	d.cfg.Storage.Backend = config.StorageS3
	d.cfg.S3 = config.S3{Endpoint: s3.URL, Region: s3test.Region, Bucket: s3test.Bucket, AccessKey: "s3-id", SecretKey: "s3-key", PathStyle: true, CACertFile: s3.CACertFile}
	return s3
}

// attach uploads a file to the draft at path, and downloads it again. It returns
// the path of the file and the changed draft.
func (d *daemon) attach(storage *httptest.Server, sub, path, revision, data string) (file string, draft obj) {
	d.Helper()
	sum := sha256.Sum256([]byte(data))
	intent := d.as(sub, "201", "POST", path+"/attachments/upload-intent", obj{"expected_revision": revision, "filename": "a.txt", "media_type": "text/plain",
		"size_bytes": strconv.Itoa(len(data)), "sha256": hex.EncodeToString(sum[:])})
	req, err := http.NewRequest(http.MethodPut, intent["upload_url"].(string), strings.NewReader(data))
	must(d.T, err)
	for k, v := range intent["required_headers"].(obj) {
		req.Header.Set(k, v.(string))
	}
	// Apps have origins of their own.
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err := storage.Client().Do(req)
	must(d.T, err)
	must(d.T, res.Body.Close())
	file = path + "/attachments/" + intent["attachment_id"].(string)
	draft = d.as(sub, "200", "POST", file+"/finalize", obj{"expected_revision": revision})
	link := d.as(sub, "200", "POST", file+"/download-link", nil)
	res, err = storage.Client().Get(link["url"].(string))
	must(d.T, err)
	body, err := io.ReadAll(res.Body)
	must(d.T, err)
	must(d.T, res.Body.Close())
	if string(body) != data || !strings.HasPrefix(link["url"].(string), storage.URL) || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
		d.Errorf("%d %q", res.StatusCode, body)
	}
	return file, draft
}

// writable is a mailbox with a sender, for a user "writer".
func (d *daemon) writable() (path, id, sender string) {
	d.Helper()
	dom := d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com"})["id"].(string)
	id = d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Team", "mailbox_class": "MAILBOX_CLASS_HUMAN", "addresses": []string{"team@example.com"}})["id"].(string)
	sender = d.admin("201", "POST", "/v1/sender-identities", obj{"domain_id": dom, "address": "team@example.com", "mailbox_id": id, "enabled": true})["id"].(string)
	d.allow("writer", id, "uplink:mailbox:read", "uplink:mailbox:draft", "uplink:mailbox:send")
	return "/v1/mailboxes/" + id, id, sender
}

func TestDraftFiles(t *testing.T) {
	each(t, func(d *daemon) {
		s3 := d.withFiles()
		box, id, sender := d.writable()
		content := obj{"sender_identity_id": sender, "to": []obj{{"address": "kim@example.org"}}, "subject": "Plans", "body_text": "Hello"}
		draft := d.as("writer", "201", "POST", box+"/drafts", content)
		path := box + "/drafts/" + draft["id"].(string)
		if author := draft["author"].(obj); author["kind"] != "user" || author["subject"] != "writer" || author["issuer"] != d.oidc.URL {
			d.Errorf("%v", author)
		}
		d.as("nobody", "404 not_found", "GET", path, nil)
		rich := d.as("writer", "201", "POST", box+"/drafts", obj{"sender_identity_id": sender, "body_html": "<b onclick=x()>x</b>"})
		if rich["body_html"] != "<b>x</b>" || rich["body_text"] != "x" {
			d.Errorf("%v", rich)
		}
		d.as("writer", "204", "DELETE", box+"/drafts/"+rich["id"].(string)+"?expected_revision=1", nil)
		if _, there := draft["body_html"]; there {
			d.Error("a plain draft has HTML")
		}

		file, draft := d.attach(s3.Server, "writer", path, "1", "synthetic file")
		if draft["revision"] != "2" || len(draft["attachments"].([]any)) != 1 {
			d.Fatalf("%v", draft)
		}

		usage := d.as("writer", "200", "GET", "/v1/storage/usage?bucket_kind=mailbox", nil)
		if usage["service"] != "uplink" || usage["fort_totals_withheld"] != true || usage["fort_totals"] != nil || len(usage["buckets"].([]any)) != 1 {
			d.Errorf("%v", usage)
		}
		review := d.as("writer", "200", "POST", path+"/request-review", obj{"expected_revision": "2", "expected_snapshot_hash": draft["snapshot_hash"]})
		submit := obj{"expected_revision": review["revision"], "expected_snapshot_hash": review["snapshot_hash"], "idempotency_key": "key"}
		d.as("writer", "409 state_conflict", "POST", path+"/submit", submit) // its domain isn't verified
		d.as("writer", "200", "DELETE", file+"?expected_revision=3", nil)
		d.as("writer", "409 revision_conflict", "DELETE", path+"?expected_revision=3", nil)
		if got := d.as("writer", "200", "GET", box+"/drafts?status=DRAFT_STATUS_EDITING", nil); len(got["drafts"].([]any)) != 1 {
			d.Errorf("%v", got)
		}
		d.as("writer", "204", "DELETE", path+"?expected_revision=4", nil)
		for _, list := range []string{"/deliveries?q=plans&unread_only=true", "/submissions", "/drafts"} {
			d.as("writer", "200", "GET", box+list, nil)
			d.as("nobody", "404 not_found", "GET", box+list, nil)
		}
		d.as("writer", "403 permission_denied", "GET", "/v1/quarantine", nil)
		d.allow("keeper", "", "uplink:quarantine:manage")
		d.as("keeper", "200", "GET", "/v1/quarantine", nil)
		d.as("keeper", "404 not_found", "POST", "/v1/quarantine/qrn_none/discard", obj{"expected_revision": "1"})
		d.as("keeper", "404 not_found", "POST", "/v1/quarantine/qrn_none/reprocess", obj{"expected_revision": "1", "idempotency_key": "k"})
		d.as("keeper", "404 not_found", "POST", "/v1/quarantine/qrn_none/reprocess", obj{"expected_revision": "1", "idempotency_key": "k", "target_mailbox_id": id})
	})
}

func TestNoObjectStore(t *testing.T) {
	each(t, func(d *daemon) {
		box, _, sender := d.writable()
		draft := d.as("writer", "201", "POST", box+"/drafts", obj{"sender_identity_id": sender})
		d.as("writer", "503 unavailable", "POST", box+"/drafts/"+draft["id"].(string)+"/attachments/upload-intent",
			obj{"expected_revision": "1", "filename": "a.txt", "media_type": "text/plain", "size_bytes": "1", "sha256": strings.Repeat("a", 64)})
	})
}

func (d *daemon) stream(sub, query string) (*websocket.Conn, *http.Response, error) {
	d.Helper()
	ctx, cancel := context.WithTimeout(d.Context(), 10*time.Second)
	defer cancel()
	header := http.Header{}
	if sub != "" {
		header.Set("Authorization", "Bearer "+d.token(sub))
	}
	return websocket.Dial(ctx, "ws://"+d.cfg.Addr+"/v1/events/stream?"+query, &websocket.DialOptions{HTTPHeader: header})
}

func TestEvents(t *testing.T) {
	each(t, func(d *daemon) {
		box, id, sender := d.writable()
		other := d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Other", "mailbox_class": "MAILBOX_CLASS_HUMAN"})["id"].(string)
		d.allow("writer", other, "uplink:mailbox:read")
		first := d.as("writer", "200", "GET", "/v1/events?mailbox_id="+id, nil)
		cursor := url.QueryEscape(first["next_cursor"].(string))
		d.as("writer", "400 invalid_request", "GET", "/v1/events?mailbox_id="+other+"&after_cursor="+cursor, nil)
		d.as("writer", "400 invalid_request", "GET", "/v1/events", nil)
		d.as("nobody", "404 not_found", "GET", "/v1/events?mailbox_id="+id, nil)

		for query, want := range map[string]int{"mailbox_id=" + id: 401, "": 400, "mailbox_id=" + other + "&after_cursor=" + cursor: 400} {
			sub := "writer"
			if want == 401 {
				sub = ""
			}
			if conn, res, err := d.stream(sub, query); err == nil || res == nil || res.StatusCode != want {
				d.Errorf("%q: %v, want %d", query, err, want)
				if conn != nil {
					_ = conn.CloseNow()
				}
			}
		}
		conn, _, err := d.stream("writer", "mailbox_id="+id+"&after_cursor="+cursor)
		must(d.T, err)
		defer conn.CloseNow() //nolint:errcheck // test cleanup
		d.allow("manager", "", "uplink:mailbox:manage")
		quiet, _, err := d.stream("manager", "mailbox_id="+id)
		if err == nil { // who only manages it doesn't read it
			_ = quiet.CloseNow()
			d.Error("a stream without the right to read")
		}
		draft := d.as("writer", "201", "POST", box+"/drafts", obj{"sender_identity_id": sender, "subject": "Private words"})
		ctx, cancel := context.WithTimeout(d.Context(), 20*time.Second)
		defer cancel()
		_, raw, err := conn.Read(ctx)
		must(d.T, err)
		var event obj
		must(d.T, json.Unmarshal(raw, &event))
		if event["resource_id"] != draft["id"] || event["kind"] != "MAILBOX_EVENT_KIND_DRAFT_CREATED" || strings.Contains(string(raw), "Private") {
			d.Errorf("%s", raw)
		}

		// The stream ends with the right, and with the daemon.
		staying, _, err := d.stream("keeper", "mailbox_id="+id)
		if err == nil {
			_ = staying.CloseNow()
			d.Error("a stream for a stranger")
		}
		d.allow("keeper", id, "uplink:mailbox:read")
		staying, _, err = d.stream("keeper", "mailbox_id="+id)
		must(d.T, err)
		defer staying.CloseNow() //nolint:errcheck // test cleanup
		policy := d.admin("200", "GET", "/v1/policy/shared", nil)["snapshot"].(obj)["policy"].(obj)
		var rules []any
		for _, r := range policy["rules"].([]any) {
			if r.(obj)["principals"].([]any)[0] != "user:writer" {
				rules = append(rules, r)
			}
		}
		policy["rules"] = rules
		d.admin("200", "PUT", "/v1/policy/shared", obj{"draft": obj{"policy": policy}})
		if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			d.Errorf("after the right is gone: %v", err)
		}
		d.stop()
		if _, _, err := staying.Read(ctx); websocket.CloseStatus(err) != websocket.StatusGoingAway {
			d.Errorf("after the end: %v", err)
		}
	})
}
