// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/cfworker"
	"github.com/Work-Fort/Uplink/internal/infra/cfworkertest"
	"github.com/Work-Fort/Uplink/internal/infra/mailhtml"
	"github.com/Work-Fort/Uplink/internal/infra/ses"
	"github.com/Work-Fort/Uplink/internal/infra/sestest"
)

// named are the secrets of the connections here.
type named struct{}

func (named) Resolve(_ context.Context, ref string) (domain.Secret, error) {
	switch {
	case strings.HasSuffix(ref, ".webhook"):
		return domain.Secret{}, domain.ErrNotFound // these adapters need none
	case strings.HasPrefix(ref, "ses-"):
		return domain.NewSecret(sestest.Credential(map[string]string{"access_key_id": ref})), nil
	}
	return domain.NewSecret(cfworkertest.Secret(ref)), nil
}

// split is a Fort that sends through SES and receives through a Worker.
type split struct {
	*fort
	aws     *sestest.AWS
	hooks   *app.Webhooks
	admin   *app.Admin
	ses, cf domain.ProviderConnection
	events  int
}

func eachSplit(t *testing.T, test func(f *split)) {
	t.Helper()
	each(t, func(plain *fort) {
		f := &split{fort: plain, aws: sestest.New()}
		adapters := domain.ProviderRegistry{
			domain.AdapterSES: ses.New(ses.Config{Transport: f.aws, Now: f.now, LookupTXT: func(context.Context, string) ([]string, error) { return nil, nil }}),
			domain.AdapterCloudflare: cfworker.New(cfworker.Config{LookupMX: func(context.Context, string) ([]*net.MX, error) {
				return []*net.MX{{Host: "route1.mx.cloudflare.net.", Pref: 1}}, nil
			}})}
		f.mail = app.NewMail(app.MailStores{Mailboxes: f.Store, Deliveries: f.Store, Drafts: f.Store, Submissions: f.Store, Garbage: f.Store}, f.auth, f.objects, mailhtml.Reader{}, adapters,
			app.NewPager([]byte("synthetic"), f.now), f.now, func() {})
		f.send = app.NewDispatcher(f.Store, f.auth, adapters, named{}, f.objects, mailhtml.Reader{}, f.now)
		f.hooks = app.NewWebhooks(f.Store, f.Store, f.Store, adapters, named{}, f.in, f.send, f.now)
		f.admin = app.NewAdmin(app.AdminStores{Providers: f.Store, Domains: f.Store, Senders: f.Store, Suppressions: f.Store, Mailboxes: f.Store, Quotas: f.Store},
			f.auth, adapters, named{}, app.NewPager([]byte("synthetic"), f.now), f.now)
		f.access.allow(ann, "", domain.PermProviderManage, domain.PermQuarantineManage)
		f.ses, f.cf = f.connect(domain.AdapterSES, "ses-main"), f.connect(domain.AdapterCloudflare, "cf-main")
		f.domain = f.bind(f.domain.ID, f.ses.ID, f.cf.ID)
		f.aws.SetIdentity("example.com", object{"IdentityType": "DOMAIN", "VerifiedForSendingStatus": true})
		f.check(f.domain.ID, domain.Outbound, domain.StatusVerified)
		test(f)
	})
}

func (f *split) connect(kind domain.AdapterKind, ref string) domain.ProviderConnection {
	f.Helper()
	c, err := f.CreateConnection(f.Context(), domain.ProviderConnection{Name: ref, Adapter: kind, CredentialRef: ref, Enabled: true})
	f.ok(err)
	return c
}

func (f *split) bind(id, out, in string) domain.MailDomain {
	f.Helper()
	d, err := f.UpdateDomain(f.Context(), id, func(d domain.MailDomain) (domain.MailDomain, error) {
		return d.Patched(domain.DomainPatch{ExpectedRevision: d.Revision, OutboundID: &out, InboundID: &in})
	})
	f.ok(err)
	return d
}

// check verifies a direction as an administrator does.
func (f *split) check(id string, dir domain.Direction, want domain.VerificationStatus) {
	f.Helper()
	d, err := f.Domain(f.Context(), id)
	f.ok(err)
	d, err = f.admin.VerifyDomain(f.Context(), ann, id, dir, d.Revision)
	f.ok(err)
	if got := d.Binding(dir); got.Status != want || (got.Proof != nil) != (want == domain.StatusVerified) {
		f.Fatalf("%s is %s, want %s", dir, got.Status, want)
	}
}

func eventName(n int) string { return fmt.Sprintf("event-%016d", n) }

