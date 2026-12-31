// SPDX-License-Identifier: Apache-2.0

package sqlstore_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/dbtest"
	"github.com/Work-Fort/Uplink/internal/infra/sqlstore"
)

// The contract of the store: each of these tests runs on SQLite and PostgreSQL.

type fixture struct {
	*testing.T
	*sqlstore.Store
	db string
}

func each(t *testing.T, test func(f *fixture)) {
	t.Helper()
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		s, err := sqlstore.Open(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		})
		test(&fixture{t, s, db})
	})
}

func (f *fixture) fails(err, want error) {
	f.Helper()
	if !errors.Is(err, want) {
		f.Errorf("got %v, want %v", err, want)
	}
}

func (f *fixture) equal(got, want any) {
	f.Helper()
	if !reflect.DeepEqual(got, want) {
		f.Errorf("\n got %+v\nwant %+v", got, want)
	}
}

func must[T any](v T, err error) func(f *fixture) T {
	return func(f *fixture) T {
		f.Helper()
		if err != nil {
			f.Fatal(err)
		}
		return v
	}
}

func ptr[T any](v T) *T { return &v }

func (f *fixture) connection() domain.ProviderConnection {
	f.Helper()
	return must(f.CreateConnection(f.Context(), domain.ProviderConnection{Name: "Main", Adapter: domain.AdapterResend, CredentialRef: "mail-main", Enabled: true,
		DailyCap: ptr[int64](100)}))(f)
}

func (f *fixture) domain(name, out, in string) domain.MailDomain {
	f.Helper()
	return must(f.CreateDomain(f.Context(), must(domain.NewMailDomain(name, out, in))(f)))(f)
}

func (f *fixture) verify(id string, dir domain.Direction) domain.MailDomain {
	f.Helper()
	return must(f.UpdateDomain(f.Context(), id, func(d domain.MailDomain) (domain.MailDomain, error) {
		b := *d.Binding(dir)
		if dir == domain.Inbound {
			d = d.EnvelopeObserved(b.ConnectionID, b.Revision)
		}
		return d.Checked(dir, b.ConnectionID, b.Revision, domain.DomainCheck{Status: domain.StatusVerified, Records: []domain.DNSRecord{
			{Type: "MX", Name: "example.com", Value: "mx.example.net", Priority: ptr[int32](10), Status: domain.StatusVerified}}}, time.UnixMilli(1000).UTC()), nil
	}))(f)
}

func (f *fixture) mailbox(addresses ...string) domain.Mailbox {
	f.Helper()
	return must(f.CreateMailbox(f.Context(), domain.Mailbox{Name: "Team", Class: domain.MailboxHuman, Addresses: addresses}))(f)
}

// sending is a mailbox with a sender whose domain is verified.
func (f *fixture) sending() (domain.ProviderConnection, domain.MailDomain, domain.Mailbox, domain.SenderIdentity) {
	f.Helper()
	c := f.connection()
	d := f.domain("example.com", c.ID, "")
	d = f.verify(d.ID, domain.Outbound)
	m := f.mailbox("team@example.com")
	s := must(f.CreateSender(f.Context(), domain.SenderIdentity{DomainID: d.ID, Address: "team@example.com", DisplayName: "Team", MailboxID: m.ID, Enabled: true}))(f)
	return c, d, m, s
}

func TestReopen(t *testing.T) {
	each(t, func(f *fixture) {
		key := must(f.PageKey(f.Context()))(f)
		c := f.connection()
		again := must(sqlstore.Open(f.Context(), f.db))(f)
		defer again.Close() //nolint:errcheck // only read
		f.equal(must(again.PageKey(f.Context()))(f), key)
		f.equal(must(again.Connection(f.Context(), c.ID))(f), c)
		if err := again.Ping(f.Context()); err != nil || len(key) != 32 {
			f.Errorf("%v, %d bytes", err, len(key))
		}
	})
}

func TestConnections(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		a, b := f.connection(), f.connection()
		f.equal(must(f.Connection(ctx, a.ID))(f), a)
		f.equal(must(f.Connections(ctx, domain.Page{Limit: 1}))(f), []domain.ProviderConnection{a})
		f.equal(must(f.Connections(ctx, domain.Page{After: a.ID, Limit: 5}))(f), []domain.ProviderConnection{b})
		_, err := f.Connection(ctx, "con_none")
		f.fails(err, domain.ErrNotFound)

		// A change of the name keeps the bindings, one of the credential doesn't.
		d := f.domain("example.com", a.ID, b.ID)
		f.verify(d.ID, domain.Inbound)
		d = f.verify(d.ID, domain.Outbound)
		name := must(f.UpdateConnection(ctx, a.ID, func(c domain.ProviderConnection) (domain.ProviderConnection, error) {
			return c.Patched(domain.ConnectionPatch{ExpectedRevision: 1, Name: ptr("Other")})
		}))(f)
		if name.Revision != 2 || !must(f.Domain(ctx, d.ID))(f).Proven(domain.Outbound) {
			f.Errorf("%+v", name)
		}
		must(f.UpdateConnection(ctx, a.ID, func(c domain.ProviderConnection) (domain.ProviderConnection, error) {
			return c.Patched(domain.ConnectionPatch{ExpectedRevision: 2, CredentialRef: ptr("mail-other")})
		}))(f)
		after := must(f.Domain(ctx, d.ID))(f)
		if after.Proven(domain.Outbound) || after.Outbound.Revision != d.Outbound.Revision+1 || !after.Proven(domain.Inbound) || after.Revision != d.Revision+1 {
			f.Errorf("after another credential: %+v", after)
		}
		_, err = f.UpdateConnection(ctx, a.ID, func(c domain.ProviderConnection) (domain.ProviderConnection, error) {
			return c.Patched(domain.ConnectionPatch{ExpectedRevision: 2, Name: ptr("Late")})
		})
		f.fails(err, domain.ErrRevisionConflict)

		f.fails(f.DeleteConnection(ctx, domain.Actor{Kind: domain.KindUser, ID: "ann"}, a.ID, 1), domain.ErrRevisionConflict)
		f.fails(f.DeleteConnection(ctx, domain.Actor{Kind: domain.KindUser, ID: "ann"}, a.ID, 3), domain.ErrStateConflict)
		f.fails(f.DeleteDomain(ctx, d.ID, after.Revision), nil)
		f.fails(f.DeleteConnection(ctx, domain.Actor{Kind: domain.KindUser, ID: "ann"}, a.ID, 3), nil)
		f.fails(f.DeleteConnection(ctx, domain.Actor{Kind: domain.KindUser, ID: "ann"}, a.ID, 3), domain.ErrNotFound)
	})
}

