// SPDX-License-Identifier: Apache-2.0

package cfworker_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/cfworker"
	"github.com/Work-Fort/Uplink/internal/infra/cfworkertest"
)

const id = "0123456789abcdef"

var raw = []byte("From: kim@example.org\r\nTo: victim@example.net\r\nSubject: Hi\r\n\r\nHello")

func TestSignatures(t *testing.T) {
	now := time.Now()
	mine, old := cfworkertest.Secret("mine"), cfworkertest.Secret("old")
	signed := func(at time.Time) http.Header {
		return cfworkertest.Sign(mine, id, at, "kim@example.org", "team@example.com", raw)
	}
	with := func(name string, values ...string) http.Header {
		h := signed(now)
		h["X-Uplink-"+name] = values
		return h
	}
	for name, c := range map[string]struct {
		secret string
		header http.Header
		body   []byte
		ok     bool
	}{
		"right":              {mine, signed(now), raw, true},
		"one of two secrets": {old + "\n" + mine, signed(now), raw, true},
		"a little late":      {mine, signed(now.Add(-4 * time.Minute)), raw, true},
		"an empty sender":    {mine, cfworkertest.Sign(mine, id, now, "", "team@example.com", raw), raw, true},
		"stale":              {mine, signed(now.Add(-6 * time.Minute)), raw, false},
		"from the future":    {mine, signed(now.Add(6 * time.Minute)), raw, false},
		"another secret":     {old, signed(now), raw, false},
		"no secret":          {"", signed(now), raw, false},
		"a short secret":     {"short", cfworkertest.Sign("short", id, now, "", "team@example.com", raw), raw, false},
		"other bytes":        {mine, signed(now), append([]byte(" "), raw...), false},
		"no headers":         {mine, http.Header{}, raw, false},
		"no signature":       {mine, with("Signature"), raw, false},
		"another recipient":  {mine, with("Rcpt-To", "books%40example.com"), raw, false},
		"two recipients":     {mine, with("Rcpt-To", "team%40example.com", "books%40example.com"), raw, false},
		"another sender":     {mine, with("Mail-From", "lee%40example.org"), raw, false},
		"another ID":         {mine, with("Id", id+"0"), raw, false},
		"a renewed time":     {mine, with("Timestamp", fmt.Sprint(now.Unix()+1)), raw, false},
	} {
		e, err := cfworker.New(cfworker.Config{}).ReadWebhook(t.Context(), domain.NewSecret(c.secret), domain.Webhook{Headers: c.header, Body: c.body, Now: now})
		if c.ok != (err == nil) || !c.ok && !errors.Is(err, domain.ErrUnauthenticated) {
			t.Errorf("%s: %v", name, err)
		}
		if c.ok && (e.ID != id || e.Kind != domain.WebhookInbound || len(e.Envelope) != 1 || e.Envelope[0] != "team@example.com") {
			t.Errorf("%s: %+v", name, e)
		}
	}
}

