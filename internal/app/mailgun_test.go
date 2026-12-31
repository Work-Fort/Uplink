// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailgun"
	"github.com/Work-Fort/Uplink/internal/infra/mailguntest"
	"github.com/Work-Fort/Uplink/internal/infra/mailhtml"
)

// mgKey signs the webhooks of the whole account, whatever the connection.
const mgKey = "synthetic-signing"

type mgSecrets struct{}

func (mgSecrets) Resolve(_ context.Context, ref string) (domain.Secret, error) {
	return domain.NewSecret(mailguntest.Credential("api-of-"+ref, mgKey, "us")), nil
}

// gunned is a Fort with two connections to one Mailgun account. The first has the
// domain, both ways.
type gunned struct {
	*fort
	api   *mailguntest.Server
	hooks *app.Webhooks
	a, b  domain.ProviderConnection
}

func eachGunned(t *testing.T, test func(f *gunned)) {
	t.Helper()
	each(t, func(plain *fort) {
		f := &gunned{fort: plain, api: mailguntest.New()}
		adapters := domain.ProviderRegistry{domain.AdapterMailgun: mailgun.New(mailgun.Config{Transport: f.api, Now: f.now})}
		f.mail = app.NewMail(app.MailStores{Mailboxes: f.Store, Deliveries: f.Store, Drafts: f.Store, Submissions: f.Store, Garbage: f.Store}, f.auth, f.objects, mailhtml.Reader{}, adapters,
			app.NewPager([]byte("synthetic"), f.now), f.now, func() {})
		f.send = app.NewDispatcher(f.Store, f.auth, adapters, mgSecrets{}, f.objects, mailhtml.Reader{}, f.now)
		f.hooks = app.NewWebhooks(f.Store, f.Store, f.Store, adapters, mgSecrets{}, f.in, f.send, f.now)
		connect := func(ref string) domain.ProviderConnection {
			c, err := f.CreateConnection(f.Context(), domain.ProviderConnection{Name: ref, Adapter: domain.AdapterMailgun, CredentialRef: ref, Enabled: true})
			f.ok(err)
			return c
		}
		f.a, f.b = connect("mg-a"), connect("mg-b")
		f.bind(f.a.ID)
		f.verify()
		f.access.allow(ann, "", domain.PermQuarantineManage)
		test(f)
	})
}

func (f *gunned) bind(id string) {
	f.Helper()
	_, err := f.UpdateDomain(f.Context(), f.domain.ID, func(d domain.MailDomain) (domain.MailDomain, error) {
		return d.Patched(domain.DomainPatch{ExpectedRevision: d.Revision, OutboundID: &id, InboundID: &id})
	})
	f.ok(err)
}

func (f *gunned) take(c domain.ProviderConnection, header http.Header, body []byte) error {
	return f.hooks.Accept(f.Context(), c.ID, header, bytes.NewReader(body))
}

// hint is a new webhook that is processed once.
func (f *gunned) hint(id, event, messageID, recipient string) {
	f.Helper()
	header, body := mailguntest.Webhook(mailguntest.Sign(mgKey, f.now()), mailguntest.Event(id, event, messageID, recipient))
	f.ok(f.take(f.a, header, body))
	f.ok(f.hooks.Once(f.Context()))
}

func (f *gunned) has(id string, state domain.SubmissionState, want string) {
	f.Helper()
	if s := f.submission(id); s.State != state || recipients(s) != want {
		f.Errorf("%s with %s, want %s with %s", s.State, recipients(s), state, want)
	}
}

func (f *gunned) suppressed(want ...string) {
	f.Helper()
	found, err := f.Suppressions(f.Context(), "", domain.Page{Limit: 9})
	f.ok(err)
	var got []string
	for _, s := range found {
		got = append(got, s.Address+" "+string(s.Reason))
	}
	if slices.Sort(got); !slices.Equal(got, want) {
		f.Errorf("suppressed: %v, want %v", got, want)
	}
}

func (f *gunned) asked() int { return len(f.api.Queries()) }

func permanent(reason string) mailguntest.Object {
	return mailguntest.Object{"severity": "permanent", "reason": reason}
}