func TestDomains(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		out, in := f.connection(), f.connection()
		d := f.domain("example.com", out.ID, in.ID)
		f.equal(must(f.Domain(ctx, d.ID))(f), d)
		_, err := f.CreateDomain(ctx, must(domain.NewMailDomain("example.com", "", ""))(f))
		f.fails(err, domain.ErrStateConflict)
		_, err = f.CreateDomain(ctx, must(domain.NewMailDomain("example.org", "con_none", ""))(f))
		f.fails(err, domain.ErrInvalid)

		f.verify(d.ID, domain.Outbound)
		d = f.verify(d.ID, domain.Inbound)
		f.equal(must(f.Domains(ctx, domain.Page{Limit: 5}))(f), []domain.MailDomain{d})
		if !d.Proven(domain.Outbound) || !d.Proven(domain.Inbound) || d.Outbound.Records[0].Value != "mx.example.net" {
			f.Fatalf("%+v", d)
		}
		// Rebinding one direction takes its own proof, and leaves the other alone.
		next := must(f.UpdateDomain(ctx, d.ID, func(d domain.MailDomain) (domain.MailDomain, error) {
			return d.Patched(domain.DomainPatch{ExpectedRevision: d.Revision, OutboundID: &in.ID})
		}))(f)
		if next.Proven(domain.Outbound) || next.Outbound.Proof != nil || next.Outbound.Records != nil {
			f.Errorf("rebound: %+v", next.Outbound)
		}
		f.equal(next.Inbound, d.Inbound)
		_, err = f.UpdateDomain(ctx, d.ID, func(d domain.MailDomain) (domain.MailDomain, error) {
			return d.Patched(domain.DomainPatch{ExpectedRevision: d.Revision, OutboundID: ptr("con_none")})
		})
		f.fails(err, domain.ErrInvalid)
		f.equal(must(f.Domain(ctx, d.ID))(f), next)

		m := f.mailbox("team@example.com")
		f.fails(f.DeleteDomain(ctx, d.ID, next.Revision), domain.ErrStateConflict)
		must(f.UpdateMailbox(ctx, m.ID, func(m domain.Mailbox) (domain.Mailbox, error) {
			return m.Patched(domain.MailboxPatch{ExpectedRevision: 1, Addresses: &[]string{}}, false)
		}))(f)
		f.fails(f.DeleteDomain(ctx, d.ID, 1), domain.ErrRevisionConflict)
		f.fails(f.DeleteDomain(ctx, d.ID, next.Revision), nil)
	})
}

