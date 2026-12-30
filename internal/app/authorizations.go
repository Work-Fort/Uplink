// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// AgentAuthority also says whether an agent is active.
type AgentAuthority interface {
	Authority
	AgentActive(agentID string) bool
}

// SendAuthorizations are what people let the agents of mailboxes send without a
// review.
type SendAuthorizations struct {
	stores SendAuthorizationStores
	auth   AgentAuthority
	pages  *Pager
	now    func() time.Time
}

// SendAuthorizationStores are the stores that they need.
type SendAuthorizationStores struct {
	Mailboxes      domain.MailboxStore
	Authorizations domain.SendAuthorizationStore
}

// NewSendAuthorizations returns a SendAuthorizations.
func NewSendAuthorizations(stores SendAuthorizationStores, auth AgentAuthority, pages *Pager, now func() time.Time) *SendAuthorizations {
	return &SendAuthorizations{stores, auth, pages, now}
}

// visible says which authorizations of a mailbox the caller may see: a person who
// manages them all, and the agent its own that are ACTIVE.
func (s *SendAuthorizations) visible(ctx context.Context, by domain.Caller, mailboxID string) (f domain.SendAuthorizationFilter, manages bool, err error) {
	f.MailboxID = mailboxID
	r, err := rights(ctx, s.stores.Mailboxes, s.auth, by, mailboxID)
	switch {
	case err != nil:
		return f, false, err
	case !r.Read: // who only configures the mailbox
		return f, false, domain.ErrNotFound
	case r.Authorize && by.Kind == domain.KindUser:
		return f, true, nil
	case by.Kind == domain.KindAgent && r.Draft: // only one with grants of its own has that
		f.AgentID, f.State = by.ID, domain.AuthorizationActive
		return f, false, nil
	}
	return f, false, domain.ErrPermissionDenied
}

func (s *SendAuthorizations) manages(ctx context.Context, by domain.Caller, mailboxID string) error {
	_, manages, err := s.visible(ctx, by, mailboxID)
	if err == nil && !manages {
		err = domain.ErrPermissionDenied
	}
	return err
}

// List lists them, the newest first. state "" is every one that the caller may see.
func (s *SendAuthorizations) List(ctx context.Context, by domain.Caller, mailboxID string, state domain.AuthorizationState, r PageRequest) ([]domain.SendAuthorization, string, error) {
	f, manages, err := s.visible(ctx, by, mailboxID)
	if err != nil {
		return nil, "", err
	}
	none := !manages && state != "" && state != f.State
	if manages {
		f.State = state
	}
	return page(s.pages, s.pages.bind(by, "send-authorizations", r.Size, mailboxID, string(state)), r, func(a domain.SendAuthorization) string { return a.ID },
		func(p domain.Page) ([]domain.SendAuthorization, error) {
			if none {
				return nil, nil
			}
			return s.stores.Authorizations.SendAuthorizations(ctx, f, p)
		})
}

// Get returns one.
func (s *SendAuthorizations) Get(ctx context.Context, by domain.Caller, mailboxID, id string) (domain.SendAuthorization, error) {
	f, manages, err := s.visible(ctx, by, mailboxID)
	if err != nil {
		return domain.SendAuthorization{}, err
	}
	a, err := s.stores.Authorizations.SendAuthorization(ctx, mailboxID, id)
	if err == nil && !manages && (a.AgentID != f.AgentID || a.State != f.State) {
		return domain.SendAuthorization{}, domain.ErrNotFound
	}
	return a, err
}

// Usage returns one with what was sent under it.
func (s *SendAuthorizations) Usage(ctx context.Context, by domain.Caller, mailboxID, id string) (u domain.Usage, retryAfter time.Time, err error) {
	a, err := s.Get(ctx, by, mailboxID, id)
	if err != nil {
		return u, retryAfter, err
	}
	now := s.now()
	u, err = s.stores.Authorizations.SendAuthorizationUsage(ctx, id, now)
	return u, a.RetryAfter(u, now), err
}

// audit records who decided what. It names no address.
func audit(what string, by domain.Caller, a domain.SendAuthorization) {
	slog.Info(what, "authorization_id", a.ID, "revision", a.Revision, "mailbox_id", a.MailboxID, "agent_id", a.AgentID, "sender_identity_id", a.SenderIdentityID,
		"by", by.Principal(), "recipients", a.Recipients.Mode, "limits", a.Limits.Mode, "state", a.State)
}

