// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/dbtest"
	"github.com/Work-Fort/Uplink/internal/infra/mailhtml"
	"github.com/Work-Fort/Uplink/internal/infra/resend"
	"github.com/Work-Fort/Uplink/internal/infra/resendtest"
)

type object = map[string]any

// adapterFor is the real adapter, for a small Resend.
func adapterFor(s *resendtest.Server) *resend.Adapter {
	return resend.New(resend.Config{BaseURL: s.URL, DownloadHosts: []string{"127.0.0.1"}, Transport: s.Client().Transport, Now: func() time.Time { return s.Now() }})
}

// wired is a Fort that uses the real adapter with a small Resend.
type wired struct {
	*fort
	resend *resendtest.Server
	hooks  *app.Webhooks
	events int
}

func (f *fort) wire(s *resendtest.Server, adapter domain.EmailProvider, store domain.WebhookStore) *wired {
	adapters := domain.ProviderRegistry{domain.AdapterResend: adapter}
	f.send = app.NewDispatcher(f.Store, f.auth, adapters, secrets{}, f.objects, mailhtml.Reader{}, f.now)
	return &wired{fort: f, resend: s, hooks: app.NewWebhooks(f.Store, store, f.Store, adapters, secrets{}, f.in, f.send, f.now)}
}

func eachWired(t *testing.T, test func(f *wired)) {
	t.Helper()
	each(t, func(f *fort) {
		s := resendtest.For(f.T)
		s.Now = f.now
		test(f.wire(s, adapterFor(s), f.Store))
	})
}

// call is a webhook as Resend makes it.
func (f *wired) call(id, kind, emailID string, data object) error {
	body := resendtest.Event(kind, emailID, data)
	return f.hooks.Accept(f.Context(), f.conn.ID, resendtest.Sign(resendtest.Secret("mail-main.webhook"), id, f.now(), body), bytes.NewReader(body))
}

// event is a new webhook that is processed.
func (f *wired) event(kind, emailID string, data object) {
	f.Helper()
	f.events++
	f.ok(f.call(fmt.Sprint("msg_", f.events), kind, emailID, data))
	f.ok(f.hooks.Once(f.Context()))
}

func (f *wired) state(id string, want domain.SubmissionState, sent int) domain.Submission {
	f.Helper()
	s := f.submission(id)
	if s.State != want || len(f.resend.Sent()) != sent {
		f.Fatalf("%s (%s) with %d sent, want %s with %d", s.State, s.FailureReason, len(f.resend.Sent()), want, sent)
	}
	return s
}

func recipients(s domain.Submission) string {
	var out []string
	for _, r := range s.Recipients {
		out = append(out, string(r.State))
	}
	return strings.Join(out, " ")
}

func refusal(status int, name string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, _ *http.Request) bool {
		resendtest.Error(w, status, name)
		return true
	}
}

// ---- Taking events

// full can't store anything.
type full struct{ domain.WebhookStore }

func (full) SaveWebhook(context.Context, domain.StoredWebhook) (bool, error) {
	return false, errors.New("the disk is full")
}

