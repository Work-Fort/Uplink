// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Uplink/internal/client"
	"github.com/Work-Fort/Uplink/internal/config"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/dbtest"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const audience = "uplink"

// issuer is an OpenID Connect issuer whose key only the test has.
type issuer struct {
	*httptest.Server
	key *ecdsa.PrivateKey
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	i := &issuer{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": i.URL, "jwks_uri": i.URL + "/keys"})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: "k", Algorithm: "ES256", Use: "sig"}}})
	})
	i.Server = httptest.NewServer(mux)
	t.Cleanup(i.Close)
	return i
}

func (i *issuer) token(t *testing.T, sub, aud string, key *ecdsa.PrivateKey, lives time.Duration) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: key, KeyID: "k"}}, nil)
	must(t, err)
	token, err := jwt.Signed(signer).Claims(jwt.Claims{Issuer: i.URL, Subject: sub, Audience: jwt.Audience{aud},
		Expiry: jwt.NewNumericDate(time.Now().Add(lives))}).Serialize()
	must(t, err)
	return token
}

// hive answers with one agent and one team, which has the user "teammate".
func newHive(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	for path, body := range map[string]string{
		"/v1/directory/principals":  `{"principals":[{"kind":"agent","principal":"agt_1","agent_access_state":"AGENT_ACCESS_STATE_ACTIVE"},{"kind":"user","principal":"teammate"}]}`,
		"/v1/directory/teams":       `{"teams":[{"slug":"mail","members":[{"kind":"user","principal":"teammate"}]}]}`,
		"/v1/policy/shared/bundles": `{"bundles":[{"name":"readers","grants":[{"permission":"uplink:mailbox:read"}]}],"version":"1"}`,
	} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
	}
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s.URL
}

var lastPort atomic.Int32

// freeAddr gives each address once. They are below the ports that systems take for
// outgoing connections, or one of those could have it before the daemon does.
func freeAddr(t *testing.T) string {
	t.Helper()
	for range 1000 {
		addr := fmt.Sprintf("127.0.0.1:%d", 20000+(int32(os.Getpid()%10000)+lastPort.Add(1))%10000)
		if l, err := net.Listen("tcp", addr); err == nil {
			must(t, l.Close())
			return addr
		}
	}
	t.Fatal("no port is free")
	return ""
}

// daemon is a running Uplink.
type daemon struct {
	*testing.T
	cfg    *config.Config
	oidc   *issuer
	client *http.Client
	stop   func()
}

// each runs test against a daemon of its own on each kind of database.
func each(t *testing.T, test func(d *daemon)) {
	t.Helper()
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		d := newDaemon(t, db, t.TempDir())
		d.start()
		test(d)
	})
}

// newDaemon has the settings of a daemon, and its secrets, but doesn't start it.
func newDaemon(t *testing.T, db, secrets string) *daemon {
	t.Helper()
	i := newIssuer(t)
	for _, name := range []string{"mail-main", "mail-other"} {
		must(t, os.WriteFile(filepath.Join(secrets, name), []byte("synthetic"), 0o600))
	}
	return &daemon{T: t, oidc: i, client: &http.Client{Timeout: 30 * time.Second}, cfg: &config.Config{Addr: freeAddr(t), DB: db, SecretsDir: secrets,
		MaxBodyBytes: 64 << 10, LogLevel: "error", OIDC: config.OIDC{Issuer: i.URL, Audiences: []string{audience}},
		Hive: config.Hive{URL: newHive(t), MaxAge: time.Minute}, BootstrapAdmins: []domain.Caller{{Kind: domain.KindUser, ID: "admin"}}}}
}

