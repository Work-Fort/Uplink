// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// SaveWebhook implements domain.WebhookStore.
func (s *Store) SaveWebhook(ctx context.Context, e domain.StoredWebhook) (repeat bool, err error) {
	err = s.tx(ctx, func(q querier) error {
		n, err := q.count(ctx, `SELECT 1 FROM webhook_events WHERE connection_id = ? AND event_id = ?`, e.ConnectionID, e.ID)
		if repeat = n > 0; err != nil || repeat {
			return err
		}
		if e.Once.KeyFingerprint != "" {
			n, err := q.count(ctx, `SELECT 1 FROM webhook_tokens WHERE key_fingerprint = ? AND token = ?`, e.Once.KeyFingerprint, e.Once.Token)
			if repeat = n > 0; err != nil || repeat {
				return err
			}
			if err := q.exec(ctx, `INSERT INTO webhook_tokens (key_fingerprint, token, claimed_at) VALUES (?, ?, ?)`, e.Once.KeyFingerprint, e.Once.Token, ms(e.ReceivedAt)); err != nil {
				return err
			}
		}
		done, payload := e.Kind == domain.WebhookOther, string(e.Payload)
		if done {
			payload = ""
		}
		return q.exec(ctx, `INSERT INTO webhook_events (connection_id, event_id, kind, payload, received_at, attempts, not_before, leased_until, done) VALUES (?, ?, ?, ?, ?, 0, ?, 0, ?)`,
			e.ConnectionID, e.ID, e.Kind, payload, ms(e.ReceivedAt), ms(e.ReceivedAt), done)
	})
	return repeat, err
}

// ClaimWebhooks implements domain.WebhookStore.
func (s *Store) ClaimWebhooks(ctx context.Context, t, until time.Time, limit int) (out []domain.StoredWebhook, err error) {
	const due = `FROM webhook_events WHERE done = ? AND not_before <= ? AND leased_until <= ?`
	// Most of the time there is nothing, and then nobody has to wait for a lock.
	if n, err := s.reader().count(ctx, `SELECT 1 `+due, false, ms(t), ms(t)); err != nil || n == 0 {
		return nil, err
	}
	err = s.tx(ctx, func(q querier) error {
		out, err = all(ctx, q, func(scan scan) (e domain.StoredWebhook, err error) {
			var received int64
			var payload string
			err = scan(&e.ConnectionID, &e.ID, &e.Kind, &payload, &received, &e.Attempts)
			e.Payload, e.ReceivedAt = []byte(payload), at(received)
			e.Attempts++
			return e, err
		}, `SELECT connection_id, event_id, kind, payload, received_at, attempts `+due+` ORDER BY not_before, event_id LIMIT ?`, false, ms(t), ms(t), limit)
		if err != nil {
			return err
		}
		for _, e := range out {
			if err := q.execOne(ctx, `UPDATE webhook_events SET attempts = ?, leased_until = ? WHERE connection_id = ? AND event_id = ?`,
				e.Attempts, ms(until), e.ConnectionID, e.ID); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// RetryWebhook implements domain.WebhookStore.
func (s *Store) RetryWebhook(ctx context.Context, connectionID, eventID string, notBefore time.Time) error {
	return s.tx(ctx, func(q querier) error {
		return q.execOne(ctx, `UPDATE webhook_events SET not_before = ?, leased_until = 0 WHERE connection_id = ? AND event_id = ?`, ms(notBefore), connectionID, eventID)
	})
}

// FinishWebhook implements domain.WebhookStore.
func (s *Store) FinishWebhook(ctx context.Context, connectionID, eventID string) error {
	return s.tx(ctx, func(q querier) error {
		return q.execOne(ctx, `UPDATE webhook_events SET done = ?, payload = '', leased_until = 0 WHERE connection_id = ? AND event_id = ?`, true, connectionID, eventID)
	})
}

// ConfirmEvent implements domain.WebhookStore.
func (s *Store) ConfirmEvent(ctx context.Context, connectionID, eventID string, t time.Time) error {
	return s.tx(ctx, func(q querier) error {
		return q.exec(ctx, `INSERT INTO confirmed_events (connection_id, event_id, confirmed_at) VALUES (?, ?, ?) ON CONFLICT (connection_id, event_id) DO NOTHING`, connectionID, eventID, ms(t))
	})
}

// EventConfirmed implements domain.WebhookStore.
func (s *Store) EventConfirmed(ctx context.Context, connectionID, eventID string) (bool, error) {
	n, err := s.reader().count(ctx, `SELECT 1 FROM confirmed_events WHERE connection_id = ? AND event_id = ?`, connectionID, eventID)
	return n > 0, err
}
