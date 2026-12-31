// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/imapsmtp"
	"github.com/Work-Fort/Uplink/internal/infra/mailhtml"
	"github.com/Work-Fort/Uplink/internal/infra/mailservertest"
)

// changing is a secret that a test replaces under the same name.
type changing struct{ value atomic.Value }

func (c *changing) Resolve(context.Context, string) (domain.Secret, error) {
	return domain.NewSecret(c.value.Load().(string)), nil
}

func (c *changing) set(protocol string, port int) {
	c.value.Store(mailservertest.Secret(object{protocol: mailservertest.Section(port, "implicit"), "smtp": mailservertest.Section(465, "implicit")}))
}

// own is a Fort with a mail server of its own.
type own struct {
	*fort
	net      *mailservertest.Net
	imap     *mailservertest.IMAP
	pop      *mailservertest.POP3
	smtp     *mailservertest.SMTP
	secret   *changing
	adapters domain.ProviderRegistry
	pull     *app.Puller
}

func eachOwn(t *testing.T, test func(f *own)) {
	t.Helper()
	each(t, func(f *fort) {
		n, implicit := mailservertest.New(f.T), mailservertest.Options{Implicit: true}
		o := &own{fort: f, net: n, secret: &changing{}, imap: n.IMAP("993", &mailservertest.IMAP{Options: implicit}), pop: n.POP3("995", &mailservertest.POP3{Options: implicit}),
			smtp: n.SMTP("465", &mailservertest.SMTP{Options: implicit, Replies: map[string]string{}})}
		o.secret.set("imap", 993)
		o.adapters = domain.ProviderRegistry{domain.AdapterIMAPSMTP: imapsmtp.New(imapsmtp.Config{Lookup: n.Lookup, Dial: n.Dial, Roots: n.Roots})}
		var err error
		f.conn, err = f.CreateConnection(f.Context(), domain.ProviderConnection{Name: "Own", Adapter: domain.AdapterIMAPSMTP, CredentialRef: "own", Enabled: true})
		f.ok(err)
		o.bind(f.domain.ID, f.conn.ID)
		o.pull = app.NewPuller(f.Store, o.adapters, o.secret, f.in, f.now)
		f.mail = app.NewMail(app.MailStores{Mailboxes: f.Store, Deliveries: f.Store, Drafts: f.Store, Submissions: f.Store, Garbage: f.Store}, f.auth, f.objects, mailhtml.Reader{},
			o.adapters, app.NewPager([]byte("synthetic"), f.now), f.now, func() {})
		f.send = app.NewDispatcher(f.Store, f.auth, o.adapters, o.secret, f.objects, mailhtml.Reader{}, f.now)
		test(o)
	})
}

// bind makes a domain use a connection both ways.
func (f *own) bind(id, connection string) {
	f.Helper()
	_, err := f.UpdateDomain(f.Context(), id, func(d domain.MailDomain) (domain.MailDomain, error) {
		return d.Patched(domain.DomainPatch{ExpectedRevision: d.Revision, OutboundID: &connection, InboundID: &connection})
	})
	f.ok(err)
}

// look pulls again, when it is due.
func (f *own) look() {
	f.Helper()
	f.later(2 * time.Minute)
	f.ok(f.pull.Once(f.Context()))
}

func (f *own) quarantined(want ...domain.QuarantineReason) {
	f.Helper()
	items, err := f.QuarantinedItems(f.Context(), domain.Page{Limit: 100})
	f.ok(err)
	var got []domain.QuarantineReason
	for _, i := range items {
		got = append(got, i.Reason)
	}
	if !slices.Equal(got, want) {
		f.Errorf("quarantine has %v, want %v", got, want)
	}
	found, err := f.Deliveries(f.Context(), domain.DeliveryFilter{MailboxID: f.box.ID}, domain.Page{Limit: 10})
	f.ok(err)
	if len(found) != 0 {
		f.Errorf("%d messages got into a mailbox without a proof", len(found))
	}
}

const (
	unproven = domain.QuarantineEnvelopeUnproven
	limit    = domain.QuarantineLimit
)

func pulled(text string) string { return string(raw("team@example.com")) + text + "\r\n" }