func (d *daemon) start() {
	d.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- runDaemon(ctx, d.cfg) }()
	stopped := false
	d.stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-ended:
			if err != nil {
				d.Errorf("the daemon ended with %v", err)
			}
		case <-time.After(20 * time.Second):
			d.Error("the daemon doesn't stop")
		}
	}
	d.Cleanup(d.stop)
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		select {
		case err := <-ended:
			d.Fatalf("the daemon did not start: %v", err)
		default:
		}
		// Signed in, so that the issuer's keys are there too.
		if res, err := d.request("GET", "/v1/providers", d.token("admin"), nil); err == nil && res.code == 200 {
			return
		}
		if time.Now().After(deadline) {
			d.Fatal("the daemon doesn't answer")
		}
	}
}

func (d *daemon) token(sub string) string {
	return d.oidc.token(d.T, sub, audience, d.oidc.key, time.Hour)
}

type (
	obj      = map[string]any
	response struct {
		code   int
		header http.Header
		body   []byte
	}
)

func (d *daemon) request(method, path, token string, body []byte) (response, error) {
	req, err := http.NewRequest(method, "http://"+d.cfg.Addr+path, bytes.NewReader(body))
	if err != nil {
		return response{}, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := d.client.Do(req)
	if err != nil {
		return response{}, err
	}
	defer res.Body.Close() //nolint:errcheck // only read
	data, err := io.ReadAll(res.Body)
	return response{res.StatusCode, res.Header, data}, err
}

// as calls the API as a user, and expects a status, or a problem such as
// "409 state_conflict".
func (d *daemon) as(sub, want, method, path string, body any) obj {
	d.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		must(d.T, err)
	}
	res, err := d.request(method, path, d.token(sub), data)
	must(d.T, err)
	var out obj
	if len(res.body) > 0 {
		must(d.T, json.Unmarshal(res.body, &out))
	}
	got := fmt.Sprint(res.code)
	if code, _ := out["code"].(string); res.code >= 400 && code != "" {
		got += " " + code
	}
	if got != want {
		d.Fatalf("%s %s as %s: got %s %s, want %s", method, path, sub, got, res.body, want)
	}
	if res.header.Get("Cache-Control") != "private, no-store" {
		d.Errorf("%s %s: Cache-Control is %q", method, path, res.header.Get("Cache-Control"))
	}
	return out
}

func (d *daemon) admin(want, method, path string, body any) obj {
	d.Helper()
	return d.as("admin", want, method, path, body)
}

func (d *daemon) provider(ref string) string {
	d.Helper()
	return d.admin("201", "POST", "/v1/providers", obj{"name": "Main", "adapter_kind": "PROVIDER_ADAPTER_KIND_RESEND", "credential_ref": ref, "enabled": true})["id"].(string)
}

// allow gives a user permissions by a rule, on one mailbox if it isn't "".
func (d *daemon) allow(sub, mailbox string, permissions ...string) {
	d.Helper()
	policy := d.admin("200", "GET", "/v1/policy/shared", nil)["snapshot"].(obj)["policy"].(obj)
	var grants []obj
	for _, p := range permissions {
		g := obj{"permission": p}
		if mailbox != "" {
			g["scope"] = obj{"mailbox": mailbox}
		}
		grants = append(grants, g)
	}
	rules, _ := policy["rules"].([]any)
	policy["rules"] = append(rules, obj{"principals": []string{"user:" + sub}, "grants": grants})
	d.admin("200", "PUT", "/v1/policy/shared", obj{"draft": obj{"policy": policy}})
}