func TestSenders(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		c, d, m, s := f.sending()
		if !s.Verified || s.Revision != 1 {
			f.Errorf("%+v", s)
		}
		other := f.mailbox("other@example.com")
		for name, i := range map[string]struct {
			domain.SenderIdentity
			want error
		}{
			"no domain":         {domain.SenderIdentity{DomainID: "dom_none", Address: "a@example.com", MailboxID: m.ID}, domain.ErrInvalid},
			"no mailbox":        {domain.SenderIdentity{DomainID: d.ID, Address: "a@example.com", MailboxID: "mbx_none"}, domain.ErrInvalid},
			"another domain":    {domain.SenderIdentity{DomainID: d.ID, Address: "a@example.org", MailboxID: m.ID}, domain.ErrInvalid},
			"another's":         {domain.SenderIdentity{DomainID: d.ID, Address: "team@example.com", MailboxID: other.ID}, domain.ErrAddressInUse},
			"another's own":     {domain.SenderIdentity{DomainID: d.ID, Address: "other@example.com", MailboxID: m.ID}, domain.ErrAddressInUse},
			"twice in the same": {domain.SenderIdentity{DomainID: d.ID, Address: "team@example.com", MailboxID: m.ID}, domain.ErrStateConflict},
		} {
			if _, err := f.CreateSender(ctx, i.SenderIdentity); !errors.Is(err, i.want) {
				f.Errorf("%s: %v", name, err)
			}
		}
		off := must(f.CreateSender(ctx, domain.SenderIdentity{DomainID: d.ID, Address: "off@example.com", MailboxID: m.ID}))(f)
		theirs := must(f.CreateSender(ctx, domain.SenderIdentity{DomainID: d.ID, Address: "other@example.com", MailboxID: other.ID, Enabled: true}))(f)
		_, err := f.UpdateMailbox(ctx, other.ID, func(m domain.Mailbox) (domain.Mailbox, error) {
			return m.Patched(domain.MailboxPatch{ExpectedRevision: 1, Addresses: &[]string{"other@example.com", "off@example.com"}}, true)
		})
		f.fails(err, domain.ErrAddressInUse) // m could go on sending from it
		list := func(filter domain.SenderFilter) []domain.SenderIdentity {
			f.Helper()
			return must(f.Senders(ctx, filter, domain.Page{Limit: 9}))(f)
		}
		f.equal(list(domain.SenderFilter{}), []domain.SenderIdentity{s, off, theirs})
		f.equal(list(domain.SenderFilter{MailboxID: m.ID}), []domain.SenderIdentity{s, off})
		f.equal(list(domain.SenderFilter{MailboxID: m.ID, UsableOnly: true}), []domain.SenderIdentity{s})
		f.equal(must(f.SendingConnections(ctx, m.ID))(f), []domain.ProviderConnection{must(f.Connection(ctx, c.ID))(f)})

		// Text changes give unsent drafts a new snapshot; disabling doesn't.
		draft := must(f.CreateDraft(ctx, domain.Draft{MailboxID: m.ID, SenderIdentityID: s.ID, Author: domain.Actor{Kind: domain.KindUser, ID: "sub_a"}}))(f)
		must(f.UpdateDraft(ctx, m.ID, draft.ID, func(d domain.Draft) (domain.Draft, error) {
			d.Status, d.Revision = domain.DraftPendingReview, d.Revision+1
			return d, nil
		}))(f)
		patch := func(p domain.SenderPatch) domain.SenderIdentity {
			f.Helper()
			return must(f.UpdateSender(ctx, s.ID, func(s domain.SenderIdentity) (domain.SenderIdentity, bool, error) { return s.Patched(p) }))(f)
		}
		patch(domain.SenderPatch{ExpectedRevision: 1, Enabled: ptr(false)})
		if got := must(f.Draft(ctx, m.ID, draft.ID))(f); got.Revision != 2 || got.Status != domain.DraftPendingReview {
			f.Errorf("%+v", got)
		}
		s = patch(domain.SenderPatch{ExpectedRevision: 2, Enabled: ptr(true), DisplayName: ptr("The team")})
		if got := must(f.Draft(ctx, m.ID, draft.ID))(f); got.Revision != 3 || got.Status != domain.DraftEditing {
			f.Errorf("%+v", got)
		}

		// No sender is usable without a proof of the binding that is there now.
		must(f.UpdateDomain(ctx, d.ID, func(d domain.MailDomain) (domain.MailDomain, error) { return d.CredentialChanged(c.ID), nil }))(f)
		if got := must(f.Sender(ctx, s.ID))(f); got.Verified || len(list(domain.SenderFilter{UsableOnly: true})) > 0 {
			f.Errorf("%+v", got)
		}
		f.fails(f.DeleteSender(ctx, s.ID, s.Revision), domain.ErrStateConflict)
		f.fails(f.DeleteDraft(ctx, m.ID, draft.ID, 3), nil)
		f.fails(f.DeleteSender(ctx, s.ID, 1), domain.ErrRevisionConflict)
		f.fails(f.DeleteSender(ctx, s.ID, s.Revision), nil)
	})
}

func TestSuppressions(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		always := must(f.CreateSuppression(ctx, domain.Suppression{Address: "a@example.org", Reason: domain.SuppressedManual}))(f)
		_, err := f.CreateSuppression(ctx, domain.Suppression{Address: "a@example.org", Reason: domain.SuppressedComplaint})
		f.fails(err, domain.ErrStateConflict)
		// One that has expired isn't there, nor in the way of a new one.
		must(f.CreateSuppression(ctx, domain.Suppression{Address: "b@example.org", Reason: domain.SuppressedManual, ExpiresAt: time.Now().Add(-time.Hour)}))(f)
		f.equal(must(f.Suppressions(ctx, "", domain.Page{Limit: 9}))(f), []domain.Suppression{always})
		b := must(f.CreateSuppression(ctx, domain.Suppression{Address: "b@example.org", Reason: domain.SuppressedHardBounce, ExpiresAt: time.Now().Add(time.Hour)}))(f)
		f.equal(must(f.Suppressions(ctx, "b@example.org", domain.Page{Limit: 9}))(f), []domain.Suppression{b})
		f.fails(f.DeleteSuppression(ctx, b.ID), nil)
		f.fails(f.DeleteSuppression(ctx, b.ID), domain.ErrNotFound)
	})
}

func TestMailboxes(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		f.domain("example.com", "", "")
		a := must(f.CreateMailbox(ctx, domain.Mailbox{Name: "A", Class: domain.MailboxHuman, Sensitive: true, Addresses: []string{"z@example.com", "a@example.com"},
			Limits: domain.OutboundLimits{DailyCap: ptr[int64](0), MaxPerMessage: ptr[int32](5), AllowedRecipients: []string{"x@example.org"}, AllowedDomains: []string{"example.net"}}}))(f)
		b := must(f.CreateMailbox(ctx, domain.Mailbox{Name: "B", Class: domain.MailboxAgent, AssignedAgentID: "agt_1"}))(f)
		f.equal(must(f.Mailbox(ctx, a.ID))(f), a)
		f.equal(must(f.Mailboxes(ctx, domain.Page{Limit: 9}))(f), []domain.Mailbox{a, b})
		_, err := f.CreateMailbox(ctx, domain.Mailbox{Name: "C", Class: domain.MailboxHuman, Addresses: []string{"a@example.com"}})
		f.fails(err, domain.ErrAddressInUse)
		_, err = f.CreateMailbox(ctx, domain.Mailbox{Name: "C", Class: domain.MailboxHuman, Addresses: []string{"a@example.org"}})
		f.fails(err, domain.ErrInvalid)
		if n := len(must(f.Mailboxes(ctx, domain.Page{Limit: 9}))(f)); n != 2 {
			f.Errorf("%d mailboxes after refusals", n)
		}
		move := func(id string, revision int64, to ...string) error {
			_, err := f.UpdateMailbox(ctx, id, func(m domain.Mailbox) (domain.Mailbox, error) {
				return m.Patched(domain.MailboxPatch{ExpectedRevision: revision, Addresses: &to}, true)
			})
			return err
		}
		f.fails(move(b.ID, 1, "a@example.com"), domain.ErrAddressInUse)
		f.fails(move(a.ID, 1, "z@example.com"), nil)
		f.fails(move(b.ID, 1, "a@example.com"), nil)
		f.fails(move(b.ID, 1), domain.ErrRevisionConflict)
		f.equal(must(f.Mailbox(ctx, b.ID))(f).Addresses, []string{"a@example.com"})
		// Whatever the update says, whose mailbox it is stays.
		got := must(f.UpdateMailbox(ctx, b.ID, func(m domain.Mailbox) (domain.Mailbox, error) {
			m.Class, m.AssignedAgentID, m.Revision = domain.MailboxHuman, "", m.Revision+1
			return m, nil
		}))(f)
		if got.Class != domain.MailboxAgent || got.AssignedAgentID != "agt_1" {
			f.Errorf("%+v", got)
		}
	})
}

