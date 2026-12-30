// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
)

var (
	anyone    = domain.SendRecipients{Mode: domain.SendToAny}
	unlimited = domain.SendLimits{Mode: domain.SendUnlimited}
)

func (f *fort) sending() *app.SendAuthorizations {
	return app.NewSendAuthorizations(app.SendAuthorizationStores{Mailboxes: f.Store, Authorizations: f.Store}, f.auth, app.NewPager([]byte("synthetic"), f.now), f.now)
}

func (f *fort) authorization(to domain.SendRecipients, limits domain.SendLimits) domain.SendAuthorization {
	return domain.SendAuthorization{MailboxID: f.box.ID, AgentID: dev.ID, SenderIdentityID: f.sender.ID, ReplyTo: "team@example.com", Recipients: to, Limits: limits}
}

// authorized lets the agent send, as ann decides it.
func (f *fort) authorized(to domain.SendRecipients, limits domain.SendLimits) domain.SendAuthorization {
	f.Helper()
	f.access.allow(ann, f.box.ID, domain.PermMailboxAuthorize)
	a, err := f.sending().Create(f.Context(), ann, f.authorization(to, limits))
	f.ok(err)
	return a
}

func (f *fort) revokeSending(a domain.SendAuthorization) {
	f.Helper()
	_, err := f.sending().Revoke(f.Context(), ann, f.box.ID, a.ID, a.Revision)
	f.ok(err)
}

func (f *fort) sendAs(by domain.Caller, d domain.Draft, a domain.SendAuthorization, key string) (domain.Submission, error) {
	return f.mail.SubmitAuthorized(f.Context(), by, f.box.ID, d.ID, domain.AuthorizedSubmit{Revision: d.Revision, SnapshotHash: d.SnapshotHash(),
		AuthorizationID: a.ID, AuthorizationRevision: a.Revision, IdempotencyKey: key})
}

func (f *fort) agentSends(a domain.SendAuthorization, to ...string) domain.Submission {
	f.Helper()
	s, err := f.sendAs(dev, f.draft(dev, to...), a, "key")
	f.ok(err)
	return s
}

func (f *fort) used(a domain.SendAuthorization, want int64) {
	f.Helper()
	u, err := f.SendAuthorizationUsage(f.Context(), a.ID, f.now())
	f.ok(err)
	if u.Day != want {
		f.Errorf("%d used, want %d", u.Day, want)
	}
}

func TestAgentsOnlyDraftByDefault(t *testing.T) {
	each(t, func(f *fort) {
		d := f.draft(dev, "kim@example.org")
		_, err := f.sendAs(dev, d, domain.SendAuthorization{ID: "asa_none", Revision: 1}, "key")
		if err == nil {
			t.Error("an agent sent without an authorization")
		}
		// Nobody but a person with the permission can change that.
		all := f.authorization(anyone, unlimited)
		for _, by := range []domain.Caller{dev, ann} {
			_, err = f.sending().Create(f.Context(), by, all)
			f.fails(err, domain.ErrPermissionDenied)
		}
		f.access.allow(dev, f.box.ID, domain.PermMailboxAuthorize, domain.PermMailboxSend)
		_, err = f.sending().Create(f.Context(), dev, all)
		f.fails(err, domain.ErrPermissionDenied)

		a := f.authorized(anyone, unlimited)
		_, err = f.sendAs(ann, d, a, "key")
		if err == nil {
			t.Error("a person sent as an agent")
		}
		s, err := f.sendAs(dev, d, a, "key")
		f.ok(err)
		if s.ApprovedBy != nil || s.Authorization == nil || s.Authorization.AuthorizationID != a.ID || s.Authorization.AuthorizedBy != ann.Actor() {
			t.Errorf("%+v", s)
		}
		again, err := f.sendAs(dev, d, a, "key")
		f.ok(err)
		if again.ID != s.ID {
			t.Error("a repeat made another submission")
		}
		f.used(a, 2)
		// It lasts when who gave it may do so no longer.
		f.access.revoke(ann, domain.PermMailboxAuthorize)
		f.dispatch(s.ID, domain.SubmissionAccepted, 1)
	})
}