func TestSignIn(t *testing.T) {
	each(t, func(d *daemon) {
		stranger, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		must(d.T, err)
		for name, token := range map[string]string{
			"none":             "",
			"not a token":      "abc",
			"another audience": d.oidc.token(d.T, "admin", "other", d.oidc.key, time.Hour),
			"another key":      d.oidc.token(d.T, "admin", audience, stranger, time.Hour),
			"expired":          d.oidc.token(d.T, "admin", audience, d.oidc.key, -time.Hour),
		} {
			for _, path := range []string{"/v1/providers", "/v1/policy/shared", "/v1/mailboxes"} {
				res, err := d.request("GET", path, token, nil)
				must(d.T, err)
				if res.code != 401 || !bytes.Contains(res.body, []byte(`"unauthenticated"`)) || res.header.Get("WWW-Authenticate") == "" ||
					res.header.Get("Cache-Control") != "private, no-store" {
					d.Errorf("%s: %d %s", name, res.code, res.body)
				}
			}
		}
		d.as("nobody", "403 permission_denied", "GET", "/v1/providers", nil)
		d.as("nobody", "403 permission_denied", "GET", "/v1/policy/shared", nil)
		d.admin("404 not_found", "GET", "/v1/none", nil)
	})
}

func TestManifest(t *testing.T) {
	each(t, func(d *daemon) {
		res, err := d.request("GET", "/ui/health", "", nil)
		must(d.T, err)
		var m obj
		must(d.T, json.Unmarshal(res.body, &m))
		hash, _ := m["ui_hash"].(string)
		delete(m, "ui_hash")
		delete(m, "version")
		got, _ := json.Marshal(m)
		want := `{"capabilities":["workfort.policy.v1"],"capability_base_paths":{"workfort.policy.v1":"/v1/policy/shared"},"display":"nav","icon":"mail",` +
			`"label":"Email","name":"uplink","route":"/uplink","status":"ok","ws_paths":["/v1/events/stream"]}`
		if res.code != 200 || string(got) != want || hash == "" {
			d.Errorf("%d %s, hash %q", res.code, got, hash)
		}
		if res, err := d.request("GET", "/ui/remoteEntry.js", "", nil); err != nil || res.code != 200 {
			d.Errorf("remoteEntry.js: %d, %v", res.code, err)
		}
	})
}

func TestProviders(t *testing.T) {
	each(t, func(d *daemon) {
		id := d.provider("mail-main")
		create := obj{"name": "Main", "adapter_kind": "PROVIDER_ADAPTER_KIND_RESEND", "credential_ref": "mail-main"}
		with := func(key string, value any) obj {
			out := obj{key: value}
			for k, v := range create {
				if k != key {
					out[k] = v
				}
			}
			return out
		}
		for name, body := range map[string]obj{"a secret": with("credential_ref", "re_Synthetic_Secret123"), "no such secret": with("credential_ref", "mail-none"),
			"unknown field": with("api_key", "re_Synthetic_Secret123"), "unknown enum": with("adapter_kind", "PROVIDER_ADAPTER_KIND_OTHER"), "no adapter": with("adapter_kind", "PROVIDER_ADAPTER_KIND_UNSPECIFIED"),
			"unknown number": with("adapter_kind", 99), "negative cap": with("fort_daily_recipient_cap", "-1")} {
			if out, _ := json.Marshal(d.admin("400 invalid_request", "POST", "/v1/providers", body)); strings.Contains(string(out), "Synthetic") {
				d.Errorf("%s: the answer quotes it: %s", name, out)
			}
		}
		got := d.admin("200", "GET", "/v1/providers/"+id, nil)
		if got["credential_ref"] != "mail-main" || got["revision"] != "1" || len(got["capabilities"].([]any)) != 4 {
			d.Errorf("%v", got)
		}
		d.admin("200", "PATCH", "/v1/providers/"+id, obj{"expected_revision": "1", "fort_daily_recipient_cap": obj{"recipients": "5"}})
		d.admin("409 revision_conflict", "PATCH", "/v1/providers/"+id, obj{"expected_revision": "1", "name": "Late"})
		if q := d.admin("200", "GET", "/v1/providers/"+id+"/quota", nil); q["fort_daily_cap"] != "5" || q["fort_daily_used"] != "0" || q["throttle_state"] != "THROTTLE_STATE_OK" {
			d.Errorf("%v", q)
		}
		if got := d.admin("200", "PATCH", "/v1/providers/"+id, obj{"expected_revision": "2", "fort_daily_recipient_cap": obj{}}); got["fort_daily_recipient_cap"] != nil {
			d.Errorf("%v", got)
		}
		large, err := d.request("POST", "/v1/providers", d.token("admin"), bytes.Repeat([]byte(" "), 65<<10))
		must(d.T, err)
		if large.code < 400 || large.code >= 500 {
			d.Errorf("a body that is too large: %d %s", large.code, large.body)
		}
		d.admin("400 invalid_request", "DELETE", "/v1/providers/"+id, nil)
		d.admin("204", "DELETE", "/v1/providers/"+id+"?expected_revision=3", nil)
		d.admin("404 not_found", "GET", "/v1/providers/"+id, nil)
	})
}