// post is a call of the Worker for one recipient.
func (f *split) post(id string, c domain.ProviderConnection, to string, body []byte) error {
	header := cfworkertest.Sign(cfworkertest.Secret(c.CredentialRef), id, f.now(), "kim@example.org", to, body)
	return f.hooks.Accept(f.Context(), c.ID, header, bytes.NewReader(body))
}

func (f *split) receive(to string, body []byte) {
	f.Helper()
	f.events++
	for range 2 { // the Worker tries again when it gets no answer
		f.ok(f.post(eventName(f.events), f.cf, to, body))
		f.ok(f.hooks.Once(f.Context()))
	}
}

func (f *split) quarantined() (out []domain.QuarantinedItem) {
	f.Helper()
	out, _, err := f.in.Quarantined(f.Context(), ann, app.PageRequest{})
	f.ok(err)
	return out
}

func (f *split) inbox(by domain.Caller, box string) (subjects []string) {
	f.Helper()
	found, _, err := f.mail.Deliveries(f.Context(), by, domain.DeliveryFilter{MailboxID: box}, "", app.PageRequest{})
	f.ok(err)
	for _, d := range found {
		_, c, err := f.mail.Delivery(f.Context(), by, box, d.ID)
		f.ok(err)
		if shown := fmt.Sprintf("%+v", c); strings.Contains(shown, "envelope-only") {
			f.Errorf("the envelope is shown: %s", shown)
		}
		subjects = append(subjects, c.Subject)
	}
	slices.Sort(subjects)
	return subjects
}

func letter(to, subject string) []byte {
	return []byte("From: kim@example.org\r\nTo: " + to + "\r\nSubject: " + subject + "\r\n\r\nHello")
}

// ---- Receiving through a Worker

func TestWorkerMailGoesByItsEnvelope(t *testing.T) {
	eachSplit(t, func(f *split) {
		books := f.mailbox("Books", "books@example.com", "envelope-only@example.com")
		f.access.allow(ben, books.ID, domain.PermMailboxRead)

		// DNS records alone prove nothing. The first signed envelope does, and until
		// the next check mail waits.
		f.check(f.domain.ID, domain.Inbound, domain.StatusPending)
		f.receive("books@example.com", letter("books@example.com", "first"))
		if q := f.quarantined(); len(q) != 1 || q[0].Reason != domain.QuarantineEnvelopeUnproven {
			f.Fatalf("%+v", q)
		}
		f.check(f.domain.ID, domain.Inbound, domain.StatusVerified)
		f.access.allow(ann, books.ID, domain.PermMailboxRead)
		if o, err := f.in.Reprocess(f.Context(), ann, f.quarantined()[0].ID, 1, "key"); err != nil || o != app.Reprocessed {
			f.Fatalf("%s, %v", o, err)
		}

		f.receive("team@example.com", letter("outsider@example.net", "bcc"))
		f.receive("envelope-only@example.com", letter("kim@old-address.example", "forwarded"))
		f.receive("team@example.com", letter("books@example.com", "forged"))
		// One message for two of the domain is two calls, and neither tells of the other.
		both := letter("undisclosed-recipients:;", "both")
		f.receive("team@example.com", both)
		f.receive("Books@Example.com", both)
		// Another Fort's, whatever the header says.
		f.receive("team@other-fort.example", letter("team@example.com", "cross"))
		f.receive("nobody@example.com", letter("team@example.com", "unknown"))

		if got := f.inbox(ann, f.box.ID); !slices.Equal(got, []string{"bcc", "both", "forged"}) {
			f.Errorf("Team has %v", got)
		}
		if got := f.inbox(ben, books.ID); !slices.Equal(got, []string{"both", "first", "forwarded"}) {
			f.Errorf("Books has %v", got)
		}
		if q := f.quarantined(); len(q) != 1 || q[0].Reason != domain.QuarantineUnknownRecipient {
			f.Errorf("%+v", q)
		}
	})
}

// A connection routes for its own domains only, and proves only their envelopes.
func TestWorkersAreSeparate(t *testing.T) {
	eachSplit(t, func(f *split) {
		ctx, other := f.Context(), f.connect(domain.AdapterCloudflare, "cf-other")
		body := letter("team@example.com", "Hi")
		f.ok(f.post(eventName(1), other, "team@example.com", body))
		f.ok(f.hooks.Once(ctx))
		if d, err := f.Domain(ctx, f.domain.ID); err != nil || d.Inbound.EnvelopeProven || len(f.quarantined()) != 0 {
			f.Errorf("%+v, %v", d.Inbound, err)
		}
		header := cfworkertest.Sign(cfworkertest.Secret("cf-other"), eventName(2), f.now(), "", "team@example.com", body)
		f.fails(f.hooks.Accept(ctx, f.cf.ID, header, bytes.NewReader(body)), domain.ErrUnauthenticated)

		// Another credential can be another account, so it proves its envelope again.
		f.ok(f.post(eventName(3), f.cf, "team@example.com", body))
		f.check(f.domain.ID, domain.Inbound, domain.StatusVerified)
		_, err := f.UpdateConnection(ctx, f.cf.ID, func(c domain.ProviderConnection) (domain.ProviderConnection, error) {
			return c.Patched(domain.ConnectionPatch{ExpectedRevision: c.Revision, CredentialRef: ptr("cf-new")})
		})
		f.ok(err)
		f.check(f.domain.ID, domain.Inbound, domain.StatusPending)
	})
}

