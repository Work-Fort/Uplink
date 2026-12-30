// SPDX-License-Identifier: Apache-2.0

package mailgun_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailgun"
	"github.com/Work-Fort/Uplink/internal/infra/mailguntest"
)

const (
	signingKey = "synthetic-signing"
	storageKey = "BAABAgFsyntheticStorageKey_-01=="
)

var now = time.Unix(1_800_000_000, 0).UTC()

func account(region string) domain.Account {
	return domain.Account{ConnectionID: "con_1", Credential: domain.NewSecret(mailguntest.Credential("synthetic-api", signingKey, region))}
}

func setup() (*mailguntest.Server, *mailgun.Adapter) {
	s := mailguntest.New()
	return s, mailgun.New(mailgun.Config{Transport: s, Now: func() time.Time { return now }})
}

func message() domain.OutgoingMessage {
	return domain.OutgoingMessage{IdempotencyKey: "sub_1", Content: domain.MessageContent{From: domain.EmailAddress{Address: "team@example.com", DisplayName: "Team"}, Subject: "Plans", BodyText: "Hello"},
		Recipients: []domain.Recipient{{Address: "kim@example.org", Header: domain.HeaderTo}, {Address: "lee@example.org", Header: domain.HeaderCc},
			{Address: "hidden@example.org", Header: domain.HeaderBcc}, {Address: "kim@example.org", Header: domain.HeaderTo}}}
}

func TestCredential(t *testing.T) {
	for name, secret := range map[string]string{
		"not JSON":       "SECRET-VALUE",
		"unknown field":  `{"api_key":"SECRET-VALUE","webhook_signing_key":"SECRET-VALUE","region":"us","base_url":"https://SECRET-VALUE"}`,
		"no key":         `{"webhook_signing_key":"SECRET-VALUE","region":"us"}`,
		"no signing key": `{"api_key":"SECRET-VALUE","region":"us"}`,
		"no region":      `{"api_key":"SECRET-VALUE","webhook_signing_key":"SECRET-VALUE"}`,
		"other region":   `{"api_key":"SECRET-VALUE","webhook_signing_key":"SECRET-VALUE","region":"SECRET-VALUE"}`,
		"more after it":  mailguntest.Credential("SECRET-VALUE", "SECRET-VALUE", "us") + "{}",
	} {
		s, a := setup()
		_, err := a.Submit(t.Context(), domain.Account{Credential: domain.NewSecret(secret)}, message())
		if !errors.Is(err, domain.ErrRejected) || strings.Contains(err.Error(), "SECRET") || len(s.Calls()) != 0 {
			t.Errorf("%s: %v after %v", name, err, s.Calls())
		}
	}
}

func TestSubmit(t *testing.T) {
	for region, host := range map[string]string{"us": "api.mailgun.net", "eu": "api.eu.mailgun.net"} {
		s, a := setup()
		got, err := a.Submit(t.Context(), account(region), message())
		if err != nil || got.ProviderMessageID != "sub_1@example.com" {
			t.Fatalf("%+v, %v", got, err)
		}
		if calls := s.Calls(); !slices.Equal(calls, []string{"POST " + host + "/v3/example.com/messages.mime"}) || s.Keys()[0] != "synthetic-api" {
			t.Errorf("%v", calls)
		}
		m := s.Sent()[0]
		if !slices.Equal(m.To, []string{"kim@example.org", "lee@example.org", "hidden@example.org"}) || !slices.Equal(m.Fields, []string{"to", "to", "to", "message"}) {
			t.Errorf("%v %v", m.To, m.Fields)
		}
		if raw := string(m.Raw); strings.Contains(raw, "hidden@") || !strings.Contains(raw, "Message-ID: <sub_1@example.com>\r\n") || !strings.Contains(raw, "lee@example.org") {
			t.Error(raw)
		}
	}
	s, a := setup()
	hidden := message()
	hidden.Recipients = hidden.Recipients[2:3]
	if _, err := a.Submit(t.Context(), account("us"), hidden); err != nil || !strings.Contains(string(s.Sent()[0].Raw), "To: undisclosed-recipients:;") || strings.Contains(string(s.Sent()[0].Raw), "hidden@") {
		t.Errorf("%v", err)
	}
	if a.IdempotencyWindow() != 0 {
		t.Error("it can be repeated")
	}
}