func TestDomainsAndPages(t *testing.T) {
	each(t, func(d *daemon) {
		a, b := d.provider("mail-main"), d.provider("mail-other")
		dom := d.admin("201", "POST", "/v1/domains", obj{"domain": "Example.COM", "outbound_connection_id": a, "inbound_connection_id": a})
		path := "/v1/domains/" + dom["id"].(string)
		if dom["domain"] != "example.com" {
			d.Errorf("%v", dom)
		}
		// The account at the provider doesn't have the domain.
		dom = d.admin("200", "POST", path+"/verify", obj{"direction": "MAIL_DIRECTION_OUTBOUND", "expected_revision": "1"})
		if v := dom["outbound_verification"].(obj); v["status"] != "DOMAIN_VERIFICATION_STATUS_FAILED" || v["proof"] != nil {
			d.Errorf("%v", v)
		}
		dom = d.admin("200", "PATCH", path, obj{"expected_revision": "2", "outbound_connection_id": b})
		if out, in := dom["outbound_verification"].(obj), dom["inbound_verification"].(obj); out["status"] != "DOMAIN_VERIFICATION_STATUS_UNVERIFIED" || out["binding_revision"] != "2" || in["binding_revision"] != "1" {
			d.Errorf("%v", dom)
		}
		d.admin("409 state_conflict", "DELETE", "/v1/providers/"+a+"?expected_revision=1", nil)

		first := d.admin("200", "GET", "/v1/providers?page_size=1", nil)
		token := url.QueryEscape(first["next_page_token"].(string))
		if list := first["connections"].([]any); len(list) != 1 || list[0].(obj)["id"] != a {
			d.Errorf("%v", first)
		}
		second := d.admin("200", "GET", "/v1/providers?page_size=1&page_token="+token, nil)
		if list := second["connections"].([]any); len(list) != 1 || list[0].(obj)["id"] != b || second["next_page_token"] != nil {
			d.Errorf("%v", second)
		}
		// A token is for one caller, one route and one query.
		d.allow("other", "", "uplink:provider:manage")
		d.as("other", "400 invalid_request", "GET", "/v1/providers?page_size=1&page_token="+token, nil)
		d.admin("400 invalid_request", "GET", "/v1/providers?page_size=2&page_token="+token, nil)
		d.admin("400 invalid_request", "GET", "/v1/domains?page_size=1&page_token="+token, nil)
		d.admin("400 invalid_request", "GET", "/v1/providers?page_size=1&page_token=x"+token, nil)
	})
}