func TestAccept(t *testing.T) {
	eachWired(t, func(f *wired) {
		ctx, now := f.Context(), f.now()
		body := resendtest.Event("email.received", "in-1", object{"to": []string{"team@example.com"}})
		mine := resendtest.Secret("mail-main.webhook")
		signed := resendtest.Sign(mine, "msg_1", now, body)
		f.fails(f.hooks.Accept(ctx, f.conn.ID, nil, bytes.NewReader(body)), domain.ErrUnauthenticated)
		f.fails(f.hooks.Accept(ctx, f.conn.ID, resendtest.Sign(resendtest.Secret("other"), "msg_1", now, body), bytes.NewReader(body)), domain.ErrUnauthenticated)
		f.fails(f.hooks.Accept(ctx, f.conn.ID, resendtest.Sign(mine, "msg_1", now.Add(-time.Hour), body), bytes.NewReader(body)), domain.ErrUnauthenticated)
		f.fails(f.hooks.Accept(ctx, "con_none", signed, bytes.NewReader(body)), domain.ErrUnauthenticated)
		f.fails(f.hooks.Accept(ctx, f.connection("mail-spare").ID, signed, bytes.NewReader(body)), domain.ErrUnauthenticated)

		failing := f.wire(f.resend, adapterFor(f.resend), full{f.Store})
		f.fails(failing.hooks.Accept(ctx, f.conn.ID, signed, bytes.NewReader(body)), domain.ErrUnavailable)
		f.ok(f.hooks.Once(ctx))
		if calls := f.resend.Calls(); len(calls) != 0 {
			f.Errorf("something was done before the event was safe: %v", calls)
		}
		f.ok(f.hooks.Accept(ctx, f.conn.ID, signed, bytes.NewReader(body))) // the provider's next try

		off := func(on bool) {
			_, err := f.UpdateConnection(ctx, f.conn.ID, func(c domain.ProviderConnection) (domain.ProviderConnection, error) {
				return c.Patched(domain.ConnectionPatch{ExpectedRevision: c.Revision, Enabled: &on})
			})
			f.ok(err)
		}
		off(false)
		f.fails(f.hooks.Accept(ctx, f.conn.ID, signed, bytes.NewReader(body)), domain.ErrUnavailable)
		off(true)
	})
}

// ---- Arriving mail

func raw(to string) []byte {
	return []byte("From: kim@example.org\r\nTo: " + to + "\r\nSubject: Secret subject\r\n\r\nHello")
}

// Nothing that Resend shows is the envelope, so nobody gets any of it.
func TestResendMailStaysInQuarantine(t *testing.T) {
	eachWired(t, func(f *wired) {
		ctx, books := f.Context(), f.mailbox("Books", "books@example.com")
		f.access.allow(ann, "", domain.PermQuarantineManage)
		f.access.allow(ann, books.ID, domain.PermMailboxRead)
		type mail struct {
			id, header string
			shown      object
			want       domain.QuarantineReason
		}
		cases := []mail{
			{"plain", "team@example.com", object{"to": []string{"team@example.com"}}, domain.QuarantineEnvelopeUnproven},
			{"bcc", "outsider@example.net", object{"to": []string{"outsider@example.net"}, "bcc": []string{"team@example.com"}}, domain.QuarantineEnvelopeUnproven},
			{"forward", "outsider@example.net", object{"to": []string{"outsider@example.net"}, "received_for": []string{"team@example.com"}}, domain.QuarantineEnvelopeUnproven},
			{"forged-to", "books@example.com", object{"to": []string{"team@example.com"}}, domain.QuarantineAmbiguous},
			{"several", "team@example.com, books@example.com", object{"to": []string{"team@example.com", "books@example.com"}}, domain.QuarantineAmbiguous},
			// Another Fort's, or a hidden recipient that nothing names: nobody here learns of it.
			{"cross-fort", "team@other-fort.example", object{"to": []string{"team@other-fort.example"}}, ""},
			{"hidden", "outsider@example.net", object{"to": []string{"outsider@example.net"}}, ""},
		}
		var want []domain.QuarantineReason
		for _, c := range cases {
			f.resend.Receive(c.id, raw(c.header), c.shown)
			f.event("email.received", c.id, c.shown)
			f.event("email.received", c.id, c.shown) // another event about the same message
			if c.want != "" {
				want = append(want, c.want)
			}
		}
		f.resend.Receive("large", make([]byte, 41<<20), nil)
		f.event("email.received", "large", object{"to": []string{"team@example.com"}})
		want = append(want, domain.QuarantineLimit)

		items, _, err := f.in.Quarantined(ctx, ann, app.PageRequest{})
		f.ok(err)
		var got []domain.QuarantineReason
		for _, i := range items {
			got = append(got, i.Reason)
			outcome, err := f.in.Reprocess(ctx, ann, i.ID, 1, "key")
			if f.ok(err); outcome == app.Reprocessed {
				f.Errorf("%s got out", i.Reason)
			}
		}
		if !slices.Equal(got, want) {
			f.Errorf("%v, want %v", got, want)
		}
		for _, box := range []string{f.box.ID, books.ID} {
			if found, _, err := f.mail.Deliveries(ctx, ann, domain.DeliveryFilter{MailboxID: box}, "", app.PageRequest{}); err != nil || len(found) != 0 {
				f.Errorf("a mailbox has %d, %v", len(found), err)
			}
		}
		if d, err := f.Domain(ctx, f.domain.ID); err != nil || d.Inbound.Revision != 1 {
			f.Errorf("%+v, %v", d, err)
		}
	})
}

