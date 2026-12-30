// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// bindings names the import of the connection, or hashes which domains receive through
// it, and at which revision of their binding. Positions of one say nothing in another.
func (q querier) bindings(ctx context.Context, connectionID string) (string, error) {
	if last, err := q.lastImport(ctx, connectionID); err != nil {
		return "", err
	} else if last != nil && last.State == domain.ImportActive {
		return importKey(last), nil
	}
	bound, err := all(ctx, q, func(scan scan) (string, error) {
		var id string
		var revision int64
		err := scan(&id, &revision)
		return fmt.Sprintf("%s %d\n", id, revision), err
	}, `SELECT id, in_revision FROM domains WHERE in_connection_id = ? ORDER BY id`, connectionID)
	sum := sha256.Sum256([]byte(strings.Join(bound, "")))
	return hex.EncodeToString(sum[:]), err
}

// ClaimPull implements domain.PullStore.
func (s *Store) ClaimPull(ctx context.Context, kinds []domain.AdapterKind, t, until time.Time) (l domain.PullLease, err error) {
	if len(kinds) == 0 {
		return l, domain.ErrNotFound
	}
	due := `FROM provider_connections c LEFT JOIN pull_leases p ON p.connection_id = c.id
		WHERE c.enabled AND c.adapter IN (?` + strings.Repeat(", ?", len(kinds)-1) + `) AND COALESCE(p.not_before, 0) <= ? AND COALESCE(p.leased_until, 0) <= ?
		AND (EXISTS (SELECT 1 FROM domains d WHERE d.in_connection_id = c.id)
			OR EXISTS (SELECT 1 FROM inbox_import_bindings i WHERE i.connection_id = c.id AND i.state = 'ACTIVE'))`
	var args []any
	for _, k := range kinds {
		args = append(args, k)
	}
	args = append(args, ms(t), ms(t))
	// Most of the time there is nothing, and then nobody has to wait for a lock.
	if n, err := s.reader().count(ctx, `SELECT 1 `+due, args...); err != nil || n == 0 {
		return l, errors.Join(err, domain.ErrNotFound)
	}
	return l, s.tx(ctx, func(q querier) error {
		l.Connection, err = scanConnection(q.row(ctx, `SELECT `+connectionColumns+` `+due+` ORDER BY COALESCE(p.not_before, 0), c.id LIMIT 1`, args...).Scan)
		if err != nil {
			return err
		}
		if l.Bindings, err = q.bindings(ctx, l.Connection.ID); err != nil {
			return err
		}
		if last, err := q.lastImport(ctx, l.Connection.ID); err != nil {
			return err
		} else if last != nil && last.State == domain.ImportActive {
			l.Import = last
		}
		l.Token = rand.Text()
		return q.row(ctx, `INSERT INTO pull_leases (connection_id, token, attempts, not_before, leased_until) VALUES (?, ?, 1, 0, ?)
			ON CONFLICT (connection_id) DO UPDATE SET token = excluded.token, attempts = pull_leases.attempts + 1, leased_until = excluded.leased_until
			RETURNING attempts`, l.Connection.ID, l.Token, ms(until)).Scan(&l.Attempts)
	})
}

// Checkpoint implements domain.PullStore.
func (s *Store) Checkpoint(ctx context.Context, l domain.PullLease, p domain.PullScope) (checkpoint string, found bool, err error) {
	err = s.reader().row(ctx, `SELECT checkpoint FROM pull_checkpoints WHERE connection_id = ? AND account_fingerprint = ? AND binding_revision = ? AND protocol = ? AND folder = ? AND uidvalidity_epoch = ?`,
		l.Connection.ID, p.AccountFingerprint, l.Bindings, p.Protocol, p.Folder, p.Epoch).Scan(&checkpoint)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return checkpoint, err == nil, err
}

// SaveCheckpoint implements domain.PullStore.
func (s *Store) SaveCheckpoint(ctx context.Context, l domain.PullLease, p domain.PullScope, checkpoint string) error {
	return s.tx(ctx, func(q querier) error {
		held, err := q.count(ctx, `SELECT 1 FROM pull_leases WHERE connection_id = ? AND token = ?`, l.Connection.ID, l.Token)
		if err != nil {
			return err
		}
		bindings, err := q.bindings(ctx, l.Connection.ID)
		if err != nil {
			return err
		}
		if held == 0 || bindings != l.Bindings {
			return domain.ErrStateConflict
		}
		if l.Import != nil {
			if err := q.importHeld(ctx, l); err != nil {
				return err
			}
			if !l.Import.Source.Reads(p) {
				return domain.ErrStateConflict
			}
		}
		return q.savePosition(ctx, l.Connection.ID, l.Bindings, domain.InboxPosition{Scope: p, Checkpoint: checkpoint})
	})
}

// savePosition stores the only position that a connection has.
func (q querier) savePosition(ctx context.Context, connectionID, bindings string, p domain.InboxPosition) error {
	if err := q.exec(ctx, `DELETE FROM pull_checkpoints WHERE connection_id = ?`, connectionID); err != nil {
		return err
	}
	return q.exec(ctx, `INSERT INTO pull_checkpoints (connection_id, account_fingerprint, binding_revision, protocol, folder, uidvalidity_epoch, checkpoint, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		connectionID, p.Scope.AccountFingerprint, bindings, p.Scope.Protocol, p.Scope.Folder, p.Scope.Epoch, p.Checkpoint, ms(now()))
}

// PullStarted implements domain.PullStore.
func (s *Store) PullStarted(ctx context.Context, l domain.PullLease) (bool, error) {
	n, err := s.reader().count(ctx, `SELECT 1 FROM pull_checkpoints WHERE connection_id = ? AND binding_revision = ?`, l.Connection.ID, l.Bindings)
	return n > 0, err
}

// ReleasePull implements domain.PullStore. Without the lease it does nothing.
func (s *Store) ReleasePull(ctx context.Context, l domain.PullLease, worked bool, notBefore time.Time) error {
	attempts := l.Attempts
	if worked {
		attempts = 0
	}
	return s.tx(ctx, func(q querier) error {
		return q.exec(ctx, `UPDATE pull_leases SET token = '', attempts = ?, not_before = ?, leased_until = 0 WHERE connection_id = ? AND token = ?`,
			attempts, ms(notBefore), l.Connection.ID, l.Token)
	})
}