func TestSendersAndSuppressions(t *testing.T) {
	each(t, func(d *daemon) {
		dom := d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com"})["id"].(string)
		mailbox := func(name string) string {
			return d.admin("201", "POST", "/v1/mailboxes", obj{"name": name, "mailbox_class": "MAILBOX_CLASS_HUMAN", "addresses": []string{name + "@example.com"}})["id"].(string)
		}
		one, two := mailbox("one"), mailbox("two")
		s := d.admin("201", "POST", "/v1/sender-identities", obj{"domain_id": dom, "address": "One@example.com", "mailbox_id": one, "enabled": true})
		if s["address"] != "one@example.com" || s["verified"] == true {
			d.Errorf("%v", s)
		}
		d.admin("409 address_in_use", "POST", "/v1/sender-identities", obj{"domain_id": dom, "address": "two@example.com", "mailbox_id": one})
		// Who writes from a mailbox sees its usable senders, and those of no other.
		d.allow("writer", one, "uplink:mailbox:read", "uplink:mailbox:draft")
		if got := d.as("writer", "200", "GET", "/v1/sender-identities?mailbox_id="+one, nil); got["sender_identities"] != nil {
			d.Errorf("an unverified sender: %v", got)
		}
		d.as("writer", "404 not_found", "GET", "/v1/sender-identities?mailbox_id="+two, nil)
		d.as("writer", "403 permission_denied", "GET", "/v1/sender-identities", nil)
		// So does who decides what an agent may send, in an agent's mailbox and a person's.
		agent := d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Agent", "mailbox_class": "MAILBOX_CLASS_AGENT", "assigned_agent_id": "agt_1"})["id"].(string)
		for _, id := range []string{agent, one} {
			d.allow("authorizer", id, "uplink:mailbox:read", "uplink:mailbox:authorize_send")
		}
		d.as("authorizer", "200", "GET", "/v1/sender-identities?mailbox_id="+agent, nil)
		d.as("authorizer", "200", "GET", "/v1/sender-identities?mailbox_id="+one, nil)
		d.as("authorizer", "404 not_found", "GET", "/v1/sender-identities?mailbox_id="+two, nil)
		if got := d.admin("200", "GET", "/v1/sender-identities", nil); len(got["sender_identities"].([]any)) != 1 {
			d.Errorf("%v", got)
		}
		d.admin("200", "PATCH", "/v1/sender-identities/"+s["id"].(string), obj{"expected_revision": "1", "display_name": "One"})
		d.admin("204", "DELETE", "/v1/sender-identities/"+s["id"].(string)+"?expected_revision=2", nil)

		e := d.admin("201", "POST", "/v1/suppressions", obj{"address": "X@example.org"})
		if e["address"] != "x@example.org" || e["reason"] != "SUPPRESSION_REASON_MANUAL" {
			d.Errorf("%v", e)
		}
		d.admin("409 state_conflict", "POST", "/v1/suppressions", obj{"address": "x@example.org"})
		d.admin("400 invalid_request", "POST", "/v1/suppressions", obj{"address": "y@example.org", "expires_at": "2020-01-01T00:00:00Z"})
		if got := d.admin("200", "GET", "/v1/suppressions?address=x%40example.org", nil); len(got["suppressions"].([]any)) != 1 {
			d.Errorf("%v", got)
		}
		d.admin("204", "DELETE", "/v1/suppressions/"+e["id"].(string), nil)
	})
}