func TestFetchIsTriedAgain(t *testing.T) {
	eachWired(t, func(f *wired) {
		ctx := f.Context()
		f.access.allow(ann, "", domain.PermQuarantineManage)
		reasons := func() (out []domain.QuarantineReason) {
			items, _, err := f.in.Quarantined(ctx, ann, app.PageRequest{})
			f.ok(err)
			for _, i := range items {
				out = append(out, i.Reason)
			}
			return out
		}
		shown := object{"to": []string{"team@example.com"}}
		f.resend.Receive("in-1", raw("team@example.com"), shown)
		f.resend.Refuse(refusal(429, "rate_limit_exceeded"))
		f.event("email.received", "in-1", shown)
		f.resend.Refuse(refusal(500, "application_error"))
		f.later(5 * time.Second)
		if err := f.hooks.Once(ctx); err == nil || strings.Contains(err.Error(), "resend") {
			f.Errorf("%v", err)
		}
		if got := reasons(); got != nil {
			f.Errorf("%v", got)
		}
		f.resend.Refuse(nil)
		f.later(time.Hour)
		f.ok(f.hooks.Once(ctx))
		if got := reasons(); !slices.Equal(got, []domain.QuarantineReason{domain.QuarantineEnvelopeUnproven}) {
			f.Errorf("%v", got)
		}
		// What never comes leaves a trace.
		f.resend.Refuse(refusal(500, "application_error"))
		f.ok(f.call("msg_late", "email.received", "in-2", shown))
		f.later(80 * time.Hour)
		f.ok(f.hooks.Once(ctx))
		if got := reasons(); len(got) != 2 || got[1] != domain.QuarantineLimit {
			f.Errorf("%v", got)
		}
	})
}

// real is embedded under another name than its method Adapter.
type real = resend.Adapter

// proven stands for an adapter that knows the envelope.
type proven struct {
	*real
	envelope map[string][]string
}

func (p proven) FetchInbound(ctx context.Context, a domain.Account, payload []byte) (domain.InboundMessage, error) {
	m, err := p.real.FetchInbound(ctx, a, payload)
	m.Provenance, m.EnvelopeRecipients = domain.EnvelopeVerified, p.envelope[m.ProviderMessageID]
	return m, err
}