// A token counts once, by whatever route and connection it comes.
func TestMailgunReplay(t *testing.T) {
	eachGunned(t, func(f *gunned) {
		s := f.submitted("kim@example.org")
		f.ok(f.send.Once(f.Context()))
		id := f.api.Sent()[0].ID
		sign := mailguntest.Sign(mgKey, f.now())
		header, body := mailguntest.Webhook(sign, mailguntest.Event("ev-1", "delivered", id, "kim@example.org"))
		f.ok(f.take(f.a, header, body))
		f.ok(f.hooks.Once(f.Context()))
		before := f.asked()
		if before != 1 {
			f.Fatalf("asked %d times", before)
		}
		f.api.Store("example.com", "synthetic-storage-key", raw("team@example.com"))
		notice, form := mailguntest.Notice(sign, map[string]string{"storage-key": "synthetic-storage-key", "domain": "example.com"})
		other, changed := mailguntest.Webhook(sign, mailguntest.Event("ev-2", "failed", id, "kim@example.org"))
		// The provider gets a 200, so that it doesn't come again.
		f.ok(f.take(f.a, notice, form))
		f.ok(f.take(f.b, notice, form))
		f.ok(f.take(f.b, header, body))
		f.ok(f.take(f.b, other, changed))
		f.ok(f.take(f.a, other, changed))
		f.ok(f.hooks.Once(f.Context()))
		if f.asked() != before || len(f.quarantined()) != 0 {
			f.Errorf("a replay did something: %v", f.api.Calls())
		}
		// The first one still waits for its evidence.
		f.api.Log(mailguntest.Item("ev-1", "delivered", id, "kim@example.org", f.now(), nil))
		f.later(time.Minute)
		f.ok(f.hooks.Once(f.Context()))
		f.has(s.ID, domain.SubmissionPartiallyDelivered, "DELIVERED ACCEPTED")
	})
}

func (f *gunned) quarantined() []domain.QuarantinedItem {
	f.Helper()
	out, _, err := f.in.Quarantined(f.Context(), ann, app.PageRequest{})
	f.ok(err)
	return out
}

// Nothing of the body counts, as nobody signed it.
func TestMailgunChangedBody(t *testing.T) {
	eachGunned(t, func(f *gunned) {
		s := f.submitted("kim@example.org")
		f.ok(f.send.Once(f.Context()))
		id := f.api.Sent()[0].ID
		// The real event is a delivery. Forged ones have its ID.
		f.hint("ev-real", "failed", id, "kim@example.org")
		f.hint("ev-real", "complained", id, "hidden@example.org")
		f.hint("ev-real", "delivered", "somebody-elses@example.com", "kim@example.org")
		f.has(s.ID, domain.SubmissionAccepted, "ACCEPTED ACCEPTED")
		f.suppressed()
		if seen, err := f.EventConfirmed(f.Context(), f.a.ID, "ev-real"); err != nil || seen {
			f.Errorf("a forged event took the ID: %t, %v", seen, err)
		}
		f.api.Log(mailguntest.Item("ev-real", "delivered", id, "kim@example.org", f.now(), nil))
		f.hint("ev-real", "failed", id, "hidden@example.org")
		f.has(s.ID, domain.SubmissionPartiallyDelivered, "DELIVERED ACCEPTED")
		f.suppressed()
		if seen, err := f.EventConfirmed(f.Context(), f.a.ID, "ev-real"); err != nil || !seen {
			f.Errorf("%t, %v", seen, err)
		}
		// Those that wait find it too, and change nothing.
		f.later(time.Hour)
		f.ok(f.hooks.Once(f.Context()))
		f.has(s.ID, domain.SubmissionPartiallyDelivered, "DELIVERED ACCEPTED")
	})
}