func TestMailboxes(t *testing.T) {
	each(t, func(d *daemon) {
		d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com"})
		create := func(want, name string, more obj) obj {
			d.Helper()
			body := obj{"name": name, "mailbox_class": "MAILBOX_CLASS_HUMAN"}
			for k, v := range more {
				body[k] = v
			}
			return d.admin(want, "POST", "/v1/mailboxes", body)
		}
		open := create("201", "Open", obj{"addresses": []string{"open@example.com"}})
		create("409 address_in_use", "Twice", obj{"addresses": []string{"OPEN@example.com"}})
		agent := obj{"mailbox_class": "MAILBOX_CLASS_AGENT"}
		create("400 invalid_request", "Agent", agent)
		agent["assigned_agent_id"] = "agt_none"
		create("400 invalid_request", "Agent", agent)
		agent["assigned_agent_id"] = "agt_1"
		create("201", "Agent", agent)

		id := open["id"].(string)
		path := "/v1/mailboxes/" + id
		d.allow("manager", "", "uplink:mailbox:manage")
		d.allow("reader", id, "uplink:mailbox:read")
		if got := d.as("manager", "200", "GET", path, nil); got["unread_count"] != nil {
			d.Errorf("who only manages sees the unread count: %v", got)
		}
		d.as("manager", "403 permission_denied", "PATCH", path, obj{"expected_revision": "1", "sensitive": true})
		d.as("reader", "403 permission_denied", "PATCH", path, obj{"expected_revision": "1", "name": "Mine"})
		if got := d.as("reader", "200", "GET", path, nil); got["unread_count"] != "0" {
			d.Errorf("%v", got)
		}
		if got := d.as("reader", "200", "GET", "/v1/mailboxes", nil); len(got["mailboxes"].([]any)) != 1 {
			d.Errorf("%v", got)
		}
		d.admin("200", "PATCH", path, obj{"expected_revision": "1", "sensitive": true})
		d.as("reader", "404 not_found", "GET", path, nil)
		d.admin("403 sensitive_downgrade", "PATCH", path, obj{"expected_revision": "2", "sensitive": false})
		d.as("manager", "403 permission_denied", "PATCH", path, obj{"expected_revision": "2", "addresses": obj{"values": []string{}}})
		d.admin("200", "PATCH", path, obj{"expected_revision": "2", "outbound_limits": obj{"daily_recipient_cap": "0"}})
		if q := d.admin("200", "GET", path+"/quota", nil); q["throttle_state"] != "THROTTLE_STATE_MAILBOX_QUOTA_EXHAUSTED" || q["daily_cap"] != "0" {
			d.Errorf("%v", q)
		}
		d.as("nobody", "404 not_found", "GET", path+"/quota", nil)
		d.as("nobody", "404 not_found", "GET", path+"/send-authorizations", nil)
	})
}

func TestPolicy(t *testing.T) {
	each(t, func(d *daemon) {
		const base = "/v1/policy/shared"
		if got := d.admin("200", "GET", base+"/capabilities", nil); len(got["capabilities"].([]any)) != 14 {
			d.Errorf("%v", got)
		}
		const rules = `{"rules": [{"principals": ["user:admin"], "grants": [{"permission": "uplink:policy:admin"}, {"permission": "uplink:policy:read"}]},
			{"principals": ["%s"], "grants": [{"permission": "uplink:mailbox:manage", "scope": {"mailbox": "%s"}}]}]} // ours`
		bad := obj{"draft": obj{"hujson": fmt.Sprintf(rules, "team:mail", "*")}}
		if got := d.admin("200", "POST", base+"/validate", bad); got["report"].(obj)["valid"] == true {
			d.Errorf("%v", got)
		}
		d.admin("422", "PUT", base, bad)
		good := obj{"base_revision": "1", "note": "team", "draft": obj{"hujson": strings.Replace(fmt.Sprintf(rules, "team:mail", "x"), `, "scope": {"mailbox": "x"}`, "", 1)}}
		if got := d.admin("200", "PUT", base, good); got["saved"] != true || got["revision"].(obj)["created_by"] != "user:admin" {
			d.Errorf("%v", got)
		}
		d.admin("409 revision_conflict", "PUT", base, good)
		if got := d.admin("200", "GET", base, nil); !strings.HasSuffix(strings.TrimSpace(got["snapshot"].(obj)["hujson"].(string)), "// ours") || got["can_replace"] != true {
			d.Errorf("%v", got)
		}
		// The membership comes from Hive.
		d.as("teammate", "201", "POST", "/v1/mailboxes", obj{"name": "Team", "mailbox_class": "MAILBOX_CLASS_HUMAN"})
		eval := d.admin("200", "POST", base+"/eval", obj{"permission": "uplink:mailbox:manage", "principal": "user:teammate"})
		if one := eval["decisions"].([]any)[0].(obj); one["allowed"] != true {
			d.Errorf("%v", eval)
		}
		d.as("teammate", "403 permission_denied", "GET", base+"/revisions", nil)
		if got := d.admin("200", "GET", base+"/revisions?limit=1", nil); len(got["revisions"].([]any)) != 1 || got["next_before"] != "2" {
			d.Errorf("%v", got)
		}
		d.admin("200", "GET", base+"/revisions/1", nil)
		back := d.admin("200", "POST", base+"/rollback", obj{"revision": "1"})
		if r := back["revision"].(obj); r["revision"] != "3" || r["rolled_back_from"] != "1" {
			d.Errorf("%v", back)
		}
		d.as("teammate", "403 permission_denied", "POST", "/v1/mailboxes", obj{"name": "Team", "mailbox_class": "MAILBOX_CLASS_HUMAN"})
	})
}

