// SPDX-License-Identifier: Apache-2.0

package resend_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/resend"
	"github.com/Work-Fort/Uplink/internal/infra/resendtest"
)

type object = map[string]any

var account = domain.Account{ConnectionID: "con_1", Credential: domain.NewSecret("synthetic")}

// adapterFor is the real adapter, for a small Resend.
func adapterFor(s *resendtest.Server) *resend.Adapter {
	return resend.New(resend.Config{BaseURL: s.URL, DownloadHosts: []string{"127.0.0.1"}, Transport: s.Client().Transport, Now: func() time.Time { return s.Now() }})
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}

func TestSignatures(t *testing.T) {
	now := time.Now()
	body := resendtest.Event("email.delivered", "e-1", object{"to": []string{"kim@example.org"}})
	mine, old, other := resendtest.Secret("mine"), resendtest.Secret("old"), resendtest.Secret("other")
	signed := func(at time.Time) http.Header { return resendtest.Sign(mine, "msg_1", at, body) }
	without := func(name string) http.Header {
		h := signed(now)
		h.Del(name)
		return h
	}
	with := func(name, value string) http.Header {
		h := signed(now)
		h.Set(name, value)
		return h
	}
	twice := signed(now)
	twice.Add("svix-id", "msg_2")
	for name, c := range map[string]struct {
		secret string
		header http.Header
		body   []byte
		ok     bool
	}{
		"right":                 {mine, signed(now), body, true},
		"one of two endpoints":  {old + "\n" + mine, signed(now), body, true},
		"a little late":         {mine, signed(now.Add(-4 * time.Minute)), body, true},
		"of another endpoint":   {other, signed(now), body, false},
		"no secret":             {"", signed(now), body, false},
		"an API key":            {"re_synthetic", signed(now), body, false},
		"an empty secret":       {"whsec_", signed(now), body, false},
		"other bytes":           {mine, signed(now), append([]byte(" "), body...), false},
		"not JSON and unsigned": {mine, http.Header{}, []byte("{"), false},
		"no signature":          {mine, without("svix-signature"), body, false},
		"no ID":                 {mine, without("svix-id"), body, false},
		"no time":               {mine, without("svix-timestamp"), body, false},
		"another ID":            {mine, with("svix-id", "msg_2"), body, false},
		"a renewed time":        {mine, with("svix-timestamp", fmt.Sprint(now.Unix()+1)), body, false},
		"two IDs":               {mine, twice, body, false},
		"expired":               {mine, signed(now.Add(-6 * time.Minute)), body, false},
		"from the future":       {mine, signed(now.Add(6 * time.Minute)), body, false},
	} {
		e, err := resend.New(resend.Config{}).ReadWebhook(t.Context(), domain.NewSecret(c.secret), domain.Webhook{Headers: c.header, Body: c.body, Now: now})
		if c.ok && (err != nil || e.ID != "msg_1" || e.Kind != domain.WebhookDelivery) || !c.ok && !errors.Is(err, domain.ErrUnauthenticated) {
			t.Errorf("%s: %+v, %v", name, e, err)
		}
		if strings.Contains(string(e.Payload), "Secret subject") {
			t.Errorf("%s: more is kept than needed: %s", name, e.Payload)
		}
	}
}