func TestMailgunLateLogs(t *testing.T) {
	eachGunned(t, func(f *gunned) {
		ctx := f.Context()
		s := f.submitted("kim@example.org", "lee@example.org")
		f.ok(f.send.Once(ctx))
		id := f.api.Sent()[0].ID
		f.hint("ev-1", "failed", id, "kim@example.org")
		f.hint("ev-2", "complained", id, "lee@example.org")
		f.has(s.ID, domain.SubmissionAccepted, "ACCEPTED ACCEPTED ACCEPTED")
		f.suppressed()

		// An answer about others, or none at all, isn't evidence either.
		f.api.Log(mailguntest.Item("ev-1", "failed", id, "stranger@example.org", f.now(), permanent("bounce")))
		f.api.Refuse(func(*http.Request) (*http.Response, error) { return mailguntest.Answer(500, nil, nil), nil })
		f.later(time.Minute)
		if err := f.hooks.Once(ctx); err == nil || strings.Contains(err.Error(), "mailgun") {
			f.Errorf("%v", err)
		}
		f.api.Refuse(nil)
		f.later(time.Hour)
		f.ok(f.hooks.Once(ctx))
		f.has(s.ID, domain.SubmissionAccepted, "ACCEPTED ACCEPTED ACCEPTED")
		f.suppressed()

		f.api.Log(mailguntest.Item("ev-3", "failed", id, "kim@example.org", f.now(), permanent("bounce")),
			mailguntest.Item("ev-2", "complained", id, "lee@example.org", f.now(), nil))
		f.later(2 * time.Hour)
		f.ok(f.hooks.Once(ctx))
		f.has(s.ID, domain.SubmissionPartiallyFailed, "BOUNCED COMPLAINED ACCEPTED")
		f.suppressed("kim@example.org "+string(domain.SuppressedHardBounce), "lee@example.org "+string(domain.SuppressedComplaint))

		// An event counts once: what an administrator undid stays so.
		found, err := f.Suppressions(ctx, "kim@example.org", domain.Page{Limit: 1})
		f.ok(err)
		f.ok(f.DeleteSuppression(ctx, found[0].ID))
		f.hint("ev-3", "failed", id, "kim@example.org")
		f.suppressed("lee@example.org " + string(domain.SuppressedComplaint))
	})
}

// Without evidence it ends, and has changed nothing.
func TestMailgunNoEvidence(t *testing.T) {
	eachGunned(t, func(f *gunned) {
		s := f.submitted("kim@example.org")
		f.ok(f.send.Once(f.Context()))
		f.hint("ev-1", "failed", f.api.Sent()[0].ID, "kim@example.org")
		for range 40 {
			f.later(time.Hour)
			f.ok(f.hooks.Once(f.Context()))
		}
		if n := f.asked(); n < 10 || n > 40 {
			f.Errorf("asked %d times", n)
		}
		before := f.asked()
		f.later(100 * time.Hour)
		f.ok(f.hooks.Once(f.Context()))
		if f.asked() != before {
			f.Error("it goes on for ever")
		}
		f.has(s.ID, domain.SubmissionAccepted, "ACCEPTED ACCEPTED")
		f.suppressed()
	})
}

// The evidence has to be of the connection that the domain sends through.
func TestMailgunOtherConnection(t *testing.T) {
	eachGunned(t, func(f *gunned) {
		s := f.submitted("kim@example.org")
		f.ok(f.send.Once(f.Context()))
		id := f.api.Sent()[0].ID
		f.api.Log(mailguntest.Item("ev-1", "delivered", id, "kim@example.org", f.now(), nil))
		header, body := mailguntest.Webhook(mailguntest.Sign(mgKey, f.now()), mailguntest.Event("ev-1", "delivered", id, "kim@example.org"))
		f.ok(f.take(f.b, header, body))
		f.ok(f.hooks.Once(f.Context()))
		f.bind(f.b.ID)
		f.hint("ev-1", "delivered", id, "kim@example.org")
		if f.asked() != 0 {
			f.Error("asked for a domain of another connection")
		}
		f.has(s.ID, domain.SubmissionAccepted, "ACCEPTED ACCEPTED")
	})
}

func TestMailgunLostAnswer(t *testing.T) {
	eachGunned(t, func(f *gunned) {
		ctx := f.Context()
		// Mailgun takes it, and the answer gets lost.
		f.api.Refuse(func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF })
		s := f.submitted("kim@example.org")
		id := s.ID + "@example.com"
		f.ok(f.send.Once(ctx))
		f.api.Refuse(nil)
		waiting := func() {
			f.Helper()
			f.has(s.ID, domain.SubmissionReconciling, "QUEUED QUEUED")
		}
		waiting()
		f.hint("ev-1", "delivered", id, "kim@example.org")
		waiting()
		for range 3 {
			f.later(time.Hour)
			f.ok(f.send.Once(ctx))
			f.ok(f.hooks.Once(ctx))
		}
		waiting()
		// Somebody it wasn't sent to, and one that a route passed on, prove nothing.
		f.api.Log(mailguntest.Item("ev-0", "delivered", id, "stranger@example.org", f.now(), nil),
			mailguntest.Item("ev-9", "delivered", id, "kim@example.org", f.now(), mailguntest.Object{"flags": mailguntest.Object{"is-authenticated": true, "is-routed": true}}))
		f.hint("ev-0", "delivered", id, "stranger@example.org")
		waiting()
		f.api.Log(mailguntest.Item("ev-1", "delivered", id, "kim@example.org", f.now(), nil))
		f.later(2 * time.Hour)
		f.ok(f.hooks.Once(ctx))
		f.has(s.ID, domain.SubmissionPartiallyDelivered, "DELIVERED ACCEPTED")
		posts := 0
		for _, c := range f.api.Calls() {
			if strings.HasSuffix(c, "/messages.mime") {
				posts++
			}
		}
		if posts != 1 || len(f.sent()) != 1 {
			f.Errorf("%d calls and %d copies", posts, len(f.sent()))
		}
	})
}