// With an envelope each mailbox gets its own copy, once, whatever the headers say.
func TestProvenMailArrivesOnce(t *testing.T) {
	each(t, func(plain *fort) {
		s := resendtest.For(plain.T)
		f := plain.wire(s, proven{adapterFor(s), map[string][]string{
			"bcc": {"team@example.com"}, "forged": {"team@example.com"}, "both": {"team@example.com", "books@example.com"}, "cross": {"team@other-fort.example"}}}, plain.Store)
		ctx, books := f.Context(), f.mailbox("Books", "books@example.com")
		f.access.allow(ben, books.ID, domain.PermMailboxRead)
		for id, header := range map[string]string{"bcc": "outsider@example.net", "forged": "books@example.com", "both": "team@example.com", "cross": "team@example.com"} {
			f.resend.Receive(id, raw(header), nil)
			f.event("email.received", id, nil)
			f.event("email.received", id, nil)
		}
		for _, c := range []struct {
			by   domain.Caller
			box  string
			want int
		}{{ann, f.box.ID, 3}, {ben, books.ID, 1}} {
			found, _, err := f.mail.Deliveries(ctx, c.by, domain.DeliveryFilter{MailboxID: c.box}, "", app.PageRequest{})
			f.ok(err)
			if len(found) != c.want {
				f.Errorf("%s has %d, want %d", c.by.ID, len(found), c.want)
			}
		}
		_, c, err := f.mail.Delivery(ctx, ben, books.ID, func() string {
			found, _, err := f.mail.Deliveries(ctx, ben, domain.DeliveryFilter{MailboxID: books.ID}, "", app.PageRequest{})
			f.ok(err)
			return found[0].ID
		}())
		f.ok(err)
		if shown := fmt.Sprintf("%+v", c); strings.Contains(shown, "books@") {
			f.Errorf("the envelope is shown: %s", shown)
		}
	})
}

// ---- Sending

// forgetful loses the first answers after the provider took the message.
type forgetful struct {
	*real
	lose *atomic.Int32
}

func (p forgetful) Submit(ctx context.Context, a domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error) {
	r, err := p.real.Submit(ctx, a, m)
	if p.lose.Add(-1) >= 0 {
		return domain.SubmitResult{}, context.DeadlineExceeded
	}
	return r, err
}

func TestLostAnswers(t *testing.T) {
	each(t, func(plain *fort) {
		s := resendtest.For(plain.T)
		lose := &atomic.Int32{}
		f := plain.wire(s, forgetful{adapterFor(s), lose}, plain.Store)
		ctx := f.Context()

		// A repeat within the window finds it, and sends nothing twice.
		lose.Store(1)
		first := f.submitted("kim@example.org")
		f.ok(f.send.Once(ctx))
		f.state(first.ID, domain.SubmissionReconciling, 1)
		f.later(time.Minute)
		f.ok(f.send.Once(ctx))
		f.state(first.ID, domain.SubmissionAccepted, 1)

		// After the window it is never repeated. Resend would send it again.
		lose.Store(1)
		second := f.submitted("lee@example.org")
		f.ok(f.send.Once(ctx))
		f.later(25 * time.Hour)
		posts := func() (n int) {
			for _, c := range f.resend.Calls() {
				if c == "POST /emails" {
					n++
				}
			}
			return n
		}
		before := posts()
		f.ok(f.send.Once(ctx))
		f.later(time.Hour)
		f.ok(f.send.Once(ctx))
		if got := f.state(second.ID, domain.SubmissionReconciling, 2); got.FailureReason != domain.FailureTimedOut || posts() != before {
			f.Errorf("%s after %d more tries", got.FailureReason, posts()-before)
		}

		// An event that names it isn't enough: the message at Resend counts.
		claim := object{"to": []string{"lee@example.org"}, "tags": object{"uplink_submission": second.ID}}
		f.event("email.delivered", s.Sent()[0].ID, object{"to": []string{"lee@example.org"}, "tags": object{"uplink_submission": second.ID}})
		f.event("email.delivered", "re-msg-none", claim)
		f.state(second.ID, domain.SubmissionReconciling, 2)
		f.event("email.delivered", s.Sent()[1].ID, claim)
		if got := f.state(second.ID, domain.SubmissionPartiallyDelivered, 2); recipients(got) != "DELIVERED ACCEPTED" || len(f.sent()) != 2 {
			f.Errorf("%s with %d copies", recipients(got), len(f.sent()))
		}
	})
}

// interrupted loses every answer, and does something before it does.
type interrupted struct {
	*real
	before func()
	err    error
}