func TestAuthorizationIsOfOneMailbox(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(anyone, unlimited)
		other, err := f.CreateMailbox(f.Context(), domain.Mailbox{Name: "Other", Class: domain.MailboxAgent, AssignedAgentID: dev.ID, Addresses: []string{"other@example.com"}})
		f.ok(err)
		from, err := f.CreateSender(f.Context(), domain.SenderIdentity{DomainID: f.domain.ID, Address: "other@example.com", MailboxID: other.ID, Enabled: true})
		f.ok(err)
		f.access.allow(dev, other.ID, domain.PermMailboxRead, domain.PermMailboxDraft)
		d, err := f.mail.CreateDraft(f.Context(), dev, other.ID, domain.DraftContent{SenderIdentityID: from.ID, Subject: "Plans", BodyText: "Hello", To: []domain.EmailAddress{{Address: "kim@example.org"}}})
		f.ok(err)
		_, err = f.mail.SubmitAuthorized(f.Context(), dev, other.ID, d.ID, domain.AuthorizedSubmit{Revision: d.Revision, SnapshotHash: d.SnapshotHash(),
			AuthorizationID: a.ID, AuthorizationRevision: a.Revision, IdempotencyKey: "key"})
		if err == nil {
			t.Error("the authorization of one mailbox was good for another")
		}
		_, err = f.sending().Get(f.Context(), ann, other.ID, a.ID)
		f.fails(err, domain.ErrNotFound)
		human := f.mailbox("Human", "human@example.com")
		f.access.allow(ann, human.ID, domain.PermMailboxRead, domain.PermMailboxAuthorize)
		b := f.authorization(anyone, unlimited)
		b.MailboxID = human.ID
		if _, err = f.sending().Create(f.Context(), ann, b); err == nil {
			t.Error("an agent may send from a person's mailbox")
		}
	})
}

func TestWhoSeesAuthorizations(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(anyone, unlimited)
		list := func(by domain.Caller, state domain.AuthorizationState) int {
			t.Helper()
			all, _, err := f.sending().List(f.Context(), by, f.box.ID, state, app.PageRequest{})
			f.ok(err)
			return len(all)
		}
		if list(ann, "") != 1 || list(dev, "") != 1 {
			t.Error("it isn't listed")
		}
		f.revokeSending(a)
		if list(ann, "") != 1 || list(ann, domain.AuthorizationActive) != 0 || list(dev, "") != 0 || list(dev, domain.AuthorizationRevoked) != 0 {
			t.Error("a revoked one is only for people")
		}
		_, err := f.sending().Get(f.Context(), dev, f.box.ID, a.ID)
		f.fails(err, domain.ErrNotFound)
		_, err = f.sending().Get(f.Context(), ben, f.box.ID, a.ID)
		f.fails(err, domain.ErrNotFound)
	})
}

func TestAllowlistIsExact(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(domain.SendRecipients{Mode: domain.SendToAllowlist, Allowed: []string{"kim@example.org", "hidden@example.org"}}, unlimited)
		for _, to := range []string{"lee@example.org", "kim+news@example.org", "kim@mail.example.org"} {
			_, err := f.sendAs(dev, f.draft(dev, "kim@example.org", to), a, to)
			f.fails(err, domain.ErrOutsideAuthorization)
		}
		f.agentSends(a, "Kim@Example.org") // and hidden@example.org in Bcc
	})
}

func TestConcurrentAuthorizedSends(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(anyone, domain.SendLimits{Mode: domain.SendLimited, Hourly: ptr(int64(5))})
		var drafts []domain.Draft
		for range 6 {
			drafts = append(drafts, f.draft(dev, "kim@example.org")) // for two with Bcc
		}
		var wg sync.WaitGroup
		errs := make([]error, len(drafts))
		for i, d := range drafts {
			wg.Go(func() { _, errs[i] = f.sendAs(dev, d, a, fmt.Sprint("key", i)) })
		}
		wg.Wait()
		sent := 0
		for _, err := range errs {
			if err == nil {
				sent++
			}
		}
		if sent != 2 {
			t.Errorf("%d were sent: %v", sent, errs)
		}
		f.used(a, 4)
	})
}

func TestNoLimitHasNoCeiling(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(anyone, domain.SendLimits{Mode: domain.SendLimited, Daily: ptr(int64(math.MaxInt64))})
		f.agentSends(a, "kim@example.org")
		f.used(a, 2)
	})
}

func TestRevokedBeforeTheProviderWasAsked(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(anyone, unlimited)
		s := f.agentSends(a, "kim@example.org")
		// Without the directory it waits, for as long as it takes.
		f.access.setStale(true)
		f.dispatch(s.ID, domain.SubmissionQueued, 0)
		f.later(72 * time.Hour)
		f.dispatch(s.ID, domain.SubmissionQueued, 0)
		f.access.setStale(false)
		f.revokeSending(a)
		f.later(2 * time.Hour)
		s = f.dispatch(s.ID, domain.SubmissionRevoked, 0)
		if s.FailureReason != domain.FailureUnauthorized {
			t.Errorf("%+v", s)
		}
		f.later(-74 * time.Hour)
		f.used(a, 0)
	})
}