func TestWebhookEvents(t *testing.T) {
	each(t, func(f *fixture) {
		ctx, start := f.Context(), time.UnixMilli(5000).UTC()
		e := domain.StoredWebhook{ConnectionID: "con_1", ReceivedAt: start, WebhookEvent: domain.WebhookEvent{ID: "msg_1", Kind: domain.WebhookInbound, Payload: []byte(`{"a":1}`)}}
		var fresh atomic.Int32
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				repeat, err := f.SaveWebhook(ctx, e)
				f.fails(err, nil)
				if !repeat {
					fresh.Add(1)
				}
			})
		}
		wg.Wait()
		f.equal(fresh.Load(), int32(1))
		other := e
		other.ConnectionID, other.Kind = "con_2", domain.WebhookOther // the ID is of the connection
		f.equal(must(f.SaveWebhook(ctx, other))(f), false)

		claim := func(at time.Duration, want ...domain.StoredWebhook) {
			f.Helper()
			f.equal(must(f.ClaimWebhooks(ctx, start.Add(at), start.Add(at+time.Minute), 9))(f), want)
		}
		e.Attempts = 1
		claim(0, e)
		claim(time.Second) // it is leased
		e.Attempts = 2
		claim(2*time.Minute, e) // whoever had it is gone
		f.fails(f.RetryWebhook(ctx, "con_1", "msg_1", start.Add(time.Hour)), nil)
		claim(30 * time.Minute)
		e.Attempts = 3
		claim(time.Hour, e)
		f.fails(f.FinishWebhook(ctx, "con_1", "msg_1"), nil)
		claim(24 * time.Hour)
		f.equal(must(f.SaveWebhook(ctx, e))(f), true)
		claim(48 * time.Hour)
	})
}

// All connections with the same signing key share its tokens.
func TestWebhookTokens(t *testing.T) {
	each(t, func(f *fixture) {
		ctx, start := f.Context(), time.UnixMilli(5000).UTC()
		save := func(connection, event, key, token string) (repeat bool) {
			e := domain.StoredWebhook{ConnectionID: connection, ReceivedAt: start, WebhookEvent: domain.WebhookEvent{ID: event, Kind: domain.WebhookDelivery, Once: domain.WebhookToken{KeyFingerprint: key, Token: token}}}
			return must(f.SaveWebhook(ctx, e))(f)
		}
		var fresh atomic.Int32
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Go(func() {
				if !save(fmt.Sprint("con_", i), fmt.Sprint("event-", i), "key-1", "token-1") {
					fresh.Add(1)
				}
			})
		}
		wg.Wait()
		f.equal(fresh.Load(), int32(1))
		f.equal(len(must(f.ClaimWebhooks(ctx, start, start.Add(time.Minute), 9))(f)), 1)
		f.equal(save("con_1", "event-7", "key-1", "token-2"), false)
		f.equal(save("con_1", "event-8", "key-2", "token-1"), false)

		f.equal(must(f.EventConfirmed(ctx, "con_1", "event-7"))(f), false) // a webhook confirms nothing
		for range 2 {
			f.fails(f.ConfirmEvent(ctx, "con_1", "event-7", start), nil)
		}
		f.equal(must(f.EventConfirmed(ctx, "con_1", "event-7"))(f), true)
		f.equal(must(f.EventConfirmed(ctx, "con_2", "event-7"))(f), false)
	})
}

func TestSuppressForGood(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		for _, s := range []domain.Suppression{{Address: "a@example.org", Reason: domain.SuppressedManual, ExpiresAt: time.Now().Add(time.Hour)}, {Address: "b@example.org", Reason: domain.SuppressedManual}} {
			must(f.CreateSuppression(ctx, s))(f)
		}
		for _, address := range []string{"a@example.org", "b@example.org", "c@example.org", "c@example.org"} {
			f.fails(f.Suppress(ctx, address, domain.SuppressedHardBounce), nil)
		}
		got := map[string]domain.SuppressionReason{}
		for _, s := range must(f.Suppressions(ctx, "", domain.Page{Limit: 9}))(f) {
			if got[s.Address] = s.Reason; !s.ExpiresAt.IsZero() {
				f.Errorf("%s ends", s.Address)
			}
		}
		f.equal(got, map[string]domain.SuppressionReason{"a@example.org": "HARD_BOUNCE", "b@example.org": "MANUAL", "c@example.org": "HARD_BOUNCE"})
	})
}