func TestSubmitFailures(t *testing.T) {
	answer := func(status int, header http.Header, body any) func(*http.Request) (*http.Response, error) {
		return func(*http.Request) (*http.Response, error) { return mailguntest.Answer(status, header, body), nil }
	}
	quoting := mailguntest.Object{"message": "kim@example.org is bad"}
	for name, c := range map[string]struct {
		refuse func(*http.Request) (*http.Response, error)
		want   string
		wait   time.Duration
	}{
		"throttled":       {answer(429, http.Header{"Retry-After": {"90"}}, quoting), "throttled", 90 * time.Second},
		"throttled until": {answer(429, http.Header{"Retry-After": {now.Add(2 * time.Minute).Format(http.TimeFormat)}}, nil), "throttled", 2 * time.Minute},
		"throttled bare":  {answer(429, nil, nil), "throttled", time.Second},
		"refused":         {answer(400, nil, quoting), "rejected", 0},
		"wrong key":       {answer(401, nil, nil), "rejected", 0},
		"timeout":         {answer(408, nil, nil), "unknown", 0},
		"broken":          {answer(500, nil, quoting), "unknown", 0},
		"away":            {answer(503, http.Header{"Retry-After": {"5"}}, nil), "unknown", 0},
		"no ID":           {answer(200, nil, mailguntest.Object{}), "unknown", 0},
		"redirect":        {answer(307, http.Header{"Location": {"https://attacker.example/"}}, nil), "unknown", 0},
		"cut off":         {func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }, "unknown", 0},
	} {
		s, a := setup()
		s.Refuse(c.refuse)
		_, err := a.Submit(t.Context(), account("us"), message())
		got := "unknown"
		var throttled *domain.ThrottledError
		if errors.As(err, &throttled) {
			if got = "throttled"; !throttled.Until.Equal(now.Add(c.wait)) {
				t.Errorf("%s: until %s", name, throttled.Until)
			}
		} else if errors.Is(err, domain.ErrRejected) {
			got = "rejected"
		}
		if err == nil || got != c.want || strings.Contains(err.Error(), "@") || len(s.Calls()) != 1 {
			t.Errorf("%s: %v after %v", name, err, s.Calls())
		}
	}
	s, a := setup()
	s.Unreachable(true)
	var throttled *domain.ThrottledError
	if _, err := a.Submit(t.Context(), account("us"), message()); !errors.As(err, &throttled) {
		t.Errorf("unreachable: %v", err)
	}
}

// A real connection: a redirect isn't followed, and gets no key.
func TestNoRedirects(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	first := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer first.Close()
	a := mailgun.New(mailgun.Config{BaseURL: first.URL})
	if _, err := a.VerifyDomain(t.Context(), account("us"), "example.com", domain.Outbound); err == nil || reached {
		t.Errorf("%v, reached %t", err, reached)
	}
}

func TestVerifyDomain(t *testing.T) {
	type records = []mailguntest.Object
	txt := func(valid string) mailguntest.Object {
		return mailguntest.Object{"record_type": "TXT", "name": "example.com", "value": "v=spf1 include:mailgun.org ~all", "valid": valid, "is_active": true, "cached": []string{}}
	}
	mx := func(valid string) mailguntest.Object {
		return mailguntest.Object{"record_type": "MX", "value": "mxa.mailgun.org", "priority": "10", "valid": valid, "is_active": true, "cached": []string{}}
	}
	for name, c := range map[string]struct {
		state         string
		out, in       records
		wantOut, want domain.VerificationStatus
	}{
		"both":           {"active", records{txt("valid")}, records{mx("valid")}, domain.StatusVerified, domain.StatusVerified},
		"only sending":   {"active", records{txt("valid")}, records{mx("valid"), mx("unknown")}, domain.StatusVerified, domain.StatusPending},
		"only receiving": {"active", records{txt("valid"), txt("invalid")}, records{mx("valid")}, domain.StatusPending, domain.StatusVerified},
		"no records":     {"active", nil, records{}, domain.StatusPending, domain.StatusPending},
		"not active":     {"unverified", records{txt("valid")}, records{mx("valid")}, domain.StatusPending, domain.StatusPending},
		"no state":       {"", records{txt("valid")}, records{mx("valid")}, domain.StatusPending, domain.StatusPending},
		"disabled":       {"disabled", records{txt("valid")}, records{mx("valid")}, domain.StatusFailed, domain.StatusFailed},
	} {
		s, a := setup()
		s.SetDomain("example.com", mailguntest.Object{"domain": mailguntest.Object{"name": "example.com", "state": c.state}, "sending_dns_records": c.out, "receiving_dns_records": c.in})
		out, err := a.VerifyDomain(t.Context(), account("eu"), "example.com", domain.Outbound)
		if err != nil || out.Status != c.wantOut || len(out.Records) != len(c.out) {
			t.Errorf("%s, outbound: %+v, %v", name, out, err)
		}
		in, err := a.VerifyDomain(t.Context(), account("eu"), "example.com", domain.Inbound)
		if err != nil || in.Status != c.want || len(in.Records) != len(c.in) {
			t.Errorf("%s, inbound: %+v, %v", name, in, err)
		}
		if name == "both" {
			if r := in.Records[0]; r.Type != "MX" || r.Name != "example.com" || r.Value != "mxa.mailgun.org" || r.Priority == nil || *r.Priority != 10 || r.Status != domain.StatusVerified {
				t.Errorf("%+v", r)
			}
		}
		for _, call := range s.Calls() {
			if call != "GET api.eu.mailgun.net/v4/domains/example.com" {
				t.Error(call)
			}
		}
	}
	s, a := setup()
	if out, err := a.VerifyDomain(t.Context(), account("us"), "example.com", domain.Outbound); err != nil || out.Status != domain.StatusFailed {
		t.Errorf("a domain that isn't there: %+v, %v", out, err)
	}
	s.SetDomain("example.com", mailguntest.Object{"domain": mailguntest.Object{"name": "example.net", "state": "active"}})
	if _, err := a.VerifyDomain(t.Context(), account("us"), "example.com", domain.Outbound); err == nil {
		t.Error("the answer is for another domain")
	}
}