func TestChangedAuthorizationEndsWhatIsQueued(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(anyone, unlimited)
		s := f.agentSends(a, "kim@example.org")
		_, err := f.sending().Update(f.Context(), ann, f.box.ID, a.ID, domain.SendAuthorizationChange{ExpectedRevision: a.Revision,
			ReplyTo: a.ReplyTo, Recipients: domain.SendRecipients{Mode: domain.SendToAllowlist, Allowed: []string{"kim@example.org", "hidden@example.org"}}, Limits: unlimited})
		f.ok(err)
		if s = f.dispatch(s.ID, domain.SubmissionRevoked, 0); s.FailureReason != domain.FailureUnauthorized {
			t.Errorf("%+v", s)
		}
	})
}

// The provider may have it, so nothing is sent again, whatever happens to the
// authorization. An event tells how it ended, also without a fresh directory.
func TestUnknownOutcomeIsOnlyReadBack(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(anyone, unlimited)
		s := f.agentSends(a, "kim@example.org")
		f.out.answer = func(int, domain.Account, domain.OutgoingMessage) (domain.SubmitResult, error) {
			return domain.SubmitResult{}, context.DeadlineExceeded
		}
		f.dispatch(s.ID, domain.SubmissionReconciling, 1)
		f.later(time.Hour)
		f.dispatch(s.ID, domain.SubmissionReconciling, 1) // still authorized
		f.revokeSending(a)
		f.access.setStale(true)
		f.later(time.Hour)
		f.dispatch(s.ID, domain.SubmissionReconciling, 1)
		known, err := f.send.Observe(f.Context(), f.conn, domain.DeliveryEvent{ProviderMessageID: "pm_1", IdempotencyKey: s.ID, State: domain.RecipientDelivered,
			Recipients: []string{"kim@example.org", "hidden@example.org"}, AcceptedAt: f.now()})
		f.ok(err)
		f.later(time.Hour)
		f.ok(f.send.Once(f.Context()))
		s = f.submission(s.ID)
		if !known || s.State == domain.SubmissionReconciling || s.State == domain.SubmissionRevoked || s.FailureReason != "" || len(f.out.calls) != 1 {
			t.Errorf("%v %+v after %d calls", known, s, len(f.out.calls))
		}
		f.later(-3 * time.Hour)
		f.used(a, 2)
	})
}

// It asked once, so it is no submission that was never attempted.
func TestRevokedWhileThrottled(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(anyone, unlimited)
		s := f.agentSends(a, "kim@example.org")
		f.out.answer = func(int, domain.Account, domain.OutgoingMessage) (domain.SubmitResult, error) {
			return domain.SubmitResult{}, &domain.ThrottledError{Until: f.now().Add(time.Minute)}
		}
		f.dispatch(s.ID, domain.SubmissionQueued, 1)
		f.revokeSending(a)
		f.later(time.Hour)
		if s = f.dispatch(s.ID, domain.SubmissionFailedPermanent, 1); s.FailureReason != domain.FailureUnauthorized {
			t.Errorf("%+v", s)
		}
		f.later(-time.Hour)
		f.used(a, 2)
	})
}

// Whichever comes first, a send never begins after the revocation has.
func TestRevokeAgainstDispatch(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(anyone, unlimited)
		s := f.agentSends(a, "kim@example.org")
		var wg sync.WaitGroup
		var revoke, send error
		wg.Go(func() { _, revoke = f.sending().Revoke(f.Context(), ann, f.box.ID, a.ID, a.Revision) })
		wg.Go(func() { send = f.send.Once(f.Context()) })
		wg.Wait()
		f.ok(errors.Join(revoke, send))
		s = f.submission(s.ID)
		if revoked := s.State == domain.SubmissionRevoked; revoked != (len(f.out.calls) == 0) || !revoked && s.State != domain.SubmissionAccepted {
			t.Errorf("%s after %d calls", s.State, len(f.out.calls))
		}
	})
}

// Whoever wrote the mail that a reply answers has no say in where it may go.
func TestRepliesAndForwardsNeedTheAllowlistToo(t *testing.T) {
	each(t, func(f *fort) {
		a := f.authorized(domain.SendRecipients{Mode: domain.SendToAllowlist, Allowed: []string{"kim@example.org"}}, unlimited)
		f.ok(f.in.Receive(f.Context(), f.conn.ID, inbound("team@example.com")))
		found, _, err := f.mail.Deliveries(f.Context(), dev, domain.DeliveryFilter{MailboxID: f.box.ID}, "", app.PageRequest{})
		f.ok(err)
		for i, to := range []string{"stranger@example.net", "kim@example.org"} {
			d, err := f.mail.CreateDraft(f.Context(), dev, f.box.ID, domain.DraftContent{SenderIdentityID: f.sender.ID, Subject: "Re", BodyText: "Hello",
				InReplyTo: found[0].ID, To: []domain.EmailAddress{{Address: to}}})
			f.ok(err)
			if _, err = f.sendAs(dev, d, a, strings.Repeat("k", i+1)); (err == nil) != (i == 1) {
				t.Errorf("%s: %v", to, err)
			}
		}
	})
}