func TestDeliveries(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		a, b := f.mailbox(), f.mailbox()
		when := time.UnixMilli(5000).UTC()
		content := domain.MessageContent{From: domain.EmailAddress{Address: "x@example.org", DisplayName: "X"}, To: []domain.EmailAddress{{Address: "team@example.com"}},
			Subject: "Hello", BodyText: "Synthetic", Blocks: []byte{1, 0, 255}, HasHTML: true, SPF: "pass", SentAt: when,
			Attachments: []domain.StoredObject{{ObjectKey: "in/1", ObjectVersion: "v1", Filename: "a.txt", MediaType: "text/plain", SizeBytes: 3, SHA256: "00"}}}
		out := must(f.Deliver(ctx, content, []domain.Delivery{
			{MailboxID: a.ID, Direction: domain.Inbound, Folder: domain.FolderInbox, ThreadKey: "t", ReceivedAt: when},
			{MailboxID: b.ID, Direction: domain.Inbound, Folder: domain.FolderInbox, ThreadKey: "t", ReceivedAt: when}}))(f)
		if len(out) != 2 || out[0].ContentID != out[1].ContentID || out[0].Attachments[0].ID == out[1].Attachments[0].ID {
			f.Fatalf("%+v", out)
		}
		_, _, err := f.Delivery(ctx, b.ID, out[0].ID)
		f.fails(err, domain.ErrNotFound)
		d, c, err := f.Delivery(ctx, a.ID, out[0].ID)
		f.fails(err, nil)
		f.equal(d, out[0])
		content.ID, content.CreatedAt = c.ID, c.CreatedAt
		f.equal(c, content)
		f.equal(must(f.UnreadCount(ctx, a.ID))(f), int64(1))

		read := func(d domain.Delivery) (domain.Delivery, error) {
			d.Read, d.Labels, d.Revision = true, []string{"later"}, d.Revision+1
			return d, nil
		}
		_, err = f.UpdateDelivery(ctx, b.ID, d.ID, read)
		f.fails(err, domain.ErrNotFound)
		d = must(f.UpdateDelivery(ctx, a.ID, d.ID, read))(f)
		again, unchanged, err := f.Delivery(ctx, a.ID, d.ID)
		f.fails(err, nil)
		f.equal(again, d)
		f.equal(unchanged, content)
		if f.equal(must(f.UnreadCount(ctx, a.ID))(f), int64(0)); must(f.UnreadCount(ctx, b.ID))(f) != 1 {
			f.Error("the other mailbox changed too")
		}
		var kinds []domain.EventKind
		events := must(f.Events(ctx, a.ID, 0, 9))(f)
		for _, e := range events {
			kinds = append(kinds, e.Kind)
		}
		f.equal(kinds, []domain.EventKind{domain.EventDeliveryCreated, domain.EventDeliveryUpdated})
		f.equal(must(f.Events(ctx, a.ID, events[0].Sequence, 9))(f), events[1:])
	})
}

// An object counts once for the Fort, and once for each mailbox that has it, for
// as long as one of them does.
func TestSharedObjects(t *testing.T) {
	each(t, func(f *fixture) {
		ctx, a, b := f.Context(), f.mailbox(), f.mailbox()
		f.fails(f.ExpectObject(ctx, "o/1", time.UnixMilli(1)), nil)
		content := domain.MessageContent{Subject: "Hello", Attachments: []domain.StoredObject{{ObjectKey: "o/1", Filename: "a.txt", MediaType: "text/plain", SizeBytes: 1000, SHA256: "00"}}}
		out := must(f.Deliver(ctx, content, []domain.Delivery{{MailboxID: a.ID, Direction: domain.Inbound, Folder: domain.FolderInbox}, {MailboxID: b.ID, Direction: domain.Inbound, Folder: domain.FolderInbox}}))(f)
		file := func() (buckets []string) {
			f.Helper()
			f.fails(f.StoredObjects(ctx, func(o domain.StoredBytes) {
				if o.Bytes == 1000 {
					for _, r := range o.Buckets {
						buckets = append(buckets, r.ID)
					}
				}
			}), nil)
			slices.Sort(buckets)
			return buckets
		}
		want := []string{a.ID, b.ID}
		slices.Sort(want)
		f.equal(file(), want)
		// There is no call that deletes a delivery yet.
		f.fails(f.RawExec(ctx, "DELETE FROM attachments WHERE owner_id = '"+out[0].ID+"'"), nil)
		f.fails(f.RawExec(ctx, "DELETE FROM deliveries WHERE id = '"+out[0].ID+"'"), nil)
		f.equal(file(), []string{b.ID})
		if g := must(f.Garbage(ctx, time.Now(), 9))(f); len(g) != 0 {
			f.Errorf("an object in use is garbage: %+v", g)
		}
	})
}

func TestStoredContentIsImmutable(t *testing.T) {
	each(t, func(f *fixture) {
		m := f.mailbox()
		must(f.Deliver(f.Context(), domain.MessageContent{Subject: "Hello"}, []domain.Delivery{{MailboxID: m.ID, Direction: domain.Inbound, Folder: domain.FolderInbox}}))(f)
		if err := f.RawExec(f.Context(), `UPDATE message_contents SET subject = 'Changed'`); err == nil {
			f.Error("the content was changed")
		}
	})
}