func TestMailgunInbound(t *testing.T) {
	eachGunned(t, func(f *gunned) {
		ctx := f.Context()
		notice := func(c domain.ProviderConnection, fields map[string]string) error {
			header, body := mailguntest.Notice(mailguntest.Sign(mgKey, f.now()), fields)
			err := f.take(c, header, body)
			f.ok(f.hooks.Once(ctx))
			return err
		}
		key := func(n int) string { return fmt.Sprintf("synthetic-storage-%02d", n) }
		link := func(host, name string, n int) string {
			return "https://" + host + "/v3/domains/" + name + "/messages/" + key(n)
		}

		f.fails(notice(f.a, map[string]string{"body-mime": string(raw("team@example.com")), "recipient": "team@example.com"}), domain.ErrInvalid)
		f.fails(notice(f.a, map[string]string{"message-url": link("attacker.example", "example.com", 1)}), domain.ErrInvalid)
		// A domain that isn't of the connection isn't even asked for.
		f.api.Store("example.net", key(1), raw("team@example.com"))
		f.ok(notice(f.a, map[string]string{"message-url": link("api.mailgun.net", "example.net", 1)}))
		f.api.Store("example.com", key(1), raw("team@example.com"))
		f.ok(notice(f.b, map[string]string{"message-url": link("api.mailgun.net", "example.com", 1)}))
		if calls := f.api.Calls(); len(calls) != 0 || len(f.quarantined()) != 0 {
			f.Fatalf("%v", calls)
		}

		// The To header is right, forged, or hides a Bcc: nobody gets it.
		f.ok(notice(f.a, map[string]string{"message-url": link("storage-us-east4.api.mailgun.net", "example.com", 1), "recipient": "team@example.com"}))
		f.api.Store("example.com", key(2), raw("outsider@example.net"))
		f.ok(notice(f.a, map[string]string{"message-url": link("api.mailgun.net", "example.com", 2), "recipient": "team@example.com"}))
		f.ok(notice(f.a, map[string]string{"message-url": link("api.mailgun.net", "example.com", 2), "recipient": "team@example.com"})) // once more
		f.api.Store("example.com", key(3), raw("team@other-fort.example"))
		f.ok(notice(f.a, map[string]string{"message-url": link("api.mailgun.net", "example.com", 3)}))
		items := f.quarantined()
		if len(items) != 2 {
			f.Fatalf("%+v", items)
		}
		for _, q := range items {
			if q.Reason != domain.QuarantineEnvelopeUnproven {
				f.Errorf("%+v", q)
			}
			if o, err := f.in.Reprocess(ctx, ann, q.ID, 1, "key"); err != nil || o != app.StillUnroutable {
				f.Errorf("%s, %v", o, err)
			}
		}
		if found, _, err := f.mail.Deliveries(ctx, ann, domain.DeliveryFilter{MailboxID: f.box.ID}, "", app.PageRequest{}); err != nil || len(found) != 0 {
			f.Errorf("%d arrived, %v", len(found), err)
		}
		for i, c := range f.api.Calls() {
			if !strings.HasPrefix(c, "GET api.mailgun.net/v3/domains/example.com/messages/") || f.api.Keys()[i] != "api-of-mg-a" {
				f.Errorf("%s with %s", c, f.api.Keys()[i])
			}
		}
		if d, err := f.Domain(ctx, f.domain.ID); err != nil || d.Inbound.Revision != 2 {
			f.Errorf("%+v, %v", d.Inbound, err)
		}
	})
}