// A repeat of an event changes nothing, so it proves no envelope either.
func TestRepeatProvesNothing(t *testing.T) {
	eachSplit(t, func(f *split) {
		ctx, other := f.Context(), f.connect(domain.AdapterCloudflare, "cf-other")
		body := letter("team@example.com", "Hi")
		proven := func(id string, want bool) {
			f.Helper()
			f.ok(f.post(id, other, "team@example.com", body))
			if d, err := f.Domain(ctx, f.domain.ID); err != nil || d.Inbound.EnvelopeProven != want {
				f.Errorf("%s: %+v, %v", id, d.Inbound, err)
			}
		}
		proven(eventName(1), false) // the domain isn't of this connection yet
		_, err := f.UpdateDomain(ctx, f.domain.ID, func(d domain.MailDomain) (domain.MailDomain, error) {
			return d.Patched(domain.DomainPatch{ExpectedRevision: d.Revision, InboundID: &other.ID})
		})
		f.ok(err)
		proven(eventName(1), false)
		proven(eventName(2), true)
	})
}

// stopped fails when more is read of it than a refusal needs.
type stopped struct{ read int }

func (s *stopped) Read(b []byte) (int, error) {
	s.read += len(b)
	return len(b), nil
}

func TestWebhookSizes(t *testing.T) {
	eachSplit(t, func(f *split) {
		large := append(letter("team@example.com", "large"), bytes.Repeat([]byte("line\r\n"), 200<<10)...)
		f.ok(f.post(eventName(1), f.cf, "team@example.com", large))
		// A Worker refuses a message for good on ErrInvalid, so this isn't one.
		f.fails(f.hooks.Accept(f.Context(), f.cf.ID, nil, iotest.ErrReader(io.ErrUnexpectedEOF)), domain.ErrUnavailable)
		for id, most := range map[string]int{f.cf.ID: 28 << 20, f.ses.ID: 2 << 20, "con_none": 0} {
			s := &stopped{}
			if err := f.hooks.Accept(f.Context(), id, nil, s); err == nil || s.read > most*2 {
				f.Errorf("%s read %d, %v", id, s.read, err)
			}
		}
	})
}

// ---- Sending through SES

func (f *split) event(e object) {
	f.Helper()
	f.events++
	body := f.aws.Sign(sestest.Notification(fmt.Sprint("m-", f.events), f.now(), e))
	for range 2 { // SNS can send a message more than once
		f.ok(f.hooks.Accept(f.Context(), f.ses.ID, nil, bytes.NewReader(body)))
		f.ok(f.hooks.Once(f.Context()))
	}
}

func about(id string, tags ...string) object {
	m := object{"messageId": id, "timestamp": time.Now().UTC().Format(time.RFC3339)}
	if len(tags) > 0 {
		m["tags"] = object{"uplink_submission": tags}
	}
	return m
}

func TestSESEventsAreForEachRecipient(t *testing.T) {
	eachSplit(t, func(f *split) {
		s := f.submitted("kim@example.org", "lee@example.org", "max@example.org")
		f.ok(f.send.Once(f.Context()))
		id := f.aws.Sent()[0].ID
		f.event(object{"eventType": "Delivery", "mail": about(id), "delivery": object{"recipients": []string{"kim@example.org"}}})
		f.event(object{"eventType": "Bounce", "mail": about(id), "bounce": object{"bounceType": "Permanent", "bouncedRecipients": []object{{"emailAddress": "lee@example.org"}, {"emailAddress": "stranger@example.net"}}}})
		f.event(object{"eventType": "Bounce", "mail": about(id), "bounce": object{"bounceType": "Transient", "bouncedRecipients": []object{{"emailAddress": "max@example.org"}}}})
		f.event(object{"eventType": "Complaint", "mail": about(id), "complaint": object{"complainedRecipients": []object{{"emailAddress": "hidden@example.org"}}}})
		if got := f.submission(s.ID); recipients(got) != "DELIVERED BOUNCED BOUNCED COMPLAINED" || got.State != domain.SubmissionPartiallyFailed {
			f.Errorf("%s: %s", got.State, recipients(got))
		}
		list, _, err := f.admin.Suppressions(f.Context(), ann, "", app.PageRequest{})
		f.ok(err)
		var got []string
		for _, one := range list {
			got = append(got, one.Address+" "+string(one.Reason))
		}
		slices.Sort(got)
		if want := []string{"hidden@example.org " + string(domain.SuppressedComplaint), "lee@example.org " + string(domain.SuppressedHardBounce)}; !slices.Equal(got, want) {
			f.Errorf("%v, want %v", got, want)
		}
	})
}

