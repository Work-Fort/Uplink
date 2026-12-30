// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/cfworker"
	"github.com/Work-Fort/Uplink/internal/infra/cfworkertest"
	"github.com/Work-Fort/Uplink/internal/infra/mailgun"
	"github.com/Work-Fort/Uplink/internal/infra/mailguntest"
	"github.com/Work-Fort/Uplink/internal/infra/resend"
	"github.com/Work-Fort/Uplink/internal/infra/resendtest"
	"github.com/Work-Fort/Uplink/internal/infra/ses"
	"github.com/Work-Fort/Uplink/internal/infra/sestest"
)

// provider stands for Resend in every test here, so that none calls the real one.
var provider *resendtest.Server

// aws stands for Amazon.
var aws = sestest.New()

// gun stands for Mailgun.
var gun = mailguntest.New()

// adapterFor is the real adapter, for a small Resend.
func adapterFor(s *resendtest.Server) *resend.Adapter {
	return resend.New(resend.Config{BaseURL: s.URL, DownloadHosts: []string{"127.0.0.1"}, Transport: s.Client().Transport, Now: func() time.Time { return s.Now() }})
}

func TestMain(m *testing.M) {
	provider = resendtest.New()
	adapters = domain.ProviderRegistry{
		domain.AdapterResend: adapterFor(provider),
		domain.AdapterSES:    ses.New(ses.Config{Transport: aws, LookupTXT: func(context.Context, string) ([]string, error) { return nil, nil }}),
		domain.AdapterCloudflare: cfworker.New(cfworker.Config{LookupMX: func(context.Context, string) ([]*net.MX, error) {
			return []*net.MX{{Host: "route1.mx.cloudflare.net.", Pref: 1}}, nil
		}}),
		domain.AdapterMailgun: mailgun.New(mailgun.Config{Transport: gun}),
	}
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

// The whole way: out through SES, and in through a Worker.
func TestSESAndWorker(t *testing.T) {
	each(t, func(d *daemon) {
		d.withFiles()
		secret := cfworkertest.Secret(d.cfg.DB)
		connect := func(kind, ref, value string) string {
			must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, ref), []byte(value+"\n"), 0o600))
			return d.admin("201", "POST", "/v1/providers", obj{"name": ref, "adapter_kind": "PROVIDER_ADAPTER_KIND_" + kind, "credential_ref": ref, "enabled": true})["id"].(string)
		}
		out, in := connect("AMAZON_SES", "ses-main", sestest.Credential(nil)), connect("CLOUDFLARE_EMAIL_WORKER", "cf-main", secret)
		dom := d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com", "outbound_connection_id": out, "inbound_connection_id": in})
		box := d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Team", "mailbox_class": "MAILBOX_CLASS_HUMAN", "addresses": []string{"team@example.com"}})["id"].(string)
		d.allow("reader", box, "uplink:mailbox:read")
		verify := func(direction string) string {
			now := d.admin("200", "GET", "/v1/domains/"+dom["id"].(string), nil)
			got := d.admin("200", "POST", "/v1/domains/"+dom["id"].(string)+"/verify", obj{"direction": "MAIL_DIRECTION_" + direction, "expected_revision": now["revision"]})
			return got[strings.ToLower(direction)+"_verification"].(obj)["status"].(string)
		}
		if got := verify("OUTBOUND"); got != "DOMAIN_VERIFICATION_STATUS_PENDING" {
			d.Error(got)
		}

		// Larger than the limit of other requests.
		raw := append([]byte("From: kim@example.org\r\nTo: outsider@example.net\r\nSubject: Hidden copy\r\n\r\n"), bytes.Repeat([]byte("line\r\n"), 200<<10)...)
		send := func(id string) int {
			return d.webhook("/v1/webhooks/inbound/"+in, cfworkertest.Sign(secret, id, time.Now(), "kim@example.org", "team@example.com", raw), raw)
		}
		if got := send("event-0000000000000001"); got != 200 {
			d.Fatal(got)
		}
		if got := verify("INBOUND"); got != "DOMAIN_VERIFICATION_STATUS_VERIFIED" {
			d.Error(got)
		}
		for range 2 {
			if got := send("event-0000000000000002"); got != 200 {
				d.Error(got)
			}
		}
		found := func() []any {
			list, _ := d.as("reader", "200", "GET", "/v1/mailboxes/"+box+"/deliveries", nil)["deliveries"].([]any)
			return list
		}
		for deadline := time.Now().Add(15 * time.Second); len(found()) == 0; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				d.Fatal("the mail doesn't arrive")
			}
		}

		body := aws.Sign(sestest.Notification("m-1", time.Now(), "Successfully validated SNS topic"))
		for name, c := range map[string]struct {
			path string
			body []byte
			want int
		}{
			"signed":             {out, body, 200},
			"forged":             {out, sestest.New().Sign(sestest.Notification("m-2", time.Now(), "x")), 401},
			"to the Worker's":    {in, body, 401},
			"larger than events": {out, bytes.Repeat([]byte(" "), 600<<10), 400},
		} {
			if got := d.webhook("/v1/webhooks/delivery/"+c.path, nil, c.body); got != c.want {
				d.Errorf("%s: %d, want %d", name, got, c.want)
			}
		}
	})
}