func TestDraftsAndUploads(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		_, _, m, s := f.sending()
		other := f.mailbox()
		author := domain.Actor{Kind: domain.KindAgent, ID: "agt_1"}
		in := domain.Draft{MailboxID: m.ID, Author: author, SenderIdentityID: s.ID, To: []domain.EmailAddress{{Address: "x@example.org"}}, Bcc: []domain.EmailAddress{{Address: "y@example.org"}}, Subject: "Hi"}
		wrong := in
		wrong.MailboxID = other.ID
		_, err := f.CreateDraft(ctx, wrong)
		f.fails(err, domain.ErrInvalid)
		d := must(f.CreateDraft(ctx, in))(f)
		f.equal(must(f.Draft(ctx, m.ID, d.ID))(f), d)
		_, err = f.Draft(ctx, other.ID, d.ID)
		f.fails(err, domain.ErrNotFound)

		intent := domain.UploadIntent{MailboxID: m.ID, DraftID: d.ID, DraftRevision: 1, Caller: author, Filename: "a.txt", MediaType: "text/plain", SizeBytes: 3, SHA256: "00", ExpiresAt: time.Now().Add(time.Hour)}
		u, late := must(f.CreateUploadIntent(ctx, intent))(f), must(f.CreateUploadIntent(ctx, intent))(f)
		f.equal(must(f.UploadIntent(ctx, d.ID, u.AttachmentID))(f), u)
		expect := func(key string) { f.fails(f.ExpectObject(ctx, key, time.Now().Add(time.Hour)), nil) }
		expect("o/1")
		expect("o/2")
		_, err = f.FinalizeUpload(ctx, d.ID, u.AttachmentID, "o/1", "v1", u.ExpiresAt)
		f.fails(err, domain.ErrStateConflict)
		_, err = f.FinalizeUpload(ctx, "drf_none", u.AttachmentID, "o/1", "v1", time.Now())
		f.fails(err, domain.ErrNotFound)
		d = must(f.FinalizeUpload(ctx, d.ID, u.AttachmentID, "o/1", "v1", time.Now()))(f)
		if d.Revision != 2 || len(d.Attachments) != 1 || d.Attachments[0].ObjectVersion != "v1" {
			f.Fatalf("%+v", d)
		}
		f.equal(must(f.FinalizeUpload(ctx, d.ID, u.AttachmentID, "o/2", "v2", time.Now()))(f), d) // a repeat
		_, err = f.FinalizeUpload(ctx, d.ID, late.AttachmentID, "o/2", "v1", time.Now())
		f.fails(err, domain.ErrRevisionConflict)
		_, err = f.CreateUploadIntent(ctx, intent)
		f.fails(err, domain.ErrRevisionConflict)

		got := must(f.UpdateDraft(ctx, m.ID, d.ID, func(d domain.Draft) (domain.Draft, error) {
			d.Author, d.Subject, d.Attachments, d.Revision = domain.Actor{Kind: domain.KindUser, ID: "sub_b"}, "New", nil, d.Revision+1
			return d, nil
		}))(f)
		if got.Author != author || got.Subject != "New" || len(got.Attachments) != 0 {
			f.Errorf("%+v", got)
		}
		f.fails(f.DeleteDraft(ctx, m.ID, d.ID, 1), domain.ErrRevisionConflict)
		f.fails(f.DeleteDraft(ctx, other.ID, d.ID, 3), domain.ErrNotFound)
		f.fails(f.DeleteDraft(ctx, m.ID, d.ID, 3), nil)
	})
}