// uplink:policy:admin alone is enough for all that no rule has to name.
func TestPolicyAdminAlone(t *testing.T) {
	each(t, func(d *daemon) {
		d.allow("boss", "", "uplink:policy:admin")
		boss := func(want, method, path string, body any) obj {
			d.Helper()
			return d.as("boss", want, method, path, body)
		}
		const base = "/v1/policy/shared"
		if got := boss("200", "GET", base, nil); got["can_replace"] != true {
			d.Errorf("%v", got)
		}
		boss("200", "GET", base+"/capabilities", nil)
		eval := boss("200", "POST", base+"/eval", obj{"principal": "user:boss"})
		decisions := eval["decisions"].([]any)
		if len(decisions) != len(domain.Capabilities) {
			d.Errorf("%d decisions", len(decisions))
		}
		for _, one := range decisions {
			one := one.(obj)
			c, _ := domain.CapabilityNamed(one["permission"].(string))
			if allowed := one["allowed"] == true; allowed == c.ExplicitOnly {
				d.Errorf("%s: allowed is %v", c.Name, allowed)
			}
		}
		boss("200", "GET", "/v1/providers", nil)

		open := boss("201", "POST", "/v1/mailboxes", obj{"name": "Open", "mailbox_class": "MAILBOX_CLASS_HUMAN"})["id"].(string)
		closed := boss("201", "POST", "/v1/mailboxes", obj{"name": "Closed", "mailbox_class": "MAILBOX_CLASS_HUMAN", "sensitive": true})["id"].(string)
		boss("200", "GET", "/v1/mailboxes/"+open+"/deliveries", nil)
		// Who manages a mailbox knows that it is there, so this isn't a 404.
		boss("403 permission_denied", "GET", "/v1/mailboxes/"+closed+"/deliveries", nil)
		boss("403 permission_denied", "GET", "/v1/events?mailbox_id="+closed, nil)
		boss("403 permission_denied", "GET", "/v1/quarantine", nil)

		usage := boss("200", "GET", "/v1/storage/usage", nil)
		if totals, _ := usage["fort_totals"].(obj); totals == nil || usage["fort_totals_withheld"] == true {
			d.Errorf("%v", usage)
		}
	})
}

func TestRestart(t *testing.T) {
	each(t, func(d *daemon) {
		id := d.provider("mail-main")
		d.stop()
		if _, err := d.request("GET", "/v1/health", "", nil); err == nil {
			d.Error("it still answers")
		}
		d.start()
		d.admin("200", "GET", "/v1/providers/"+id, nil)
		if res, err := d.request("GET", "/v1/health", "", nil); err != nil || res.code != 204 {
			d.Errorf("health: %d, %v", res.code, err)
		}
	})
}