func fetch(t *testing.T, to string, body []byte) domain.InboundMessage {
	t.Helper()
	a, secret, now := cfworker.New(cfworker.Config{}), cfworkertest.Secret("mine"), time.Now()
	e, err := a.ReadWebhook(t.Context(), domain.NewSecret(secret), domain.Webhook{Headers: cfworkertest.Sign(secret, id, now, "kim@example.org", to, body), Body: body, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	m, err := a.FetchInbound(t.Context(), domain.Account{}, e.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTheEnvelopeCounts(t *testing.T) {
	m := fetch(t, "team@example.com", append(raw, 0xff, 0)) // mail can have any byte
	if m.Provenance != domain.EnvelopeVerified || len(m.EnvelopeRecipients) != 1 || m.EnvelopeRecipients[0] != "team@example.com" || m.ProviderMessageID != id ||
		m.Unreadable || m.Content.Subject != "Hi" || m.Content.To[0].Address != "victim@example.net" || m.Content.BodyText != "Hello\xff\x00" {
		t.Errorf("%+v", m)
	}
}

func nested(depth int) []byte {
	head, tail := "", "\r\nend\r\n"
	for i := range depth {
		head += fmt.Sprintf("Content-Type: multipart/mixed; boundary=\"b%d\"\r\n\r\n--b%d\r\n", i, i)
		tail += fmt.Sprintf("--b%d--\r\n", depth-1-i)
	}
	return []byte("Subject: Secret\r\n" + head + "\r\n" + tail)
}

func TestLimits(t *testing.T) {
	for name, c := range map[string]struct {
		raw []byte
		ok  bool
	}{
		"nested":          {nested(10), true},
		"nested too deep": {nested(11), false},
		"too many parts":  {[]byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n" + strings.Repeat("--b\r\n\r\nx\r\n", 501) + "--b--\r\n"), false},
		"a long text":     {[]byte("Subject: Secret\r\n\r\n" + strings.Repeat("x", 3<<20)), false},
		"no message":      {[]byte("nothing"), false},
	} {
		m := fetch(t, "team@example.com", c.raw)
		if m.Unreadable == c.ok || len(m.EnvelopeRecipients) != 1 || m.SizeBytes != int64(len(c.raw)) || !c.ok && (m.Content.Subject != "" || m.Content.BodyText != "") {
			t.Errorf("%s: unreadable is %v", name, m.Unreadable)
		}
	}
}

func TestDomains(t *testing.T) {
	answers := map[string][]*net.MX{
		"ready.example": {{Host: "route1.mx.cloudflare.net.", Pref: 12}, {Host: "Route2.MX.cloudflare.net.", Pref: 40}},
		"mixed.example": {{Host: "route1.mx.cloudflare.net.", Pref: 12}, {Host: "mail.example.net.", Pref: 5}},
		"alike.example": {{Host: "evilmx.cloudflare.net.example.", Pref: 1}},
	}
	a := cfworker.New(cfworker.Config{LookupMX: func(_ context.Context, name string) ([]*net.MX, error) {
		if name == "down.example" {
			return nil, &net.DNSError{IsTimeout: true}
		}
		if answers[name] == nil {
			return nil, &net.DNSError{IsNotFound: true}
		}
		return answers[name], nil
	}})
	for name, want := range map[string]domain.VerificationStatus{"ready.example": domain.StatusVerified, "mixed.example": domain.StatusFailed, "alike.example": domain.StatusFailed, "new.example": domain.StatusPending} {
		if got, err := a.VerifyDomain(t.Context(), domain.Account{}, name, domain.Inbound); err != nil || got.Status != want || len(got.Records) == 0 {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	if _, err := a.VerifyDomain(t.Context(), domain.Account{}, "down.example", domain.Inbound); err == nil {
		t.Error("a check without an answer")
	}
	if _, err := a.VerifyDomain(t.Context(), domain.Account{}, "ready.example", domain.Outbound); !errors.Is(err, domain.ErrUnsupported) {
		t.Errorf("outbound: %v", err)
	}
}

// harness runs the Worker with a message, and says what it did with it.
const harness = `
const { default: worker } = await import(process.env.WORKER);
const raw = Buffer.from(process.env.RAW, "base64");
let rejected = false;
const message = { from: "kim@example.org", to: "größe+tag@example.com", raw: new Blob([raw]).stream(), rawSize: raw.length, setReject() { rejected = true; } };
try {
  await worker.email(message, { UPLINK_WEBHOOK_URL: process.env.URL_, UPLINK_WEBHOOK_SECRET: process.env.SECRET + "\n" });
  console.log(rejected ? "rejected" : "done");
} catch (e) { console.log("failed"); }
`

// The Worker in contrib and this adapter have to agree.
func TestTheWorker(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("install node to test the Worker, as mise does")
	}
	worker, err := filepath.Abs("../../../contrib/cf-email-worker/worker.mjs")
	if err != nil {
		t.Fatal(err)
	}
	secret, body := cfworkertest.Secret("mine"), append(bytes.Clone(raw), 0xff, 0)
	for name, c := range map[string]struct {
		answers []int
		want    string
	}{
		"taken":           {[]int{200}, "done"},
		"taken later":     {[]int{503, 200}, "done"},
		"too large":       {[]int{400}, "rejected"},
		"a wrong secret":  {[]int{401}, "failed"},
		"never available": {[]int{503, 503, 503}, "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var ids []string
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				got, err := io.ReadAll(r.Body)
				e, wrong := cfworker.New(cfworker.Config{}).ReadWebhook(r.Context(), domain.NewSecret(secret), domain.Webhook{Headers: r.Header, Body: got, Now: time.Now()})
				if err != nil || wrong != nil || !bytes.Equal(got, body) || len(e.Envelope) != 1 || e.Envelope[0] != "größe+tag@example.com" {
					t.Errorf("%+v, %v, %v", e.Envelope, err, wrong)
				}
				ids = append(ids, e.ID)
				w.WriteHeader(c.answers[min(len(ids), len(c.answers))-1])
			}))
			defer s.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, node, "--input-type=module", "-e", harness)
			cmd.Env = append(os.Environ(), "WORKER="+worker, "RAW="+base64.StdEncoding.EncodeToString(body), "URL_="+s.URL+"/v1/webhooks/inbound/con_1", "SECRET="+secret, "NODE_TLS_REJECT_UNAUTHORIZED=0")
			out, err := cmd.Output()
			if err != nil || strings.TrimSpace(string(out)) != c.want {
				t.Errorf("%s, %v", out, err)
			}
			if len(ids) != len(c.answers) {
				t.Errorf("%d calls", len(ids))
			}
			for _, one := range ids {
				if one != ids[0] {
					t.Error("a repeat has another ID")
				}
			}
		})
	}
}