// ---- Webhooks

func readHook(a *mailgun.Adapter, header http.Header, body []byte) (domain.WebhookEvent, error) {
	return a.ReadWebhook(context.Background(), account("us").Credential, domain.Webhook{Headers: header, Body: body, Now: now})
}

func link(host, name string) string {
	return "https://" + host + "/v3/domains/" + name + "/messages/" + storageKey
}

func TestSignature(t *testing.T) {
	_, a := setup()
	event := mailguntest.Event("ev-1", "delivered", "sub_1@example.com", "kim@example.org")
	good := mailguntest.Sign(signingKey, now)
	header, body := mailguntest.Webhook(good, event)
	first, err := readHook(a, header, body)
	if err != nil || first.Kind != domain.WebhookDelivery || first.Once.Token != good.Token || len(first.Once.KeyFingerprint) != 64 {
		t.Fatalf("%+v, %v", first, err)
	}
	if strings.Contains(first.ID, "ev-1") || strings.Contains(fmt.Sprintf("%+v", first), signingKey) {
		t.Errorf("%+v", first)
	}
	// Another body with the same token is the same webhook.
	header, body = mailguntest.Webhook(good, mailguntest.Event("ev-2", "failed", "sub_2@example.com", "lee@example.org"))
	if again, err := readHook(a, header, body); err != nil || again.ID != first.ID || again.Once != first.Once {
		t.Errorf("%+v, %v", again, err)
	}
	other := mailguntest.Sign("synthetic-other", now)
	shifted := good
	shifted.Timestamp, shifted.Token = good.Timestamp+good.Token[:1], good.Token[1:]
	for name, s := range map[string]mailguntest.Signature{
		"none":        {},
		"another key": other,
		"old":         mailguntest.Sign(signingKey, now.Add(-6*time.Minute)),
		"early":       mailguntest.Sign(signingKey, now.Add(6*time.Minute)),
		"new time":    {Timestamp: fmt.Sprint(now.Unix() + 1), Token: good.Token, Signature: good.Signature},
		"new token":   {Timestamp: good.Timestamp, Token: other.Token, Signature: good.Signature},
		"shifted":     shifted,
	} {
		for kind, call := range map[string]func() (http.Header, []byte){
			"JSON": func() (http.Header, []byte) { return mailguntest.Webhook(s, event) },
			"form": func() (http.Header, []byte) {
				return mailguntest.Notice(s, map[string]string{"message-url": link("api.mailgun.net", "example.com")})
			},
		} {
			header, body := call()
			if _, err := readHook(a, header, body); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Errorf("%s, %s: %v", name, kind, err)
			}
		}
	}
	opened := mailguntest.Event("ev-3", "opened", "sub_1@example.com", "kim@example.org")
	header, body = mailguntest.Webhook(good, opened)
	if e, err := readHook(a, header, body); err != nil || e.Kind != domain.WebhookOther || e.Once.Token == "" {
		t.Errorf("%+v, %v", e, err)
	}
}