// Every person has preferences of their own, without any permission. Agents have none.
func TestPreferences(t *testing.T) {
	each(t, func(d *daemon) {
		const path = "/v1/preferences"
		const important, starred, rest = "PRIORITY_INBOX_SECTION_IMPORTANT", "PRIORITY_INBOX_SECTION_STARRED", "PRIORITY_INBOX_SECTION_REST"
		folded := func(got obj, want ...any) {
			d.Helper()
			if list, _ := got["folded_priority_sections"].([]any); !slices.Equal(list, want) {
				d.Errorf("folded are %v, want %v", list, want)
			}
		}
		if got := d.as("ann", "200", "GET", path, nil); len(got) != 0 {
			d.Errorf("before the first time: %v", got)
		}
		saved := d.as("ann", "200", "PUT", path, obj{"folded_priority_sections": []string{rest, important, rest}})
		folded(saved, rest, important)
		if saved["updated_at"] == nil {
			d.Error("there is no time")
		}
		if got := d.as("ann", "200", "GET", path, nil); !reflect.DeepEqual(got, saved) {
			d.Errorf("%v, want %v", got, saved)
		}

		// What is refused changes nothing.
		for _, wrong := range []any{"PRIORITY_INBOX_SECTION_UNSPECIFIED", 0, "PRIORITY_INBOX_SECTION_SPAM", 99} {
			d.as("ann", "400 invalid_request", "PUT", path, obj{"folded_priority_sections": []any{starred, wrong}})
		}
		d.as("ann", "400 invalid_request", "PUT", path, obj{"user_id": "bo"})
		d.as("ann", "400 invalid_request", "GET", path+"?user_id=bo", nil)
		if res, err := d.request("GET", path, "", nil); err != nil || res.code != 401 {
			d.Errorf("without signing in: %d, %v", res.code, err)
		}

		// Nobody sees or changes those of somebody else.
		folded(d.as("bo", "200", "GET", path, nil))
		folded(d.as("bo", "200", "PUT", path, obj{"folded_priority_sections": []string{starred}}), starred)
		folded(d.as("ann", "200", "GET", path, nil), rest, important)
		folded(d.as("bo", "200", "PUT", path, obj{}))
		folded(d.as("bo", "200", "GET", path, nil))

		box := d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Agent", "mailbox_class": "MAILBOX_CLASS_AGENT", "assigned_agent_id": "agt_1"})["id"].(string)
		policy := d.admin("200", "GET", "/v1/policy/shared", nil)["snapshot"].(obj)["policy"].(obj)
		policy["rules"] = append(policy["rules"].([]any), obj{"principals": []string{"agent:agt_1"}, "grants": []obj{{"permission": "uplink:mailbox:read", "scope": obj{"mailbox": box}}}})
		d.admin("200", "PUT", "/v1/policy/shared", obj{"draft": obj{"policy": policy}})
		flags := d.agent(box).flags // which restarts the daemon
		folded(d.as("ann", "200", "GET", path, nil), rest, important)
		value := func(flag string) string { return flags[slices.Index(flags, flag)+1] }
		agent, err := client.New(client.Config{URL: "https://" + d.cfg.MTLS.Addr, CACertFile: value("--ca-cert"), CertFile: value("--client-cert"), KeyFile: value("--client-key")})
		must(d.T, err)
		_, reads := agent.Preferences(d.Context())
		_, writes := agent.UpdatePreferences(d.Context(), &uplinkv1.UpdateUserPreferencesRequest{})
		for _, err := range []error{reads, writes} {
			var refused *client.APIError
			if !errors.As(err, &refused) || refused.Status != 403 || refused.Problem.GetCode() != "permission_denied" {
				d.Errorf("an agent got %v", err)
			}
		}
		person, err := client.New(client.Config{URL: "http://" + d.cfg.Addr, Token: d.token("ann")})
		must(d.T, err)
		got, err := person.UpdatePreferences(d.Context(), &uplinkv1.UpdateUserPreferencesRequest{FoldedPrioritySections: []uplinkv1.PriorityInboxSection{uplinkv1.PriorityInboxSection_PRIORITY_INBOX_SECTION_STARRED}})
		must(d.T, err)
		if again, err := person.Preferences(d.Context()); err != nil || !proto.Equal(got, again) || len(again.FoldedPrioritySections) != 1 {
			d.Errorf("%v and %v, %v", got, again, err)
		}
	})
}