// Create lets an agent of a mailbox send.
func (s *SendAuthorizations) Create(ctx context.Context, by domain.Caller, a domain.SendAuthorization) (domain.SendAuthorization, error) {
	if err := s.manages(ctx, by, a.MailboxID); err != nil {
		return a, err
	}
	if err := a.Validate(); err != nil {
		return a, err
	}
	a.AuthorizedBy = by.Actor()
	m, err := s.stores.Mailboxes.Mailbox(ctx, a.MailboxID)
	if err != nil {
		return a, err
	}
	of, _, err := s.auth.Rights(ctx, domain.Caller{Kind: domain.KindAgent, ID: a.AgentID}, &m)
	if err != nil {
		return a, err
	}
	active := s.auth.AgentActive(a.AgentID)
	a, err = s.stores.Authorizations.CreateSendAuthorization(ctx, a, func(m domain.Mailbox, from domain.SenderIdentity) error { return a.Fits(m, from, active, of.Read) })
	if err == nil {
		audit("an agent was authorized to send", by, a)
	}
	return a, err
}

// Update changes what one allows.
func (s *SendAuthorizations) Update(ctx context.Context, by domain.Caller, mailboxID, id string, c domain.SendAuthorizationChange) (domain.SendAuthorization, error) {
	if err := s.manages(ctx, by, mailboxID); err != nil {
		return domain.SendAuthorization{}, err
	}
	if err := c.Validate(); err != nil {
		return domain.SendAuthorization{}, err
	}
	a, err := s.stores.Authorizations.UpdateSendAuthorization(ctx, mailboxID, id, func(a domain.SendAuthorization) (domain.SendAuthorization, error) {
		return a.Changed(c, by.Actor(), s.now())
	})
	if err == nil && a.Revision != c.ExpectedRevision {
		audit("what an agent may send was changed", by, a)
	}
	return a, err
}

// Revoke ends one for good. What is queued under it isn't sent.
func (s *SendAuthorizations) Revoke(ctx context.Context, by domain.Caller, mailboxID, id string, expected int64) (domain.SendAuthorization, error) {
	if err := s.manages(ctx, by, mailboxID); err != nil {
		return domain.SendAuthorization{}, err
	}
	a, err := s.stores.Authorizations.UpdateSendAuthorization(ctx, mailboxID, id, func(a domain.SendAuthorization) (domain.SendAuthorization, error) {
		return a.Revoked(expected, by.Actor(), s.now())
	})
	if err == nil {
		audit("an authorization to send was revoked", by, a)
	}
	return a, err
}

// SubmitAuthorized queues a draft of the calling agent, once, under an
// authorization that a person made.
func (m *Mail) SubmitAuthorized(ctx context.Context, by domain.Caller, mailboxID, draftID string, in domain.AuthorizedSubmit) (domain.Submission, error) {
	d, r, err := m.draft(ctx, by, mailboxID, draftID)
	if err == nil {
		err = d.MaySend(by, r)
	}
	if err == nil {
		err = in.Validate()
	}
	if err != nil {
		return domain.Submission{}, err
	}
	hash := sha256.Sum256(fmt.Appendf(nil, "authorized %d %q %q %d", in.Revision, in.SnapshotHash, in.AuthorizationID, in.AuthorizationRevision))
	out, err := m.submit(ctx, domain.SubmitRequest{MailboxID: mailboxID, DraftID: draftID, By: by.Actor(), IdempotencyKey: in.IdempotencyKey,
		RequestHash: hex.EncodeToString(hash[:]), AuthorizationID: in.AuthorizationID},
		func(s domain.SubmitState) (domain.Submission, error) { return s.Authorized(by.Actor(), in) })
	if err == nil {
		slog.Info("an agent submitted a message under an authorization", "submission_id", out.ID, "mailbox_id", mailboxID, "agent_id", by.ID,
			"authorization_id", in.AuthorizationID, "revision", in.AuthorizationRevision, "recipients", len(out.Recipients))
	}
	return out, err
}