func TestStoredNotices(t *testing.T) {
	good := link("storage-us-east4.api.mailgun.net", "example.com")
	raw := "From: kim@example.org\r\nTo: Team <team@example.com>\r\nSubject: Hi\r\n\r\nHello"
	for name, c := range map[string]struct {
		fields map[string]string
		ok     bool
	}{
		"a link":           {map[string]string{"message-url": good, "recipient": "bcc@example.com"}, true},
		"a key":            {map[string]string{"storage-key": storageKey, "domain": "example.com"}, true},
		"both":             {map[string]string{"storage.url": good, "storage.key": storageKey}, true},
		"forward, raw":     {map[string]string{"body-mime": raw, "recipient": "team@example.com"}, false},
		"forward, parsed":  {map[string]string{"body-plain": "Hello", "recipient": "team@example.com", "domain": "example.com"}, false},
		"raw with a link":  {map[string]string{"body-mime": raw, "message-url": good}, false},
		"another host":     {map[string]string{"message-url": link("attacker.example", "example.com")}, false},
		"a similar host":   {map[string]string{"message-url": link("api.evilmailgun.net", "example.com")}, false},
		"a user":           {map[string]string{"message-url": link("api.mailgun.net@attacker.example", "example.com")}, false},
		"a port":           {map[string]string{"message-url": link("api.mailgun.net:8443", "example.com")}, false},
		"no TLS":           {map[string]string{"message-url": strings.Replace(good, "https", "http", 1)}, false},
		"a query":          {map[string]string{"message-url": good + "?x=1"}, false},
		"a fragment":       {map[string]string{"message-url": good + "#x"}, false},
		"another path":     {map[string]string{"message-url": "https://api.mailgun.net/v3/routes/" + storageKey}, false},
		"more path":        {map[string]string{"message-url": good + "/x"}, false},
		"an escaped slash": {map[string]string{"message-url": good + "%2F..%2Fx"}, false},
		"both domains":     {map[string]string{"message-url": good, "domain": "Example.com"}, true},
		"another domain":   {map[string]string{"message-url": good, "domain": "example.net"}, false},
		"another region":   {map[string]string{"message-url": link("api.eu.mailgun.net", "example.com")}, false},
		"EU storage":       {map[string]string{"message-url": link("storage-1.api.eu.mailgun.net", "example.com")}, false},
		"not an API host":  {map[string]string{"message-url": link("www.mailgun.net", "example.com")}, false},
		"two keys":         {map[string]string{"message-url": good, "storage-key": storageKey + "x"}, false},
		"a path as a key":  {map[string]string{"storage-key": "../../../domains/example.net", "domain": "example.com"}, false},
		"a long key":       {map[string]string{"storage-key": strings.Repeat("a", 600), "domain": "example.com"}, false},
		"no domain":        {map[string]string{"storage-key": storageKey}, false},
	} {
		s, a := setup()
		s.Store("example.com", storageKey, []byte(raw))
		header, body := mailguntest.Notice(mailguntest.Sign(signingKey, now), c.fields)
		e, err := readHook(a, header, body)
		if !c.ok {
			if !errors.Is(err, domain.ErrInvalid) {
				t.Errorf("%s: %+v, %v", name, e, err)
			}
			continue
		}
		if err != nil || e.Kind != domain.WebhookInbound {
			t.Errorf("%s: %+v, %v", name, e, err)
			continue
		}
		if of, err := a.InboundDomain(e.Payload); err != nil || of != "example.com" {
			t.Errorf("%s: %q, %v", name, of, err)
		}
		m, err := a.FetchInbound(t.Context(), account("eu"), e.Payload)
		if err != nil || m.Provenance != domain.AmbiguousUnproven || m.EnvelopeRecipients != nil || m.Content.Subject != "Hi" || !slices.Contains(m.Claimed, "team@example.com") {
			t.Errorf("%s: %+v, %v", name, m, err)
		}
		if got := s.Calls(); !slices.Equal(got, []string{"GET api.eu.mailgun.net/v3/domains/example.com/messages/" + storageKey}) {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Other forms of the same notice.
func TestNoticeForms(t *testing.T) {
	_, a := setup()
	sign := mailguntest.Sign(signingKey, now)
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for k, v := range map[string]string{"timestamp": sign.Timestamp, "token": sign.Token, "signature": sign.Signature, "message-url": link("api.mailgun.net", "example.com"), "body-plain": strings.Repeat("long ", 9999)} {
		if err := w.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if e, err := readHook(a, http.Header{"Content-Type": {w.FormDataContentType()}}, body.Bytes()); err != nil || e.Kind != domain.WebhookInbound {
		t.Errorf("%+v, %v", e, err)
	}
	for _, where := range []any{link("api.mailgun.net", "example.com"), []string{link("api.mailgun.net", "example.com")}} {
		header, raw := mailguntest.Webhook(sign, mailguntest.Object{"event": "stored", "storage": mailguntest.Object{"key": storageKey, "url": where}})
		if e, err := readHook(a, header, raw); err != nil || e.Kind != domain.WebhookInbound {
			t.Errorf("%+v, %v", e, err)
		}
	}
	header, raw := mailguntest.Webhook(sign, mailguntest.Object{"event": "stored", "storage": mailguntest.Object{"key": storageKey,
		"url": []string{link("api.mailgun.net", "example.com"), link("api.mailgun.net", "example.net")}}})
	if _, err := readHook(a, header, raw); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("two domains: %v", err)
	}
}

func TestFetchFailures(t *testing.T) {
	s, a := setup()
	header, body := mailguntest.Notice(mailguntest.Sign(signingKey, now), map[string]string{"message-url": link("api.mailgun.net", "example.com"), "recipient": "team@example.com"})
	e, err := readHook(a, header, body)
	if err != nil {
		t.Fatal(err)
	}
	// Without the message nothing says that there was one.
	if m, err := a.FetchInbound(t.Context(), account("us"), e.Payload); err == nil || len(m.Claimed) != 0 {
		t.Errorf("%+v, %v", m, err)
	}
	s.Store("example.com", storageKey, []byte("no header at all"))
	if m, err := a.FetchInbound(t.Context(), account("us"), e.Payload); err != nil || !m.Unreadable || m.Content.BodyText != "" {
		t.Errorf("%+v, %v", m, err)
	}
	s.Store("example.com", storageKey, append([]byte("Subject: large\r\n\r\n"), bytes.Repeat([]byte("a"), 40<<20)...))
	if m, err := a.FetchInbound(t.Context(), account("us"), e.Payload); err != nil || !m.Unreadable || m.SizeBytes <= 40<<20 {
		t.Errorf("%d, %v", m.SizeBytes, err)
	}
}

// ---- Logs

func TestProveDeliveries(t *testing.T) {
	s, a := setup()
	const id = "sub_1@example.com"
	q := domain.DeliveryQuery{Domain: "example.com", IdempotencyKey: "sub_1", Since: now.Add(-time.Hour), Until: now.Add(time.Minute)}
	item := func(name, event string, more mailguntest.Object) mailguntest.Object {
		return mailguntest.Item(name, event, id, "Kim@example.org", now.Add(-time.Minute), more)
	}
	flag := func(name string, is bool) mailguntest.Object {
		flags := mailguntest.Object{"is-authenticated": true}
		flags[name] = is
		return mailguntest.Object{"flags": flags}
	}
	failed := func(severity, reason, bounce string) mailguntest.Object {
		return mailguntest.Object{"severity": severity, "reason": reason, "delivery-status": mailguntest.Object{"bounce-type": bounce}}
	}
	s.Log(
		item("later", "delivered", mailguntest.Object{"@timestamp": now.Format(time.RFC3339Nano)}),
		item("ok", "delivered", nil),
		item("temporary", "failed", failed("temporary", "generic", "soft")),
		item("hard", "failed", failed("permanent", "bounce", "hard")),
		item("old", "failed", failed("permanent", "old", "")),
		item("soft", "failed", failed("permanent", "bounce", "soft")),
		item("before", "failed", failed("permanent", "suppress-complaint", "")),
		item("complained", "complained", flag("is-authenticated", false)),
	)
	want := []string{"ok DELIVERED ", "temporary DEFERRED ", "hard BOUNCED " + string(domain.SuppressedHardBounce), "old BOUNCED ", "soft BOUNCED ",
		"before BOUNCED " + string(domain.SuppressedComplaint), "complained COMPLAINED " + string(domain.SuppressedComplaint), "later DELIVERED "}
	// None of these is clearly about the message.
	s.Log(
		mailguntest.Item("other-message", "delivered", "sub_2@example.com", "kim@example.org", now, nil),
		item("other-domain", "delivered", mailguntest.Object{"domain": mailguntest.Object{"name": "example.net"}}),
		item("no-severity", "failed", nil),
		item("opened", "opened", nil),
		item("routed", "delivered", flag("is-routed", true)),
		item("test", "delivered", flag("is-test-mode", true)),
		item("sent-in", "delivered", flag("is-authenticated", false)),
		item("no-flags", "delivered", mailguntest.Object{"flags": nil}),
		item("no-time", "delivered", mailguntest.Object{"@timestamp": "yesterday"}),
		item("too-early", "delivered", mailguntest.Object{"@timestamp": now.Add(-2 * time.Hour).Format(time.RFC3339)}),
		item("nobody", "delivered", mailguntest.Object{"recipient": ""}),
		item("", "delivered", nil),
	)
	for i := range 200 { // more than one page
		s.Log(item(fmt.Sprint("opened-", i), "opened", nil))
	}
	last := item("last-page", "delivered", nil)
	s.Log(last)
	want = slices.Insert(want, len(want)-1, "last-page DELIVERED ")

	found, err := a.ProveDeliveries(t.Context(), account("eu"), q)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range found {
		got = append(got, fmt.Sprintf("%s %s %s", p.ID, p.State, p.Suppress))
		if p.ProviderMessageID != id || !slices.Equal(p.Recipients, []string{"kim@example.org"}) {
			t.Errorf("%+v", p)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if calls := s.Calls(); len(calls) != 3 || calls[0] != "POST api.eu.mailgun.net/v1/analytics/logs" {
		t.Errorf("%v", calls)
	}
	asked := fmt.Sprint(s.Queries()[0])
	for _, part := range []string{"attribute:domain comparator:= values:[map[label:example.com value:example.com]]", "attribute:message_id comparator:= values:[map[label:" + id + " value:" + id + "]]",
		"end:" + q.Until.Format(time.RFC1123Z), "start:" + q.Since.Format(time.RFC1123Z), "include_subaccounts:false"} {
		if !strings.Contains(asked, part) {
			t.Errorf("%q isn't in %s", part, asked)
		}
	}
}

// A link has to be of the connection's region, and agree with the domain that is named.
func TestStoredLinks(t *testing.T) {
	_, a := setup()
	for _, c := range []struct {
		region, host string
		domain       any
		ok           bool
	}{
		{"us", "api.mailgun.net", nil, true},
		{"us", "storage-us-east4.api.mailgun.net", "example.com", true},
		{"us", "api.mailgun.net", mailguntest.Object{"name": "EXAMPLE.com"}, true},
		{"us", "api.mailgun.net", "example.net", false},
		{"us", "api.mailgun.net", mailguntest.Object{"name": "example.net"}, false},
		{"us", "api.eu.mailgun.net", nil, false},
		{"us", "storage-1.api.eu.mailgun.net", nil, false},
		{"us", "evilapi.mailgun.net", nil, false},
		{"eu", "api.eu.mailgun.net", nil, true},
		{"eu", "storage-1.api.eu.mailgun.net", nil, true},
		{"eu", "api.mailgun.net", nil, false},
		{"eu", "storage-us-east4.api.mailgun.net", nil, false},
		{"eu", "eu.mailgun.net", nil, false},
	} {
		data := mailguntest.Object{"event": "stored", "storage": mailguntest.Object{"key": storageKey, "url": link(c.host, "example.com")}}
		if c.domain != nil {
			data["domain"] = c.domain
		}
		header, body := mailguntest.Webhook(mailguntest.Sign(signingKey, now), data)
		e, err := a.ReadWebhook(t.Context(), account(c.region).Credential, domain.Webhook{Headers: header, Body: body, Now: now})
		if c.ok && (err != nil || e.Kind != domain.WebhookInbound) || !c.ok && !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("%+v: %+v, %v", c, e, err)
		}
	}
	// Two domain fields that differ say nothing.
	sign := mailguntest.Sign(signingKey, now)
	form := url.Values{"timestamp": {sign.Timestamp}, "token": {sign.Token}, "signature": {sign.Signature},
		"message-url": {link("api.mailgun.net", "example.com")}, "domain": {"example.com", "example.net"}}
	if _, err := readHook(a, http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, []byte(form.Encode())); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("two domain fields: %v", err)
	}
}