func (p *interrupted) Submit(ctx context.Context, a domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error) {
	_, err := p.real.Submit(ctx, a, m)
	if err == nil && p.before != nil {
		p.before()
	}
	return domain.SubmitResult{}, p.err
}

// An event finds the message during a repeat that then fails. It stays found.
func TestEventDuringARepeat(t *testing.T) {
	for name, failure := range map[string]error{"unknown": context.DeadlineExceeded, "refused": domain.ErrRejected} {
		t.Run(name, func(t *testing.T) {
			each(t, func(plain *fort) {
				s := resendtest.For(plain.T)
				p := &interrupted{real: adapterFor(s), err: context.DeadlineExceeded}
				f := plain.wire(s, p, plain.Store)
				sub := f.submitted("kim@example.org")
				f.ok(f.send.Once(f.Context()))
				f.state(sub.ID, domain.SubmissionReconciling, 1)
				p.err, p.before = failure, func() {
					f.event("email.delivered", s.Sent()[0].ID, object{"to": []string{"kim@example.org"}, "tags": object{"uplink_submission": sub.ID}})
				}
				f.later(time.Minute)
				f.ok(f.send.Once(f.Context()))
				if got := f.state(sub.ID, domain.SubmissionPartiallyDelivered, 1); got.FailureReason != "" || len(f.sent()) != 1 {
					f.Errorf("%+v with %d copies", got, len(f.sent()))
				}
			})
		})
	}
}

// An event can be faster than the answer to the call.
func TestEarlyEvent(t *testing.T) {
	eachWired(t, func(f *wired) {
		ctx := f.Context()
		s := f.submitted("kim@example.org")
		f.event("email.delivered", "re-msg-1", object{"to": []string{"kim@example.org"}})
		f.ok(f.send.Once(ctx))
		f.later(time.Minute)
		f.ok(f.hooks.Once(ctx))
		if got := recipients(f.submission(s.ID)); got != "DELIVERED ACCEPTED" {
			f.Error(got)
		}
	})
}

func TestResendLimits(t *testing.T) {
	for name, want := range map[string]domain.FailureReason{"rate_limit_exceeded": domain.FailureThrottled, "daily_quota_exceeded": domain.FailureQuota} {
		t.Run(name, func(t *testing.T) {
			eachWired(t, func(f *wired) {
				ctx := f.Context()
				f.resend.Refuse(refusal(429, name))
				s := f.submitted("kim@example.org")
				f.ok(f.send.Once(ctx))
				if got := f.state(s.ID, domain.SubmissionQueued, 0); got.FailureReason != want || !got.RetryAfter.After(f.now()) {
					f.Errorf("%+v", got)
				}
				calls := len(f.resend.Calls())
				if f.ok(f.send.Once(ctx)); len(f.resend.Calls()) != calls {
					f.Error("it didn't wait")
				}
				f.resend.Refuse(nil)
				f.later(2 * time.Hour)
				f.ok(f.send.Once(ctx))
				f.state(s.ID, domain.SubmissionAccepted, 1)
			})
		})
	}
}

