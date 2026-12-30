// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/resend"
	"github.com/Work-Fort/Uplink/internal/infra/resendtest"
)

// provider stands for Resend in every test here, so that none calls the real one.
var provider *resendtest.Server

// adapterFor is the real adapter, for a small Resend.
func adapterFor(s *resendtest.Server) *resend.Adapter {
	return resend.New(resend.Config{BaseURL: s.URL, DownloadHosts: []string{"127.0.0.1"}, Transport: s.Client().Transport, Now: func() time.Time { return s.Now() }})
}

func TestMain(m *testing.M) {
	provider = resendtest.New()
	adapters = domain.ProviderRegistry{domain.AdapterResend: adapterFor(provider)}
	code := m.Run()
	provider.Close()
	os.Exit(code)
}

func (d *daemon) webhook(path string, header http.Header, body []byte) int {
	d.Helper()
	req, err := http.NewRequest("POST", "http://"+d.cfg.Addr+path, bytes.NewReader(body))
	must(d.T, err)
	for k, v := range header {
		req.Header[k] = v
	}
	res, err := d.client.Do(req)
	must(d.T, err)
	must(d.T, res.Body.Close())
	return res.StatusCode
}

func TestWebhookRoutes(t *testing.T) {
	each(t, func(d *daemon) {
		d.withFiles()
		id, other := d.provider("mail-main"), d.provider("mail-other")
		in, out := "/v1/webhooks/inbound/", "/v1/webhooks/delivery/"
		mine, theirs := resendtest.Secret(d.cfg.DB), resendtest.Secret("theirs")
		message := "in-" + id
		body, now := resendtest.Event("email.received", message, obj{"to": []string{"team@example.com"}}), time.Now()
		signed := resendtest.Sign(mine, "msg_1", now, body)
		if got := d.webhook(in+id, signed, body); got != 503 {
			d.Errorf("without a signing secret: %d", got)
		}
		must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, "mail-main.webhook"), []byte(mine+"\n"), 0o600))
		must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, "mail-other.webhook"), []byte(theirs), 0o600))
		d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com", "inbound_connection_id": id})
		d.allow("admin", "", "uplink:quarantine:manage")
		provider.Receive(message, []byte("From: kim@example.org\r\nTo: team@example.com\r\nSubject: Secret subject\r\n\r\nHello"), obj{"to": []string{"team@example.com"}})

		for name, c := range map[string]struct {
			path   string
			header http.Header
			body   []byte
			want   int
		}{
			"no signature":       {in + id, nil, body, 401},
			"another connection": {in + other, signed, body, 401},
			"no such connection": {in + "con_none", signed, body, 401},
			"expired":            {out + id, resendtest.Sign(mine, "msg_1", now.Add(-time.Hour), body), body, 401},
			"other bytes":        {in + id, signed, []byte("{"), 401},
			"too large":          {in + id, signed, bytes.Repeat([]byte(" "), 600<<10), 400},
		} {
			if got := d.webhook(c.path, c.header, c.body); got != c.want {
				d.Errorf("%s: %d, want %d", name, got, c.want)
			}
		}
		// The same event comes by both routes, and again after a restart.
		for _, path := range []string{in, out, in} {
			if got := d.webhook(path+id, signed, body); got != 200 {
				d.Errorf("%s: %d", path, got)
			}
		}
		items := func() []any {
			list, _ := d.admin("200", "GET", "/v1/quarantine", nil)["items"].([]any)
			return list
		}
		for deadline := time.Now().Add(10 * time.Second); len(items()) == 0; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				d.Fatal("the mail doesn't arrive")
			}
		}
		d.stop()
		d.start()
		if got := d.webhook(out+id, signed, body); got != 200 {
			d.Errorf("after a restart: %d", got)
		}
		time.Sleep(100 * time.Millisecond)
		if list := items(); len(list) != 1 || list[0].(obj)["reason"] != "QUARANTINE_REASON_ENVELOPE_UNPROVEN" || list[0].(obj)["connection_id"] != id {
			d.Errorf("%v", list)
		}
	})
}

func TestProbeIsDryByDefault(t *testing.T) {
	var out bytes.Buffer
	o := probeOptions{domain: "mail.example.com", from: "me@example.org", outsider: "you@example.net"}
	// A nil sender would panic.
	must(t, probe(t.Context(), &out, o, resend.New(resend.Config{BaseURL: "http://127.0.0.1:1"}), nil))
	if !strings.Contains(out.String(), "Bcc only: envelope probe-bcc-") || !strings.Contains(out.String(), "Nothing was sent") {
		t.Error(out.String())
	}
	o.send = true
	if err := probe(t.Context(), &out, o, resend.New(resend.Config{}), nil); err == nil {
		t.Error("it runs without a server and a key")
	}
}