// SES can't be asked again, so nothing is sent twice. An event has the answer.
func TestSESLostAnswer(t *testing.T) {
	eachSplit(t, func(f *split) {
		ctx := f.Context()
		f.aws.Refuse(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/outbound-emails") {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, nil
		})
		s := f.submitted("kim@example.org")
		for range 4 {
			f.ok(f.send.Once(ctx))
			f.later(time.Hour)
		}
		if got := f.submission(s.ID); got.State != domain.SubmissionReconciling || got.FailureReason != domain.FailureTimedOut {
			f.Fatalf("%s %s", got.State, got.FailureReason)
		}
		sends := 0
		for _, c := range f.aws.Calls() {
			if strings.HasSuffix(c, "/outbound-emails") {
				sends++
			}
		}
		if sends != 1 {
			f.Errorf("it was sent %d times", sends)
		}
		delivery := object{"recipients": []string{"kim@example.org"}}
		f.event(object{"eventType": "Delivery", "mail": about("0102-other"), "delivery": delivery})
		f.event(object{"eventType": "Delivery", "mail": about("0102-other", "sub_none"), "delivery": delivery})
		if got := f.submission(s.ID); got.State != domain.SubmissionReconciling {
			f.Errorf("%s by an event about another message", got.State)
		}
		f.event(object{"eventType": "Delivery", "mail": about("0102-msg-1", s.ID), "delivery": delivery})
		if got := f.submission(s.ID); recipients(got) != "DELIVERED ACCEPTED" || len(f.sent()) != 1 {
			f.Errorf("%s with %d copies", recipients(got), len(f.sent()))
		}
	})
}

// A connection that SES slows down waits. No other one ever takes over.
func TestSESThrottling(t *testing.T) {
	eachSplit(t, func(f *split) {
		ctx := f.Context()
		f.connect(domain.AdapterSES, "ses-other")
		f.aws.Refuse(func(*http.Request) (*http.Response, error) {
			return sestest.Error(429, "TooManyRequestsException", "Maximum sending rate exceeded."), nil
		})
		s := f.submitted("kim@example.org")
		before := len(f.aws.Calls())
		f.ok(f.send.Once(ctx))
		f.ok(f.send.Once(ctx))
		if got := f.submission(s.ID); got.State != domain.SubmissionQueued || got.FailureReason != domain.FailureThrottled || len(f.aws.Calls()) != before+1 {
			f.Errorf("%s %s after %d calls", got.State, got.FailureReason, len(f.aws.Calls())-before)
		}
		f.aws.Refuse(nil)
		f.later(time.Minute)
		f.ok(f.send.Once(ctx))
		if got := f.submission(s.ID); got.State != domain.SubmissionAccepted || !strings.Contains(f.aws.LastAuthorization(), "Credential=ses-main/") {
			f.Errorf("%s, signed %s", got.State, f.aws.LastAuthorization())
		}
	})
}

func TestSubscriptionIsConfirmed(t *testing.T) {
	eachSplit(t, func(f *split) {
		ctx := f.Context()
		m := sestest.Notification("m-sub", f.now(), "You have chosen to subscribe")
		m["Type"], m["Token"], m["SubscribeURL"] = "SubscriptionConfirmation", "abc123", "https://sns.eu-west-1.amazonaws.com/?x"
		f.ok(f.hooks.Accept(ctx, f.ses.ID, nil, bytes.NewReader(f.aws.Sign(m))))
		confirms := func() (n int) {
			for _, c := range f.aws.Calls() {
				if c == "GET sns.eu-west-1.amazonaws.com/" {
					n++
				}
			}
			return n
		}
		f.aws.Refuse(func(*http.Request) (*http.Response, error) { return sestest.Answer(500, "", ""), nil })
		if err := f.hooks.Once(ctx); err == nil || strings.Contains(err.Error(), "abc123") {
			f.Errorf("%v", err)
		}
		f.aws.Refuse(nil)
		for range 2 {
			f.later(time.Hour)
			f.ok(f.hooks.Once(ctx))
		}
		if confirms() != 2 {
			f.Errorf("%d calls", confirms())
		}
	})
}