func TestSubmissions(t *testing.T) {
	each(t, func(f *fixture) {
		ctx, now := f.Context(), time.Now().UTC().Truncate(time.Millisecond)
		c, _, m, s := f.sending()
		submit := func(draft domain.Draft, key, hash string, daily int64) (domain.Submission, error) {
			by := domain.Actor{Kind: domain.KindUser, ID: "sub_a"}
			return f.Submit(ctx, domain.SubmitRequest{MailboxID: m.ID, DraftID: draft.ID, By: by, IdempotencyKey: key, RequestHash: hash}, now, func(st domain.SubmitState) (domain.Submission, error) {
				if st.Draft.Status != domain.DraftEditing {
					return domain.Submission{}, domain.ErrStateConflict
				}
				if limits := (domain.OutboundLimits{DailyCap: &daily}); st.MailboxUsage.Day+2 > *limits.DailyCap {
					return domain.Submission{}, domain.ErrQuotaExhausted
				}
				return domain.Submission{MailboxID: m.ID, DraftID: draft.ID, SenderIdentityID: s.ID, ConnectionID: c.ID,
					SubmittedBy: by, ApprovedBy: &domain.Actor{Kind: domain.KindUser, ID: "sub_b"}, SnapshotHash: "h", State: domain.SubmissionQueued,
					Recipients: []domain.Recipient{{Address: "x@example.org", Header: domain.HeaderTo, State: domain.RecipientQueued}, {Address: "y@example.org", Header: domain.HeaderBcc, State: domain.RecipientQueued}}}, nil
			})
		}
		newDraft := func() domain.Draft {
			return must(f.CreateDraft(ctx, domain.Draft{MailboxID: m.ID, SenderIdentityID: s.ID, Author: domain.Actor{Kind: domain.KindUser, ID: "sub_a"}}))(f)
		}
		d := newDraft()
		_, err := submit(d, "k", "r", 1)
		f.fails(err, domain.ErrQuotaExhausted)
		if u := must(f.MailboxUsage(ctx, m.ID, now))(f); u != (domain.Usage{}) || must(f.Draft(ctx, m.ID, d.ID))(f).Status != domain.DraftEditing {
			f.Errorf("a refusal reserved %+v", u)
		}
		// Many at once with one key make one submission.
		var wg sync.WaitGroup
		ids := make([]string, 8)
		for i := range ids {
			wg.Go(func() {
				got, err := submit(d, "k", "r", 3)
				if ids[i] = got.ID; err != nil {
					f.Error(err)
				}
			})
		}
		wg.Wait()
		if slices.Sort(ids); ids[0] == "" || ids[0] != ids[7] {
			f.Fatalf("%v", ids)
		}
		_, err = submit(d, "k", "other", 3)
		f.fails(err, domain.ErrIdempotencyConflict)
		_, err = submit(d, "k2", "r", 9)
		f.fails(err, domain.ErrStateConflict)
		_, err = submit(newDraft(), "k", "r", 3)
		f.fails(err, domain.ErrQuotaExhausted) // 2 of 3 are taken
		two := domain.Usage{Hour: 2, Day: 2, Month: 2}
		f.equal(must(f.MailboxUsage(ctx, m.ID, now))(f), two)
		f.equal(must(f.ConnectionUsage(ctx, c.ID, now))(f), two)
		f.equal(must(f.ConnectionUsage(ctx, c.ID, now.AddDate(0, 2, 0)))(f), domain.Usage{})
		_, err = f.UpdateDraft(ctx, m.ID, d.ID, func(d domain.Draft) (domain.Draft, error) { return d, nil })
		f.fails(err, domain.ErrStateConflict)
		_, err = f.Submission(ctx, "mbx_other", ids[0])
		f.fails(err, domain.ErrNotFound)

		sub := must(f.Submission(ctx, m.ID, ids[0]))(f)
		if sub.State != domain.SubmissionQueued || len(sub.Recipients) != 2 || sub.ApprovedBy == nil {
			f.Fatalf("%+v", sub)
		}
		news := must(f.UpdateSubmission(ctx, sub.ID, func(s domain.Submission) (domain.Submission, error) {
			s.Recipients[0].State, s.Recipients[0].UpdatedAt = s.Recipients[0].State.After(domain.RecipientBounced), now
			s.State, s.Revision = domain.SubmissionPartiallyFailed, s.Revision+1
			return s, nil
		}))(f)
		f.equal(must(f.Submission(ctx, m.ID, sub.ID))(f), news)
		if news.Recipients[0].State != domain.RecipientBounced || news.Recipients[1].State != domain.RecipientQueued {
			f.Errorf("%+v", news.Recipients)
		}

		claim := func(at time.Time) []domain.OutboxEntry {
			f.Helper()
			return must(f.ClaimOutbox(ctx, at, at.Add(time.Minute), 9))(f)
		}
		if got := claim(now); len(got) != 1 || got[0].SubmissionID != sub.ID || got[0].Attempts != 1 {
			f.Errorf("%+v", got)
		}
		if got := claim(now.Add(time.Second)); len(got) != 0 {
			f.Errorf("claimed twice: %+v", got)
		}
		if got := claim(now.Add(time.Minute)); len(got) != 1 || got[0].Attempts != 2 {
			f.Errorf("after the lease: %+v", got)
		}
		f.fails(f.RetryOutbox(ctx, sub.ID, now.Add(time.Hour)), nil)
		if got := claim(now.Add(10 * time.Minute)); len(got) != 0 {
			f.Errorf("too early: %+v", got)
		}
		f.fails(f.FinishOutbox(ctx, sub.ID), nil)
		if got := claim(now.Add(2 * time.Hour)); len(got) != 0 {
			f.Errorf("after the end: %+v", got)
		}
	})
}

func TestQuarantine(t *testing.T) {
	each(t, func(f *fixture) {
		ctx, c, when := f.Context(), f.connection(), time.UnixMilli(9000).UTC()
		i := must(f.Quarantine(ctx, domain.QuarantinedItem{ConnectionID: c.ID, Reason: domain.QuarantineUnknownRecipient, ObjectKey: "q/1", ReceivedAt: when, SizeBytes: 7,
			ClaimedRecipients: 2, RetentionExpiresAt: when.Add(time.Hour),
			Summary: &domain.QuarantineSummary{From: domain.EmailAddress{Address: "kim@example.org", DisplayName: "Kim"}, To: []domain.EmailAddress{{Address: "team@example.com"}}, Subject: "Plans"}}))(f)
		f.equal(i.Summary.Subject, "Plans")
		f.equal(must(f.QuarantinedItem(ctx, i.ID))(f), i)
		f.equal(must(f.QuarantinedItems(ctx, domain.Page{Limit: 9}))(f), []domain.QuarantinedItem{i})
		f.fails(f.DeleteQuarantined(ctx, i.ID, 2), domain.ErrRevisionConflict)
		f.fails(f.DeleteQuarantined(ctx, i.ID, 1), nil)
		f.fails(f.DeleteQuarantined(ctx, i.ID, 1), domain.ErrNotFound)
	})
}

func TestIdempotency(t *testing.T) {
	each(t, func(f *fixture) {
		r := domain.IdempotencyRecord{Scope: "s", Key: "k", RequestHash: "h", ResultID: "one"}
		if got, repeat, err := f.Record(f.Context(), r); err != nil || repeat || got != r {
			f.Errorf("%+v, %v, %v", got, repeat, err)
		}
		r.ResultID = "two"
		if got, repeat, err := f.Record(f.Context(), r); err != nil || !repeat || got.ResultID != "one" {
			f.Errorf("%+v, %v, %v", got, repeat, err)
		}
		r.RequestHash = "other"
		_, _, err := f.Record(f.Context(), r)
		f.fails(err, domain.ErrIdempotencyConflict)
		r.Scope = "other"
		_, _, err = f.Record(f.Context(), r)
		f.fails(err, nil)
	})
}