func TestDeliveryEvents(t *testing.T) {
	a, now, secret := resend.New(resend.Config{}), time.Now(), resendtest.Secret("mine")
	to := func(list ...string) object {
		return object{"to": list, "tags": object{"uplink_submission": "sub_1"}}
	}
	bounce := func(kind string) object {
		d := to("Kim <Kim@example.org>")
		d["bounce"] = object{"type": kind}
		return d
	}
	for name, c := range map[string]struct {
		kind     string
		data     object
		state    domain.RecipientState
		suppress domain.SuppressionReason
	}{
		"delivered":     {"email.delivered", to("kim@example.org"), domain.RecipientDelivered, ""},
		"delayed":       {"email.delivery_delayed", to("kim@example.org"), domain.RecipientDeferred, ""},
		"hard bounce":   {"email.bounced", bounce("Permanent"), domain.RecipientBounced, domain.SuppressedHardBounce},
		"soft bounce":   {"email.bounced", bounce("Temporary"), domain.RecipientBounced, ""},
		"complaint":     {"email.complained", to("kim@example.org"), domain.RecipientComplained, domain.SuppressedComplaint},
		"everyone":      {"email.delivered", to("kim@example.org", "lee@example.org"), "", ""},
		"nobody":        {"email.bounced", to(), "", ""},
		"another event": {"email.opened", to("kim@example.org"), "", ""},
	} {
		body := resendtest.Event(c.kind, "e-1", c.data)
		e, err := a.ReadWebhook(t.Context(), domain.NewSecret(secret), domain.Webhook{Headers: resendtest.Sign(secret, "msg_1", now, body), Body: body, Now: now})
		if err != nil {
			t.Fatal(name, err)
		}
		if name == "another event" {
			same(t, name, e, domain.WebhookEvent{ID: "msg_1", Kind: domain.WebhookOther})
			continue
		}
		news, err := a.DeliveryEvents(e.Payload)
		if c.state == "" {
			if err != nil || len(news) != 0 {
				t.Errorf("%s: %+v, %v", name, news, err)
			}
			continue
		}
		if err != nil || len(news) != 1 || !strings.EqualFold(news[0].Recipients[0], "kim@example.org") {
			t.Fatalf("%s: %+v, %v", name, news, err)
		}
		if n := news[0]; n.State != c.state || n.Suppress != c.suppress || n.ProviderMessageID != "e-1" || n.IdempotencyKey != "sub_1" || n.OccurredAt.IsZero() {
			t.Errorf("%s: %+v", name, n)
		}
	}
}

func outgoing(to ...domain.Recipient) domain.OutgoingMessage {
	return domain.OutgoingMessage{IdempotencyKey: "sub_1", Recipients: to, InReplyTo: "<first@example.org>",
		Content: domain.MessageContent{From: domain.EmailAddress{Address: "team@example.com", DisplayName: "Té, am"}, Subject: "Plans", BodyText: "Hello",
			To:          []domain.EmailAddress{{Address: "kim@example.org", DisplayName: "Kim"}, {Address: "gone@example.org"}},
			Attachments: []domain.StoredObject{{Filename: "a.txt", MediaType: "text/plain", SizeBytes: 3}}},
		Open: func(context.Context, domain.StoredObject) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("abc")), nil
		}}
}

func TestSubmit(t *testing.T) {
	s := resendtest.For(t)
	a := adapterFor(s)
	kim, bcc := domain.Recipient{Address: "kim@example.org", Header: domain.HeaderTo}, domain.Recipient{Address: "hidden@example.org", Header: domain.HeaderBcc}
	for range 2 {
		r, err := a.Submit(t.Context(), account, outgoing(kim, bcc))
		if err != nil || r.ProviderMessageID != "re-msg-1" {
			t.Fatalf("%+v, %v", r, err)
		}
	}
	sent := s.Sent()
	if len(sent) != 1 || sent[0].Key != "sub_1" || sent[0].Account != "synthetic" {
		t.Fatalf("%+v", sent)
	}
	same(t, "the message", sent[0].Body, object{"from": "=?utf-8?b?VMOpLCBhbQ==?= <team@example.com>", "to": []any{`"Kim" <kim@example.org>`}, "bcc": []any{"hidden@example.org"},
		"subject": "Plans", "text": "Hello", "headers": object{"In-Reply-To": "<first@example.org>", "References": "<first@example.org>"},
		"attachments": []any{object{"filename": "a.txt", "content": "YWJj", "content_type": "text/plain"}},
		"tags":        []any{object{"name": "uplink_submission", "value": "sub_1"}}})

	// Hidden recipients never see each other.
	if _, err := a.Submit(t.Context(), account, outgoing(bcc, domain.Recipient{Address: "hidden2@example.org", Header: domain.HeaderBcc})); !errors.Is(err, domain.ErrRejected) {
		t.Errorf("%v", err)
	}
	r, key, err := a.FindSubmission(t.Context(), account, "re-msg-1")
	if err != nil || key != "sub_1" || r.AcceptedAt.Year() != 2026 {
		t.Errorf("%+v, %q, %v", r, key, err)
	}
	if _, key, err := a.FindSubmission(t.Context(), account, "re-msg-9"); err != nil || key != "" {
		t.Errorf("%q, %v", key, err)
	}
}