// Even a domain that is verified, by another provider's proof, gets nothing.
func TestPulledMailIsQuarantined(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.verify()
		f.imap.Add(pulled("history"))
		f.look()
		f.quarantined()
		f.imap.Add(pulled("new"), "broken", string(raw("someone@example.net"))) // the last is known by the account's name alone
		f.look()
		f.quarantined(unproven, limit, unproven)
		f.look()
		f.quarantined(unproven, limit, unproven)
	})
}

func TestPOP3IsQuarantined(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.secret.set("pop3", 995)
		one, two := mailservertest.Stored{UIDL: "1", Raw: pulled("one")}, mailservertest.Stored{UIDL: "2", Raw: pulled("two")}
		f.pop.Set(one)
		f.look()
		f.pop.Set(one, two)
		f.look()
		f.look()
		f.quarantined(unproven)
	})
}

// flaky can't store quarantined mail for a while.
type flaky struct {
	domain.QuarantineStore
	after atomic.Int32 // how many it takes; negative for all
}

func (s *flaky) Quarantine(ctx context.Context, q domain.QuarantinedItem) (domain.QuarantinedItem, error) {
	if s.after.Load() == 0 {
		return q, errors.New("the disk is full")
	}
	s.after.Add(-1)
	return s.QuarantineStore.Quarantine(ctx, q)
}

func TestThePositionFollowsTheMail(t *testing.T) {
	eachOwn(t, func(f *own) {
		store := &flaky{QuarantineStore: f.Store}
		in := app.NewInbound(app.InboundStores{Mailboxes: f.Store, Deliveries: f.Store, Routes: f.Store, Quarantine: store, Requests: f.Store, Garbage: f.Store},
			f.auth, f.objects, mailhtml.Reader{}, app.NewPager([]byte("synthetic"), f.now), f.now)
		f.pull = app.NewPuller(f.Store, f.adapters, f.secret, in, f.now)
		f.look()
		f.imap.Add(pulled("one"), pulled("two"))
		store.after.Store(1)
		f.later(2 * time.Minute)
		if f.pull.Once(f.Context()) == nil {
			f.Fatal("nobody noticed that a message wasn't stored")
		}
		f.quarantined(unproven)
		store.after.Store(-1)
		f.look()
		f.quarantined(unproven, unproven) // both, and the first only once
	})
}

func TestAnotherEpoch(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.look()
		f.imap.Add(pulled("one"))
		f.look()
		f.imap.Reset(2)
		f.imap.Add(pulled("history"), pulled("history"))
		f.look()
		f.quarantined(unproven)
		f.imap.Add(pulled("new")) // UID 3
		f.look()
		f.quarantined(unproven, unproven)
		// The first epoch comes back, with mail that was never read.
		f.imap.Reset(1)
		f.imap.Add(pulled("a"), pulled("b"), pulled("c"))
		f.look()
		f.quarantined(unproven, unproven)
	})
}

// The same secret name now leads to another account, and then back.
func TestAnotherAccount(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.look()
		f.secret.set("pop3", 995)
		f.pop.Set(mailservertest.Stored{UIDL: "1", Raw: pulled("history")})
		f.imap.Add(pulled("missed"))
		f.look()
		f.quarantined()
		f.secret.set("imap", 993)
		f.look()
		f.quarantined()
		f.imap.Add(pulled("new"))
		f.look()
		f.quarantined(unproven)
	})
}

// A domain that is new to an account gets nothing from before.
func TestAnotherDomain(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.look()
		off := func(on bool) {
			_, err := f.UpdateConnection(f.Context(), f.conn.ID, func(c domain.ProviderConnection) (domain.ProviderConnection, error) {
				return c.Patched(domain.ConnectionPatch{ExpectedRevision: c.Revision, Enabled: &on})
			})
			f.ok(err)
		}
		off(false)
		f.imap.Add(string(raw("kim@example.net")))
		f.look()
		d, err := domain.NewMailDomain("example.net", f.conn.ID, f.conn.ID)
		f.ok(err)
		d, err = f.CreateDomain(f.Context(), d)
		f.ok(err)
		off(true)
		f.look()
		f.quarantined()
		f.imap.Add(string(raw("kim@example.net")))
		f.look()
		f.quarantined(domain.QuarantineAmbiguous) // it names two of the Fort's addresses
		// Without a domain nobody signs in at all.
		f.bind(d.ID, "")
		f.bind(f.domain.ID, "")
		before := len(f.imap.Lines())
		f.look()
		if after := len(f.imap.Lines()); after != before {
			f.Error("read an account that no domain receives through")
		}
	})
}