func TestPolicyRevisions(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		_, err := f.CurrentPolicy(ctx)
		f.fails(err, domain.ErrNotFound)
		one := must(f.SavePolicy(ctx, ptr[int64](0), domain.PolicyRevision{HuJSON: "{}", CreatedBy: "uplink"}))(f)
		_, err = f.SavePolicy(ctx, ptr[int64](0), domain.PolicyRevision{HuJSON: "{}"})
		f.fails(err, domain.ErrRevisionConflict)
		two := must(f.SavePolicy(ctx, nil, domain.PolicyRevision{HuJSON: "{ }", Note: "n", RolledBackFrom: ptr[int64](1)}))(f)
		f.equal(must(f.CurrentPolicy(ctx))(f), two)
		f.equal(must(f.PolicyRevision(ctx, 1))(f), one)
		f.equal(must(f.PolicyRevisions(ctx, 0, 9))(f), []domain.PolicyRevision{two, one})
		f.equal(must(f.PolicyRevisions(ctx, 2, 9))(f), []domain.PolicyRevision{one})
		if one.Revision != 1 || two.Revision != 2 || one.SHA256 == two.SHA256 {
			f.Errorf("%+v, %+v", one, two)
		}
	})
}

func TestCancelledContext(t *testing.T) {
	each(t, func(f *fixture) {
		ctx, cancel := context.WithCancel(f.Context())
		cancel()
		if _, err := f.CreateConnection(ctx, domain.ProviderConnection{Adapter: domain.AdapterResend}); err == nil {
			f.Error("it was saved")
		}
	})
}

func TestPullLeases(t *testing.T) {
	each(t, func(f *fixture) {
		ctx, kinds, t0 := f.Context(), []domain.AdapterKind{domain.AdapterIMAPSMTP}, time.Now()
		until := t0.Add(time.Minute)
		c := must(f.CreateConnection(ctx, domain.ProviderConnection{Name: "Own", Adapter: domain.AdapterIMAPSMTP, CredentialRef: "own", Enabled: true}))(f)
		none := func(kinds []domain.AdapterKind, at time.Time) {
			f.Helper()
			_, err := f.ClaimPull(ctx, kinds, at, until)
			f.fails(err, domain.ErrNotFound)
		}
		none(kinds, t0) // no domain receives through it
		d := f.domain("example.com", c.ID, c.ID)
		none(nil, t0)
		none([]domain.AdapterKind{domain.AdapterResend}, t0)

		// Of many workers one gets it.
		var won atomic.Int32
		var workers sync.WaitGroup
		for range 8 {
			workers.Go(func() {
				if _, err := f.ClaimPull(ctx, kinds, t0, until); err == nil {
					won.Add(1)
				} else {
					f.fails(err, domain.ErrNotFound)
				}
			})
		}
		workers.Wait()
		f.equal(won.Load(), int32(1))

		// One that ran out is anybody's, and then the first can't store anything.
		scope := domain.PullScope{AccountFingerprint: "a", Protocol: "imap", Folder: "INBOX", Epoch: "1"}
		old := must(f.ClaimPull(ctx, kinds, until, until.Add(time.Minute)))(f)
		l := must(f.ClaimPull(ctx, kinds, until.Add(time.Minute), until.Add(time.Hour)))(f)
		f.equal([]int{old.Attempts, l.Attempts}, []int{2, 3})
		f.fails(f.SaveCheckpoint(ctx, old, scope, "5"), domain.ErrStateConflict)
		f.fails(f.ReleasePull(ctx, old, true, t0), nil)
		none(kinds, until.Add(2*time.Minute))
		f.fails(f.SaveCheckpoint(ctx, l, scope, "5"), nil)

		read := func(l domain.PullLease, s domain.PullScope, want string) {
			f.Helper()
			got, found, err := f.Checkpoint(ctx, l, s)
			f.fails(err, nil)
			f.equal([]any{got, found}, []any{want, want != ""})
		}
		read(l, scope, "5")
		for _, other := range []domain.PullScope{
			{AccountFingerprint: "b", Protocol: "imap", Folder: "INBOX", Epoch: "1"}, {AccountFingerprint: "a", Protocol: "pop3", Folder: "INBOX", Epoch: "1"},
			{AccountFingerprint: "a", Protocol: "imap", Folder: "Other", Epoch: "1"}, {AccountFingerprint: "a", Protocol: "imap", Folder: "INBOX", Epoch: "2"},
		} {
			read(l, other, "")
		}
		second := scope
		second.Epoch = "2"
		f.fails(f.SaveCheckpoint(ctx, l, second, "1"), nil)
		read(l, second, "1")
		read(l, scope, "") // there is no way back to it

		f.fails(f.ReleasePull(ctx, l, true, until), nil)
		l = must(f.ClaimPull(ctx, kinds, until, until.Add(time.Hour)))(f)
		f.equal(l.Attempts, 1)

		// Another credential is another binding.
		must(f.UpdateConnection(ctx, c.ID, func(c domain.ProviderConnection) (domain.ProviderConnection, error) {
			return c.Patched(domain.ConnectionPatch{ExpectedRevision: c.Revision, CredentialRef: ptr("other")})
		}))(f)
		f.fails(f.SaveCheckpoint(ctx, l, second, "2"), domain.ErrStateConflict)
		f.fails(f.ReleasePull(ctx, l, true, until), nil)
		l = must(f.ClaimPull(ctx, kinds, until, until.Add(time.Hour)))(f)
		read(l, second, "")

		d = must(f.Domain(ctx, d.ID))(f)
		f.fails(f.DeleteDomain(ctx, d.ID, d.Revision), nil)
		c = must(f.Connection(ctx, c.ID))(f)
		f.fails(f.DeleteConnection(ctx, domain.Actor{Kind: domain.KindUser, ID: "ann"}, c.ID, c.Revision), nil)
	})
}
