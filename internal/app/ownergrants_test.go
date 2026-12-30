// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailservertest"
)

// The mail server decides what its account may send, so nobody has to verify a domain
// for it. A provider with an API still needs that.
func TestBYOSMTPSendWithoutDomainVerification(t *testing.T) {
	eachOwn(t, func(f *own) {
		ctx := f.Context()
		f.access.allow(ann, "", domain.PermProviderManage)
		admin := app.NewAdmin(app.AdminStores{Providers: f.Store, Domains: f.Store, Senders: f.Store, Suppressions: f.Store, Mailboxes: f.Store, Quotas: f.Store},
			f.auth, f.adapters, f.secret, app.NewPager([]byte("synthetic"), f.now), f.now)

		// setUp makes a sender as an administrator does, in a mailbox of a person.
		setUp := func(kind domain.AdapterKind, name string) (domain.ProviderConnection, domain.MailDomain, domain.SenderIdentity) {
			f.Helper()
			c, err := f.CreateConnection(ctx, domain.ProviderConnection{Name: name, Adapter: kind, CredentialRef: "own", Enabled: true})
			f.ok(err)
			d, err := admin.CreateDomain(ctx, ann, name, c.ID, "")
			f.ok(err)
			box := f.mailbox(name, "ann@"+name)
			s, err := admin.CreateSender(ctx, ann, domain.SenderIdentity{DomainID: d.ID, Address: "ann@" + name, MailboxID: box.ID, Enabled: true})
			f.ok(err)
			f.access.allow(ben, box.ID, domain.PermMailboxRead, domain.PermMailboxDraft, domain.PermMailboxSend)
			return c, d, s
		}
		usable := func(s domain.SenderIdentity) bool {
			f.Helper()
			found, _, err := f.senders(ben, s.MailboxID, app.PageRequest{})
			f.ok(err)
			now, err := f.Sender(ctx, s.ID)
			f.ok(err)
			if listed := slices.Contains(found, s.ID); listed != now.Verified {
				f.Errorf("%s: listed is %v, verified %v", s.Address, listed, now.Verified)
			}
			return now.Verified
		}
		write := func(s domain.SenderIdentity) (domain.Submission, error) {
			f.Helper()
			d, err := f.mail.CreateDraft(ctx, ben, s.MailboxID, domain.DraftContent{SenderIdentityID: s.ID, Subject: "Plans", BodyText: "Hello", To: []domain.EmailAddress{{Address: "kim@example.org"}}})
			f.ok(err)
			return f.mail.Submit(ctx, ben, s.MailboxID, d.ID, app.SubmitDraft{ExpectedRevision: d.Revision, SnapshotHash: d.SnapshotHash(), Confirm: true, IdempotencyKey: "key"})
		}

		conn, own, sender := setUp(domain.AdapterIMAPSMTP, "own.example")
		if own.Outbound.Status != domain.StatusUnverified || !usable(sender) {
			f.Fatalf("the sender can't be used while the domain is %s", own.Outbound.Status)
		}
		sub, err := write(sender)
		f.ok(err)
		f.ok(f.send.Once(ctx))
		sub, err = f.mail.Submission(ctx, ben, sender.MailboxID, sub.ID)
		f.ok(err)
		if taken := f.smtp.Taken(); sub.State != domain.SubmissionAccepted || len(taken) != 1 || !strings.HasPrefix(taken[0].From, "MAIL FROM:<ann@own.example>") {
			f.Errorf("%s, %+v", sub.State, taken)
		}

		// A check signs in, and sends nothing. What it finds blocks nobody.
		check := func(want domain.VerificationStatus) {
			f.Helper()
			d, err := f.Domain(ctx, own.ID)
			f.ok(err)
			d, err = admin.VerifyDomain(ctx, ann, own.ID, domain.Outbound, d.Revision)
			f.ok(err)
			if d.Outbound.Status != want || d.Proven(domain.Outbound) != (want == domain.StatusVerified) {
				f.Errorf("%+v, want %s", d.Outbound, want)
			}
			if len(f.smtp.Taken()) != 1 || !usable(sender) {
				f.Errorf("%d messages, usable %v", len(f.smtp.Taken()), usable(sender))
			}
		}
		check(domain.StatusVerified)
		bad := mailservertest.Section(465, "implicit")
		bad["password"] = "wrong"
		good := f.secret.value.Load()
		f.secret.value.Store(mailservertest.Secret(object{"smtp": bad}))
		check(domain.StatusFailed)
		f.secret.value.Store(mailservertest.Secret(object{"smtp": mailservertest.Section(466, "implicit")})) // nobody listens there
		check(domain.StatusFailed)
		f.secret.value.Store(mailservertest.Secret(object{"imap": mailservertest.Section(993, "implicit")})) // nothing to send with
		check(domain.StatusFailed)
		f.secret.value.Store(good)
		check(domain.StatusVerified)

		// Without a proof, one that is turned off sends nothing.
		other, _, off := setUp(domain.AdapterIMAPSMTP, "off.example")
		_, err = admin.UpdateConnection(ctx, ann, other.ID, domain.ConnectionPatch{ExpectedRevision: other.Revision, Enabled: ptr(false)})
		f.ok(err)
		if usable(off) || !usable(sender) || conn.ID == other.ID {
			f.Error("a connection that is off can be used, or takes another one with it")
		}

		for kind, name := range map[domain.AdapterKind]string{domain.AdapterResend: "resend.example", domain.AdapterSES: "ses.example", domain.AdapterMailgun: "mailgun.example"} {
			c, d, s := setUp(kind, name)
			if usable(s) {
				f.Errorf("%s can be used without a verified domain", kind)
			}
			_, err := write(s)
			f.fails(err, domain.ErrStateConflict)
			_, err = f.UpdateDomain(ctx, d.ID, func(d domain.MailDomain) (domain.MailDomain, error) {
				return d.Checked(domain.Outbound, c.ID, d.Outbound.Revision, domain.DomainCheck{Status: domain.StatusVerified}, f.now()), nil
			})
			f.ok(err)
			if !usable(s) {
				f.Errorf("%s can't be used with a verified domain", kind)
			}
		}
	})
}