// Two Forts send at once. One is out of quota, and nobody sends for it.
func TestTwoFortsAtResend(t *testing.T) {
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		s := resendtest.For(t)
		a, b := newFort(t, db), newFort(t, t.TempDir()+"/second.db")
		a.connection("mail-spare")
		// The Forts have different accounts at the same provider.
		_, err := b.UpdateConnection(t.Context(), b.conn.ID, func(c domain.ProviderConnection) (domain.ProviderConnection, error) {
			return c.Patched(domain.ConnectionPatch{ExpectedRevision: c.Revision, CredentialRef: ptr("mail-second")})
		})
		b.ok(err)
		b.verify()
		s.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Header.Get("Authorization") != "Bearer synthetic mail-main" {
				return false
			}
			resendtest.Error(w, 429, "monthly_quota_exceeded")
			return true
		})
		one, two := a.wire(s, adapterFor(s), a.Store), b.wire(s, adapterFor(s), b.Store)
		stuck := one.submitted("kim@example.org")
		var ids []string
		for i := range 5 {
			sub, err := two.submit(two.draft(ann, fmt.Sprintf("kim%d@example.org", i)), "key")
			two.ok(err)
			ids = append(ids, sub.ID)
		}
		done := make(chan error)
		for _, f := range []*wired{one, two, two, two} {
			go func() { done <- f.send.Once(t.Context()) }()
		}
		for range 4 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
		if got := one.state(stuck.ID, domain.SubmissionQueued, 5); got.FailureReason != domain.FailureQuota {
			t.Errorf("%+v", got)
		}
		for _, id := range ids {
			two.state(id, domain.SubmissionAccepted, 5)
		}
		for _, m := range s.Sent() {
			if m.Account != "synthetic mail-second" {
				t.Errorf("sent by %q", m.Account)
			}
		}
	})
}

func TestBouncesAndComplaints(t *testing.T) {
	eachWired(t, func(f *wired) {
		ctx := f.Context()
		s := f.submitted("one@example.org", "two@example.org", "three@example.org")
		f.ok(f.send.Once(ctx))
		id := f.resend.Sent()[0].ID
		to := func(a ...string) object {
			return object{"to": a, "bounce": object{"type": "Permanent"}}
		}
		for _, step := range []struct {
			kind string
			data object
			want string
		}{
			{"email.delivery_delayed", to("one@example.org"), "DEFERRED ACCEPTED ACCEPTED ACCEPTED"},
			{"email.delivered", to("one@example.org"), "DELIVERED ACCEPTED ACCEPTED ACCEPTED"},
			{"email.delivery_delayed", to("one@example.org"), "DELIVERED ACCEPTED ACCEPTED ACCEPTED"},
			{"email.delivered", to("one@example.org", "two@example.org", "three@example.org"), "DELIVERED ACCEPTED ACCEPTED ACCEPTED"},
			{"email.bounced", to("Two@example.org"), "DELIVERED BOUNCED ACCEPTED ACCEPTED"},
			{"email.delivered", to("two@example.org"), "DELIVERED BOUNCED ACCEPTED ACCEPTED"},
			{"email.complained", to("one@example.org"), "COMPLAINED BOUNCED ACCEPTED ACCEPTED"},
			{"email.bounced", object{"to": []string{"three@example.org"}, "bounce": object{"type": "Temporary"}}, "COMPLAINED BOUNCED BOUNCED ACCEPTED"},
			{"email.bounced", to("stranger@example.org"), "COMPLAINED BOUNCED BOUNCED ACCEPTED"},
		} {
			f.event(step.kind, id, step.data)
			if got := recipients(f.submission(s.ID)); got != step.want {
				f.Errorf("after %s: %s, want %s", step.kind, got, step.want)
			}
		}
		f.event("email.bounced", "re-msg-other", to("four@example.org")) // of somebody else's message
		got := map[string]domain.SuppressionReason{}
		found, err := f.Suppressions(ctx, "", domain.Page{Limit: 9})
		f.ok(err)
		for _, one := range found {
			got[one.Address] = one.Reason
		}
		if len(got) != 2 || got["one@example.org"] != domain.SuppressedComplaint || got["two@example.org"] != domain.SuppressedHardBounce {
			f.Errorf("%v", got)
		}
		next, err := f.submit(f.draft(ann, "two@example.org", "five@example.org"), "key")
		f.ok(err)
		f.ok(f.send.Once(ctx))
		if got := recipients(f.submission(next.ID)); got != "SUPPRESSED ACCEPTED ACCEPTED" {
			f.Error(got)
		}
		if raw := fmt.Sprint(f.resend.Sent()[1].Body); strings.Contains(raw, "two@") {
			f.Errorf("%s", raw)
		}
	})
}
