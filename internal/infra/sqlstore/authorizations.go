// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const authorizationQuery = `SELECT id, mailbox_id, agent_id, sender_identity_id, reply_to_address, recipient_mode, allowed_addresses, limit_mode, hourly_limit, daily_limit, message_limit,
	state, revision, authorized_kind, authorized_id, authorized_issuer, revoked_kind, revoked_id, revoked_issuer, created_at, updated_at, revoked_at FROM agent_send_authorizations `

func scanAuthorization(scan scan) (a domain.SendAuthorization, err error) {
	var allowed string
	var created, updated, revoked int64
	if err := scan(&a.ID, &a.MailboxID, &a.AgentID, &a.SenderIdentityID, &a.ReplyTo, &a.Recipients.Mode, &allowed, &a.Limits.Mode, &a.Limits.Hourly, &a.Limits.Daily, &a.Limits.MaxPerMessage,
		&a.State, &a.Revision, &a.AuthorizedBy.Kind, &a.AuthorizedBy.ID, &a.AuthorizedBy.Issuer, &a.RevokedBy.Kind, &a.RevokedBy.ID, &a.RevokedBy.Issuer, &created, &updated, &revoked); err != nil {
		return a, notFound(err)
	}
	a.CreatedAt, a.UpdatedAt, a.RevokedAt = at(created), at(updated), at(revoked)
	return a, json.Unmarshal([]byte(allowed), &a.Recipients.Allowed)
}

func (q querier) authorization(ctx context.Context, id string) (domain.SendAuthorization, error) {
	return scanAuthorization(q.row(ctx, authorizationQuery+`WHERE id = ?`, id).Scan)
}

// sendingUnder returns an authorization with its usage, or an empty one, which
// allows nothing, when there is none.
func (q querier) sendingUnder(ctx context.Context, id string, t time.Time) (a domain.SendAuthorization, u domain.Usage, err error) {
	if id == "" {
		return a, u, nil
	}
	if a, err = q.authorization(ctx, id); errors.Is(err, domain.ErrNotFound) {
		return domain.SendAuthorization{}, u, nil
	} else if err != nil {
		return a, u, err
	}
	u, err = q.usage(ctx, authorizationOwner+id, t)
	return a, u, err
}

// CreateSendAuthorization implements domain.SendAuthorizationStore.
func (s *Store) CreateSendAuthorization(ctx context.Context, a domain.SendAuthorization, check func(domain.Mailbox, domain.SenderIdentity) error) (out domain.SendAuthorization, err error) {
	id, created := newID("asa"), ms(now())
	err = s.tx(ctx, func(q querier) error {
		m, err := q.mailbox(ctx, a.MailboxID)
		if err != nil {
			return err
		}
		sender, err := q.sender(ctx, a.SenderIdentityID)
		if errors.Is(err, domain.ErrNotFound) {
			sender = domain.SenderIdentity{}
		} else if err != nil {
			return err
		}
		if err := check(m, sender); err != nil {
			return err
		}
		if err := q.unused(ctx, "the sender has an active authorization", `SELECT 1 FROM agent_send_authorizations WHERE sender_identity_id = ? AND state = ?`,
			a.SenderIdentityID, domain.AuthorizationActive); err != nil {
			return err
		}
		if err := q.exec(ctx, `INSERT INTO agent_send_authorizations (id, mailbox_id, agent_id, sender_identity_id, reply_to_address, recipient_mode, allowed_addresses, limit_mode, hourly_limit, daily_limit, message_limit,
			state, revision, authorized_kind, authorized_id, authorized_issuer, revoked_kind, revoked_id, revoked_issuer, created_at, updated_at, revoked_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, '', '', '', ?, ?, 0)`,
			id, a.MailboxID, a.AgentID, a.SenderIdentityID, a.ReplyTo, a.Recipients.Mode, toJSON(a.Recipients.Allowed), a.Limits.Mode, a.Limits.Hourly, a.Limits.Daily, a.Limits.MaxPerMessage,
			domain.AuthorizationActive, a.AuthorizedBy.Kind, a.AuthorizedBy.ID, a.AuthorizedBy.Issuer, created, created); err != nil {
			return err
		}
		out, err = q.authorization(ctx, id)
		return err
	})
	return out, err
}

func (q querier) authorizationIn(ctx context.Context, mailboxID, id string) (domain.SendAuthorization, error) {
	a, err := q.authorization(ctx, id)
	if err == nil && a.MailboxID != mailboxID {
		return domain.SendAuthorization{}, domain.ErrNotFound
	}
	return a, err
}

// SendAuthorization implements domain.SendAuthorizationStore.
func (s *Store) SendAuthorization(ctx context.Context, mailboxID, id string) (domain.SendAuthorization, error) {
	return s.reader().authorizationIn(ctx, mailboxID, id)
}

// SendAuthorizations implements domain.SendAuthorizationStore.
func (s *Store) SendAuthorizations(ctx context.Context, f domain.SendAuthorizationFilter, p domain.Page) ([]domain.SendAuthorization, error) {
	where, args := `WHERE mailbox_id = ?`, []any{f.MailboxID}
	if f.State != "" {
		where, args = where+` AND state = ?`, append(args, f.State)
	}
	if f.AgentID != "" {
		where, args = where+` AND agent_id = ?`, append(args, f.AgentID)
	}
	if p.After != "" {
		where, args = where+` AND id < ?`, append(args, p.After)
	}
	return all(ctx, s.reader(), scanAuthorization, authorizationQuery+where+` ORDER BY id DESC LIMIT ?`, append(args, p.Limit)...)
}

// UpdateSendAuthorization implements domain.SendAuthorizationStore. Whom it is for
// is never written.
func (s *Store) UpdateSendAuthorization(ctx context.Context, mailboxID, id string, next func(domain.SendAuthorization) (domain.SendAuthorization, error)) (out domain.SendAuthorization, err error) {
	err = s.tx(ctx, func(q querier) error {
		before, err := q.authorizationIn(ctx, mailboxID, id)
		if err != nil {
			return err
		}
		if out, err = next(before); err != nil || out.Revision == before.Revision {
			return err
		}
		if err := q.exec(ctx, `UPDATE agent_send_authorizations SET reply_to_address = ?, recipient_mode = ?, allowed_addresses = ?, limit_mode = ?, hourly_limit = ?, daily_limit = ?, message_limit = ?,
			state = ?, revision = ?, authorized_kind = ?, authorized_id = ?, authorized_issuer = ?, revoked_kind = ?, revoked_id = ?, revoked_issuer = ?, updated_at = ?, revoked_at = ? WHERE id = ?`,
			out.ReplyTo, out.Recipients.Mode, toJSON(out.Recipients.Allowed), out.Limits.Mode, out.Limits.Hourly, out.Limits.Daily, out.Limits.MaxPerMessage,
			out.State, out.Revision, out.AuthorizedBy.Kind, out.AuthorizedBy.ID, out.AuthorizedBy.Issuer, out.RevokedBy.Kind, out.RevokedBy.ID, out.RevokedBy.Issuer,
			ms(out.UpdatedAt), ms(out.RevokedAt), id); err != nil {
			return err
		}
		out, err = q.authorization(ctx, id)
		return err
	})
	return out, err
}

// SendAuthorizationUsage implements domain.SendAuthorizationStore.
func (s *Store) SendAuthorizationUsage(ctx context.Context, id string, t time.Time) (domain.Usage, error) {
	return s.reader().usage(ctx, authorizationOwner+id, t)
}