func TestRefusals(t *testing.T) {
	s := resendtest.For(t)
	now := time.Date(2026, 5, 31, 23, 30, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	kim := domain.Recipient{Address: "kim@example.org", Header: domain.HeaderTo}
	for name, c := range map[string]struct {
		status int
		after  string
		want   string
	}{
		"validation_error":               {422, "", "rejected"},
		"restricted_api_key":             {403, "", "rejected"},
		"rate_limit_exceeded":            {429, "7", "wait 7s false"},
		"daily_quota_exceeded":           {429, "", "wait 30m0s true"}, // until midnight, UTC
		"monthly_quota_exceeded":         {429, "3600", "wait 1h0m0s true"},
		"invalid_idempotent_request":     {409, "", "unknown"}, // Resend has something with the key
		"concurrent_idempotent_requests": {409, "", "unknown"},
		"application_error":              {500, "", "unknown"},
		"moved":                          {307, "", "unknown"},
	} {
		s.Refuse(func(w http.ResponseWriter, _ *http.Request) bool {
			if c.after != "" {
				w.Header().Set("Retry-After", c.after)
			}
			w.Header().Set("Location", "/emails")
			resendtest.Error(w, c.status, name)
			return true
		})
		_, err := adapterFor(s).Submit(t.Context(), account, outgoing(kim))
		var throttled *domain.ThrottledError
		got := "unknown"
		if errors.Is(err, domain.ErrRejected) {
			got = "rejected"
		} else if errors.As(err, &throttled) {
			got = fmt.Sprintf("wait %s %v", throttled.Until.Sub(now), throttled.Quota)
		}
		if err == nil || got != c.want || strings.Contains(err.Error(), "example.org") || strings.Contains(err.Error(), "synthetic") {
			t.Errorf("%s: %s (%v), want %s", name, got, err, c.want)
		}
	}
}

// ---- Receiving

func payload(t *testing.T, id string, data object) []byte {
	t.Helper()
	secret, now := resendtest.Secret("mine"), time.Now()
	body := resendtest.Event("email.received", id, data)
	e, err := resend.New(resend.Config{}).ReadWebhook(t.Context(), domain.NewSecret(secret), domain.Webhook{Headers: resendtest.Sign(secret, "msg_1", now, body), Body: body, Now: now})
	if err != nil || e.Kind != domain.WebhookInbound {
		t.Fatalf("%+v, %v", e, err)
	}
	return e.Payload
}

func lines(l ...string) []byte { return []byte(strings.Join(l, "\r\n")) }

func TestFetchInbound(t *testing.T) {
	s := resendtest.For(t)
	s.Receive("in-1", lines("From: =?iso-8859-1?q?Jos=E9?= <kim@example.org>", "To: Victim <victim@example.com>", "Subject: =?utf-8?b?UGzDpG5l?=",
		"Message-ID: <m2@example.org>", "References: <m1@example.org> <m0@example.org>", "Date: Mon, 02 Mar 2026 10:00:00 +0100", "MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="a"`, "", "--a", `Content-Type: multipart/alternative; boundary="b"`, "",
		"--b", "Content-Type: text/plain; charset=iso-8859-1", "Content-Transfer-Encoding: quoted-printable", "", "Gr=FC=DFe", "--b", "Content-Type: text/html", "", "<p>Hi</p>", "--b--",
		"--a", "Content-Type: application/pdf", `Content-Disposition: attachment; filename="p.pdf"`, "Content-Transfer-Encoding: base64", "", "YW", "Jj", "--a--", ""),
		object{"to": []string{"team@example.com"}, "received_for": []string{"forged@example.com"}, "authentication": object{"spf": "pass", "dkim": "gray", "dmarc": "fail"}})
	// The link in the event must never be followed.
	m, err := adapterFor(s).FetchInbound(t.Context(), account, payload(t, "in-1", object{"to": []string{"team@example.com"}, "raw": object{"download_url": "https://attacker.example/x"}}))
	if err != nil {
		t.Fatal(err)
	}
	if m.Provenance != domain.AmbiguousUnproven || len(m.EnvelopeRecipients) != 0 || m.ProviderMessageID != "in-1" || m.Unreadable {
		t.Errorf("%+v", m)
	}
	same(t, "the content", m.Content, domain.MessageContent{From: domain.EmailAddress{Address: "kim@example.org", DisplayName: "José"}, To: []domain.EmailAddress{{Address: "victim@example.com", DisplayName: "Victim"}},
		Subject: "Pläne", BodyText: "Grüße", SPF: "pass", DMARC: "fail", MessageID: "<m2@example.org>", SentAt: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)})
	same(t, "the files", m.Files, []domain.InboundFile{{Filename: "p.pdf", MediaType: "application/pdf", Data: []byte("abc")}})
	if m.HTML != "<p>Hi</p>" || m.ThreadID != "<m1@example.org>" {
		t.Errorf("%q, %q", m.HTML, m.ThreadID)
	}
}

