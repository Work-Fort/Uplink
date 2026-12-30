// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"slices"
	"testing"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
)

// senders asks for those that a caller may use in a mailbox.
func (f *fort) senders(by domain.Caller, mailbox string, r app.PageRequest) ([]string, string, error) {
	admin := app.NewAdmin(app.AdminStores{Senders: f.Store, Mailboxes: f.Store}, f.auth, nil, nil, app.NewPager([]byte("synthetic"), f.now), f.now)
	found, next, err := admin.Senders(f.Context(), by, mailbox, r)
	var ids []string
	for _, s := range found {
		ids = append(ids, s.ID)
	}
	return ids, next, err
}

func (f *fort) newSender(domainID, address, mailbox string, enabled bool) string {
	f.Helper()
	s, err := f.CreateSender(f.Context(), domain.SenderIdentity{DomainID: domainID, Address: address, MailboxID: mailbox, Enabled: enabled})
	f.ok(err)
	return s.ID
}

func TestAuthorizersSeeUsableSenders(t *testing.T) {
	each(t, func(f *fort) {
		// Between two that can be used: one that is off, and one of a domain without a proof.
		f.newSender(f.domain.ID, "off@example.com", f.box.ID, false)
		parsed, err := domain.NewMailDomain("example.net", f.conn.ID, "")
		f.ok(err)
		unproven, err := f.CreateDomain(f.Context(), parsed)
		f.ok(err)
		f.newSender(unproven.ID, "team@example.net", f.box.ID, true)
		usable := []string{f.sender.ID, f.newSender(f.domain.ID, "second@example.com", f.box.ID, true)}
		other, err := f.CreateMailbox(f.Context(), domain.Mailbox{Name: "Other", Class: domain.MailboxAgent, AssignedAgentID: "agt_other"})
		f.ok(err)
		f.newSender(f.domain.ID, "other@example.com", other.ID, true)

		f.access.allow(ben, f.box.ID, domain.PermMailboxRead, domain.PermMailboxAuthorize)
		f.access.allow(ben, other.ID, domain.PermMailboxRead)
		if got, next, err := f.senders(ben, f.box.ID, app.PageRequest{}); err != nil || next != "" || !slices.Equal(got, usable) {
			t.Errorf("%v, %q, %v, want %v", got, next, err, usable)
		}
		// In a person's mailbox, too.
		human := f.mailbox("Human", "human@example.com")
		mine := []string{f.newSender(f.domain.ID, "human@example.com", human.ID, true)}
		f.access.allow(ben, human.ID, domain.PermMailboxRead, domain.PermMailboxAuthorize)
		if got, _, err := f.senders(ben, human.ID, app.PageRequest{}); err != nil || !slices.Equal(got, mine) {
			t.Errorf("%v, %v, want %v", got, err, mine)
		}
		_, _, err = f.senders(ben, other.ID, app.PageRequest{})
		f.fails(err, domain.ErrNotFound)
		_, _, err = f.senders(ben, "", app.PageRequest{})
		f.fails(err, domain.ErrPermissionDenied)

		m, err := f.Mailbox(f.Context(), f.box.ID)
		f.ok(err)
		access, _, err := f.auth.Access(f.Context())
		f.ok(err)
		if got, want := access.Rights(ben, &m), (domain.Rights{Read: true, Lookup: true, Authorize: true}); got != want {
			t.Errorf("the rights are %+v, want %+v", got, want)
		}
	})
}

func TestWhoSeesNoSenders(t *testing.T) {
	const read, authorize = domain.PermMailboxRead, domain.PermMailboxAuthorize
	service := domain.Caller{Kind: "service", ID: "svc_mail"}
	each(t, func(f *fort) {
		f.access.revoke(dev, domain.PermMailboxDraft)
		for name, c := range map[string]struct {
			by          domain.Caller
			mailbox     string
			permissions []string
		}{
			"approves only":     {domain.Caller{Kind: domain.KindUser, ID: "approver"}, f.box.ID, []string{read, domain.PermMailboxApproveSend}},
			"agent":             {dev, f.box.ID, []string{authorize}}, // it reads already
			"service":           {service, f.box.ID, []string{read, authorize}},
			"doesn't read":      {domain.Caller{Kind: domain.KindUser, ID: "no-read"}, f.box.ID, []string{authorize}},
			"doesn't authorize": {domain.Caller{Kind: domain.KindUser, ID: "reader"}, f.box.ID, []string{read}},
		} {
			f.access.allow(c.by, c.mailbox, c.permissions...)
			if got, _, err := f.senders(c.by, c.mailbox, app.PageRequest{}); err == nil {
				t.Errorf("%s: got %v", name, got)
			} else {
				f.fails(err, domain.ErrNotFound)
			}
		}
	})
}

func TestSendersStopWithTheRight(t *testing.T) {
	each(t, func(f *fort) {
		second := f.newSender(f.domain.ID, "second@example.com", f.box.ID, true)
		f.access.allow(ben, f.box.ID, domain.PermMailboxRead, domain.PermMailboxAuthorize)
		got, next, err := f.senders(ben, f.box.ID, app.PageRequest{Size: 1})
		if err != nil || next == "" || !slices.Equal(got, []string{f.sender.ID}) {
			t.Fatalf("%v, %q, %v", got, next, err)
		}
		rest := app.PageRequest{Size: 1, Token: next}
		for _, p := range []string{domain.PermMailboxRead, domain.PermMailboxAuthorize} {
			if got, _, err := f.senders(ben, f.box.ID, rest); err != nil || !slices.Equal(got, []string{second}) {
				t.Errorf("before %s is revoked: %v, %v", p, got, err)
			}
			f.access.revoke(ben, p)
			_, _, err := f.senders(ben, f.box.ID, rest)
			f.fails(err, domain.ErrNotFound)
			f.access.allow(ben, f.box.ID, p)
		}
	})
}