func TestPullsManyBatches(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.look()
		want := []domain.QuarantineReason{}
		for i := range 45 {
			f.imap.Add(pulled(fmt.Sprint(i)))
			want = append(want, unproven)
		}
		f.look()
		f.quarantined(want...)
	})
}

// Run reads, and ends when it is told to.
func TestPullerRuns(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.look()
		f.imap.Add(pulled("new"))
		f.later(2 * time.Minute)
		ctx, cancel := context.WithCancel(f.Context())
		ended := make(chan struct{})
		go func() { f.pull.Run(ctx); close(ended) }()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if items, err := f.QuarantinedItems(ctx, domain.Page{Limit: 10}); err == nil && len(items) > 0 {
				break
			}
		}
		cancel()
		<-ended
		f.quarantined(unproven)
	})
}

// ---- Sending over SMTP

func TestSMTPOutcomes(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.verify()
		f.smtp.Replies["RCPT TO:<bad@example.org>"] = "550 no such user"
		s := f.submitted("kim@example.org", "bad@example.org")
		f.ok(f.send.Once(f.Context()))
		if got := f.submission(s.ID); got.State != domain.SubmissionPartiallyFailed || recipients(got) != "ACCEPTED FAILED_PERMANENT ACCEPTED" {
			f.Errorf("%s: %s", got.State, recipients(got))
		}
		if taken := f.smtp.Taken(); len(taken) != 1 || strings.Contains(taken[0].Data, "hidden") {
			f.Errorf("%+v", taken)
		}
	})
}

// A message that the server may have is never sent again.
func TestSMTPNeverRepeats(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.verify()
		f.smtp.Replies["."] = "" // it takes the message, and hangs up
		s := f.submitted("kim@example.org")
		for range 5 {
			f.ok(f.send.Once(f.Context()))
			f.later(3 * time.Hour)
		}
		if got := f.submission(s.ID); got.State != domain.SubmissionReconciling || len(f.smtp.Taken()) != 1 {
			f.Errorf("%s after %d", got.State, len(f.smtp.Taken()))
		}
	})
}

// One who has to wait gets the message later, and nobody gets it twice.
func TestSMTPLater(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.verify()
		f.smtp.Replies["RCPT TO:<later@example.org>"] = "451 greylisted"
		s := f.submitted("kim@example.org", "later@example.org")
		f.ok(f.send.Once(f.Context()))
		if got := recipients(f.submission(s.ID)); got != "ACCEPTED QUEUED ACCEPTED" {
			f.Error(got)
		}
		delete(f.smtp.Replies, "RCPT TO:<later@example.org>")
		f.later(time.Hour)
		f.ok(f.send.Once(f.Context()))
		taken := f.smtp.Taken()
		if got := recipients(f.submission(s.ID)); got != "ACCEPTED ACCEPTED ACCEPTED" || len(taken) != 2 || !slices.Equal(taken[1].To, []string{"later@example.org"}) {
			f.Errorf("%s, %+v", got, taken)
		}
	})
}

// A sign-in proves that mail can be sent through the server, and nothing about mail
// that comes in.
func TestOwnServerVerifiesOnlyOutbound(t *testing.T) {
	eachOwn(t, func(f *own) {
		f.access.allow(ann, "", domain.PermProviderManage)
		admin := app.NewAdmin(app.AdminStores{Providers: f.Store, Domains: f.Store, Senders: f.Store, Suppressions: f.Store, Mailboxes: f.Store, Quotas: f.Store},
			f.auth, f.adapters, f.secret, app.NewPager([]byte("synthetic"), f.now), f.now)
		for dir, want := range map[domain.Direction]domain.VerificationStatus{domain.Inbound: domain.StatusUnsupported, domain.Outbound: domain.StatusVerified} {
			d, err := f.Domain(f.Context(), f.domain.ID)
			f.ok(err)
			d, err = admin.VerifyDomain(f.Context(), ann, d.ID, dir, d.Revision)
			f.ok(err)
			if d.Binding(dir).Status != want || d.Proven(dir) != (dir == domain.Outbound) {
				f.Errorf("%s: %+v", dir, d.Binding(dir))
			}
		}
		if got := admin.Capabilities(f.conn); !slices.Equal(got, []domain.ProviderCapability{domain.CapabilitySubmit, domain.CapabilityDomainVerify, domain.CapabilityCheckpointPull}) {
			f.Error(got)
		}
	})
}