func nested(depth int) []byte {
	head, tail := "", "\r\nend\r\n"
	for i := range depth {
		head += fmt.Sprintf("Content-Type: multipart/mixed; boundary=\"b%d\"\r\n\r\n--b%d\r\n", i, i)
		tail += fmt.Sprintf("--b%d--\r\n", depth-1-i)
	}
	return []byte("From: kim@example.org\r\n" + head + "\r\n" + tail)
}

func parts(n int, header, body string) []byte {
	return []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n" + strings.Repeat("--b\r\n"+header+"\r\n\r\n"+body+"\r\n", n) + "--b--\r\n")
}

func TestLimits(t *testing.T) {
	s := resendtest.For(t)
	file := "Content-Disposition: attachment; filename=a"
	large := base64.StdEncoding.EncodeToString(make([]byte, 21<<20))
	for name, c := range map[string]struct {
		raw []byte
		ok  bool
	}{
		"nested":            {nested(10), true},
		"nested too deep":   {nested(11), false},
		"parts":             {parts(400, "Content-Type: text/plain", "x"), true},
		"too many parts":    {parts(500, "Content-Type: text/plain", "x"), false},
		"files":             {parts(100, file, "x"), true},
		"too many files":    {parts(101, file, "x"), false},
		"a large file":      {parts(1, file, strings.Repeat("x", 26<<20)), false},
		"large files":       {parts(2, file+"\r\nContent-Transfer-Encoding: base64", large), false}, // raw too
		"a long text":       {lines("From: kim@example.org", "", strings.Repeat("x", 3<<20)), false},
		"a large message":   {bytes.Repeat([]byte("x"), 41<<20), false},
		"no headers":        {[]byte("nothing"), false},
		"no boundary":       {lines("Content-Type: multipart/mixed", "", "x"), false},
		"cut off":           {lines("Content-Type: multipart/mixed; boundary=b", "", "--b", "", "x"), false},
		"not really Base64": {lines("Content-Transfer-Encoding: base64", "", "!!!!"), false},
	} {
		id := "in-" + strings.ReplaceAll(name, " ", "-")
		s.Receive(id, c.raw, object{"to": []string{"team@example.com"}})
		m, err := adapterFor(s).FetchInbound(t.Context(), account, payload(t, id, nil))
		if err != nil || m.Unreadable == c.ok {
			t.Errorf("%s: unreadable is %v, %v", name, m.Unreadable, err)
		}
		if m.Unreadable && (len(m.Files) > 0 || m.Content.BodyText != "" || len(m.Claimed) != 1) {
			t.Errorf("%s: something is kept", name)
		}
	}
}

func TestFetchFailures(t *testing.T) {
	s := resendtest.For(t)
	raw := lines("From: kim@example.org", "", "x")
	s.Receive("in-host", raw, object{"raw": object{"download_url": "https://attacker.example/x"}})
	s.Receive("in-http", raw, object{"raw": object{"download_url": "http://127.0.0.1/x"}})
	s.Receive("in-none", raw, object{"raw": nil})
	s.Receive("in-other", raw, object{"id": "in-1"})
	for id, want := range map[string]string{"in-host": "error", "in-http": "error", "in-other": "error", "in-none": "unreadable", "in-gone": "unreadable"} {
		m, err := adapterFor(s).FetchInbound(t.Context(), account, payload(t, id, object{"to": []string{"team@example.com"}}))
		if (err != nil) != (want == "error") || m.Unreadable != (want == "unreadable") || len(m.Claimed) == 0 || m.ProviderMessageID != id {
			t.Errorf("%s: %+v, %v", id, m, err)
		}
		if err != nil && strings.Contains(err.Error(), "://") {
			t.Errorf("%s: the link is in the error: %v", id, err)
		}
	}
	s.Refuse(func(w http.ResponseWriter, _ *http.Request) bool {
		resendtest.Error(w, http.StatusTooManyRequests, "rate_limit_exceeded")
		return true
	})
	var throttled *domain.ThrottledError
	if _, err := adapterFor(s).FetchInbound(t.Context(), account, payload(t, "in-none", nil)); !errors.As(err, &throttled) {
		t.Errorf("%v", err)
	}
}