// Two connections share a Mailgun account. Its tokens count once for both, and also
// after a restart.
func TestMailgunRoutes(t *testing.T) {
	each(t, func(d *daemon) {
		d.withFiles()
		connect := func(ref string) string {
			must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, ref), []byte(mailguntest.Credential("synthetic-api", "synthetic-signing", "eu")+"\n"), 0o600))
			return d.admin("201", "POST", "/v1/providers", obj{"name": ref, "adapter_kind": "PROVIDER_ADAPTER_KIND_MAILGUN", "credential_ref": ref, "enabled": true})["id"].(string)
		}
		a, b := connect("mg-a"), connect("mg-b")
		d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com", "outbound_connection_id": a, "inbound_connection_id": a})
		d.allow("admin", "", "uplink:quarantine:manage")
		in, out := "/v1/webhooks/inbound/", "/v1/webhooks/delivery/"
		items := func() int {
			list, _ := d.admin("200", "GET", "/v1/quarantine", nil)["items"].([]any)
			return len(list)
		}
		key := "synthetic-storage-" + a
		gun.Store("example.com", key, []byte("From: kim@example.org\r\nTo: team@example.com\r\n\r\nHello"))
		sign := mailguntest.Sign("synthetic-signing", time.Now())
		event, body := mailguntest.Webhook(sign, mailguntest.Event("ev-1", "delivered", "nobody@example.com", "kim@example.org"))
		link := map[string]string{"message-url": "https://api.eu.mailgun.net/v3/domains/example.com/messages/" + key}
		notice, form := mailguntest.Notice(sign, link)
		forged, bad := mailguntest.Notice(mailguntest.Sign("synthetic-other", time.Now()), link)
		if got := d.webhook(in+a, forged, bad); got != 401 {
			d.Errorf("forged: %d", got)
		}
		raw, forward := mailguntest.Notice(mailguntest.Sign("synthetic-signing", time.Now()), map[string]string{"body-mime": "To: team@example.com\r\n\r\nHello"})
		if got := d.webhook(in+a, raw, forward); got != 400 {
			d.Errorf("forward(): %d", got)
		}
		if got := d.webhook(out+a, event, body); got != 200 {
			d.Fatal(got)
		}
		d.stop()
		d.start()
		for _, path := range []string{in + a, in + b, out + b} {
			if got := d.webhook(path, notice, form); got != 200 {
				d.Errorf("%s: %d", path, got)
			}
		}
		// A new one gets through, and by then the replays would have.
		notice, form = mailguntest.Notice(mailguntest.Sign("synthetic-signing", time.Now()), link)
		if got := d.webhook(out+b, notice, form); got != 200 {
			d.Error(got)
		}
		time.Sleep(200 * time.Millisecond)
		if n := items(); n != 0 {
			d.Errorf("%d items from replays", n)
		}
		notice, form = mailguntest.Notice(mailguntest.Sign("synthetic-signing", time.Now()), link)
		if got := d.webhook(out+a, notice, form); got != 200 {
			d.Error(got)
		}
		for deadline := time.Now().Add(15 * time.Second); items() != 1; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				d.Fatalf("%d items", items())
			}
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