// An agent gets nothing of a person's mailbox by default, and exactly what its owner
// gives it by a rule for the agent and that mailbox.
func TestHumanMailboxExplicitAgentGrantAndDenial(t *testing.T) {
	const (
		read, sensitive = domain.PermMailboxRead, domain.PermMailboxReadSens
		draft, send     = domain.PermMailboxDraft, domain.PermMailboxSend
		approve, decide = domain.PermMailboxApproveSend, domain.PermMailboxAuthorize
	)
	t.Run("denied", func(t *testing.T) {
		member := domain.Member{Kind: domain.KindAgent, ID: dev.ID}
		all := []string{read, sensitive, draft, send, approve, decide, "*", "*:*:read", "uplink:*:draft"}
		grants := func(scope map[string]string) (out []domain.Grant) {
			for _, p := range all {
				out = append(out, domain.Grant{Permission: p, Scope: scope})
			}
			return out
		}
		exact, self := map[string]string{"mailbox": "mbx_1"}, []string{dev.Principal()}
		for name, p := range map[string]domain.Policy{
			"nothing":         {},
			"a team":          {Rules: []domain.Rule{{Principals: []string{"team:crew"}, Grants: grants(exact)}}},
			"a group":         {Groups: []domain.Group{{Name: "crew", Members: self}}, Rules: []domain.Rule{{Principals: []string{"group:crew"}, Grants: grants(exact)}}},
			"everyone":        {Rules: []domain.Rule{{Principals: []string{"*"}, Grants: grants(exact)}}},
			"no mailbox":      {Rules: []domain.Rule{{Principals: self, Grants: grants(nil)}}},
			"any mailbox":     {Rules: []domain.Rule{{Principals: self, Grants: grants(map[string]string{"mailbox": "*"})}}},
			"another mailbox": {Rules: []domain.Rule{{Principals: self, Grants: grants(map[string]string{"mailbox": "mbx_2"})}}},
			"a bundle":        {Assignments: []domain.BundleAssignment{{Bundle: "mail", Principals: self}, {Bundle: "mail", Principals: self, Scope: exact}}},
			"another agent":   {Rules: []domain.Rule{{Principals: []string{"agent:agt_other"}, Grants: grants(exact)}}},
			"a user":          {Rules: []domain.Rule{{Principals: []string{"user:" + dev.ID}, Grants: grants(exact)}}},
		} {
			a := domain.Access{Policy: p, Directory: domain.Directory{Principals: map[domain.Member]bool{member: true}, Teams: map[string][]domain.Member{"crew": {member}},
				Bundles: &domain.Bundles{Bundles: []domain.Bundle{{Name: "mail", Grants: grants(nil)}}}, BundlesFresh: true}}
			for _, m := range []domain.Mailbox{{ID: "mbx_1", Class: domain.MailboxHuman}, {ID: "mbx_1", Class: domain.MailboxHuman, Sensitive: true}} {
				if got := a.Rights(dev, &m); got != (domain.Rights{}) {
					t.Errorf("%s, sensitive %v: %+v", name, m.Sensitive, got)
				}
			}
		}
		// Its own rule gives it the mail, and never a say in what agents send.
		a := domain.Access{Policy: domain.Policy{Rules: []domain.Rule{{Principals: self, Grants: grants(exact)}}}, Directory: domain.Directory{Principals: map[domain.Member]bool{member: true}}}
		if got, want := a.Rights(dev, &domain.Mailbox{ID: "mbx_1", Class: domain.MailboxHuman, Sensitive: true}), (domain.Rights{Read: true, SeeDraft: true, Draft: true, Send: true, Lookup: true}); got != want {
			t.Errorf("%+v, want %+v", got, want)
		}
	})

	for name, private := range map[string]bool{"granted": false, "granted, sensitive": true} {
		t.Run(name, func(t *testing.T) {
			reads := read
			if private {
				reads = sensitive
			}
			each(t, func(f *fort) {
				ctx := f.Context()
				var err error
				f.box, err = f.CreateMailbox(ctx, domain.Mailbox{Name: "Ann", Class: domain.MailboxHuman, Sensitive: private, Addresses: []string{"ann@example.com"}})
				f.ok(err)
				f.sender, err = f.CreateSender(ctx, domain.SenderIdentity{DomainID: f.domain.ID, Address: "ann@example.com", MailboxID: f.box.ID, Enabled: true})
				f.ok(err)
				f.access.allow(ann, f.box.ID, reads, draft, send, approve, decide)
				f.ok(f.in.Receive(ctx, f.conn.ID, inbound("ann@example.com")))
				look := func() (int, error) {
					found, _, err := f.mail.Deliveries(ctx, dev, domain.DeliveryFilter{MailboxID: f.box.ID}, "", app.PageRequest{})
					return len(found), err
				}

				// Without a grant there is no such mailbox, and nobody can let the agent send.
				_, err = look()
				f.fails(err, domain.ErrNotFound)
				_, err = f.mail.CreateDraft(ctx, dev, f.box.ID, domain.DraftContent{SenderIdentityID: f.sender.ID})
				f.fails(err, domain.ErrNotFound)
				_, err = f.sending().Create(ctx, ann, f.authorization(anyone, unlimited))
				f.fails(err, domain.ErrInvalid)
				if private { // an ordinary right to read isn't enough
					f.access.allow(dev, f.box.ID, read)
					_, err = look()
					f.fails(err, domain.ErrNotFound)
				}

				f.access.allow(dev, f.box.ID, reads, draft)
				if n, err := look(); err != nil || n != 1 {
					f.Fatalf("%d deliveries, %v", n, err)
				}
				d := f.draft(dev, "kim@example.org")
				d, err = f.mail.UpdateDraft(ctx, dev, f.box.ID, d.ID, d.Revision, domain.DraftContent{SenderIdentityID: f.sender.ID, Subject: "Better plans", To: d.To})
				f.ok(err)

				// It still only drafts, until its owner says so.
				_, err = f.sendAs(dev, d, domain.SendAuthorization{ID: "asa_none", Revision: 1}, "key")
				f.fails(err, domain.ErrAuthorizationRequired)
				f.access.allow(dev, f.box.ID, send)
				_, err = f.mail.Submit(ctx, dev, f.box.ID, d.ID, app.SubmitDraft{ExpectedRevision: d.Revision, SnapshotHash: d.SnapshotHash(), Confirm: true, IdempotencyKey: "key"})
				f.fails(err, domain.ErrPermissionDenied)

				made := f.authorization(anyone, unlimited)
				made.ReplyTo = "ann@example.com"
				a, err := f.sending().Create(ctx, ann, made)
				f.ok(err)
				a, err = f.sending().Update(ctx, ann, f.box.ID, a.ID, domain.SendAuthorizationChange{ExpectedRevision: a.Revision, ReplyTo: a.ReplyTo,
					Recipients: domain.SendRecipients{Mode: domain.SendToAllowlist, Allowed: []string{"kim@example.org"}}, Limits: unlimited})
				f.ok(err)
				if all, _, err := f.sending().List(ctx, ann, f.box.ID, "", app.PageRequest{}); err != nil || len(all) != 1 {
					f.Errorf("%v, %v", all, err)
				}
				s, err := f.sendAs(dev, d, a, "key")
				f.ok(err)
				f.dispatch(s.ID, domain.SubmissionAccepted, 1)
				if u, _, err := f.sending().Usage(ctx, ann, f.box.ID, a.ID); err != nil || u.Day != 1 {
					f.Errorf("%+v, %v", u, err)
				}

				// A suspended agent is out at once, and so is one whose grant is gone. What is
				// queued isn't sent.
				next := func(key string) domain.Submission {
					f.Helper()
					d, err := f.mail.CreateDraft(ctx, dev, f.box.ID, domain.DraftContent{SenderIdentityID: f.sender.ID, Subject: key, To: []domain.EmailAddress{{Address: "kim@example.org"}}})
					f.ok(err)
					s, err := f.sendAs(dev, d, a, key)
					f.ok(err)
					return s
				}
				d = f.draft(dev, "kim@example.org")
				one := next("one")
				f.access.suspend(true)
				_, err = look()
				f.fails(err, domain.ErrNotFound)
				_, err = f.sendAs(dev, d, a, "late")
				f.fails(err, domain.ErrNotFound)
				f.dispatch(one.ID, domain.SubmissionRevoked, 1)
				f.access.suspend(false)
				two := next("two")
				f.access.revoke(dev, reads)
				_, err = look()
				f.fails(err, domain.ErrNotFound)
				f.dispatch(two.ID, domain.SubmissionRevoked, 1)

				// Its owner can end the rule all the same.
				f.revokeSending(a)
				f.access.allow(dev, f.box.ID, reads)
				_, err = f.sendAs(dev, d, a, "later")
				f.fails(err, domain.ErrAuthorizationRequired)
			})
		})
	}
}