// ---- Domains

func TestDomains(t *testing.T) {
	s := resendtest.For(t)
	record := func(kind, name, dns, status string) object {
		return object{"record": kind, "name": name, "type": dns, "value": "v", "status": status, "priority": 10}
	}
	add := func(name, status, sending, receiving string, records ...object) {
		s.AddDomain(object{"id": "id-" + name, "name": name, "status": status, "capabilities": object{"sending": sending, "receiving": receiving}, "records": records})
	}
	add("ready.example", "verified", "enabled", "enabled", record("SPF", "send", "TXT", "verified"), record("DKIM", "resend._domainkey", "TXT", "verified"), record("Receiving", "", "MX", "verified"))
	add("half.example", "partially_verified", "enabled", "enabled", record("SPF", "send", "TXT", "verified"), record("Receiving", "half.example", "MX", "pending"))
	add("new.example", "not_started", "enabled", "disabled", record("SPF", "send", "TXT", "not_started"), record("Tracking", "links", "CNAME", "not_started"))
	add("bad.example", "failed", "enabled", "disabled", record("DKIM", "k", "TXT", "failed"))
	for _, c := range []struct {
		name      string
		direction domain.Direction
		want      domain.VerificationStatus
		records   string
	}{
		{"ready.example", domain.Outbound, domain.StatusVerified, "send.ready.example resend._domainkey.ready.example"},
		{"ready.example", domain.Inbound, domain.StatusVerified, "ready.example"},
		{"half.example", domain.Outbound, domain.StatusVerified, "send.half.example"},
		{"half.example", domain.Inbound, domain.StatusPending, "half.example"},
		{"new.example", domain.Outbound, domain.StatusPending, "send.new.example"},
		{"new.example", domain.Inbound, domain.StatusFailed, ""},
		{"bad.example", domain.Outbound, domain.StatusFailed, "k.bad.example"},
		{"other.example", domain.Outbound, domain.StatusFailed, ""},
	} {
		before := len(s.Calls())
		got, err := adapterFor(s).VerifyDomain(t.Context(), account, c.name, c.direction)
		var names []string
		for _, r := range got.Records {
			names = append(names, r.Name)
		}
		if err != nil || got.Status != c.want || strings.Join(names, " ") != c.records {
			t.Errorf("%s %s: %+v, %v", c.name, c.direction, got, err)
		}
		calls := strings.Join(s.Calls()[before:], " ")
		if asked := strings.Contains(calls, "/verify"); asked != (c.want != domain.StatusVerified && c.name != "other.example") {
			t.Errorf("%s %s: %s", c.name, c.direction, calls)
		}
	}
}

// ---- The probe

func TestProbe(t *testing.T) {
	messages, err := resend.ProbeMessages("mail.example.com", "me@example.org", "outsider@example.net")
	if err != nil {
		t.Fatal(err)
	}
	header := func(data []byte, name string) (out []string) {
		for l := range strings.SplitSeq(string(data), "\r\n") {
			if v, ok := strings.CutPrefix(l, name+": "); ok {
				out = append(out, v)
			}
		}
		return out
	}
	for name, c := range map[string]struct {
		shown func(to string, data []byte) object
		lose  string
		want  []string
	}{
		"shows the envelope": {func(to string, _ []byte) object { return object{"to": []string{to}} }, "", []string{"to", "to+cc+bcc"}},
		"shows the header":   {func(_ string, d []byte) object { return object{"to": header(d, "To")} }, "", nil},
		"loses one":          {func(to string, _ []byte) object { return object{"to": []string{to}} }, "Bcc only", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, n := resendtest.For(t), 0
			send := func(_ context.Context, _ string, to []string, data []byte) error {
				for _, one := range to {
					n++
					shown := c.shown(one, data)
					shown["subject"] = header(data, "Subject")[0]
					if c.lose == "" || !strings.Contains(string(data), c.lose) {
						s.Receive(fmt.Sprintf("in-%d", n), data, shown)
					}
				}
				return nil
			}
			results, err := adapterFor(s).Probe(t.Context(), account.Credential, "me@example.org", messages, send, 4*time.Second)
			if err != nil || len(results) != 6 {
				t.Fatalf("%+v, %v", results, err)
			}
			same(t, "exact fields", resend.Exact(results), c.want)
		})
	}
	if _, err := resend.ProbeMessages("mail.example.com", "me@example.org", "a@mail.example.com"); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("%v", err)
	}
}
