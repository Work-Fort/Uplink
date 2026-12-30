// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// uploadGrace is how long an upload that began in time may take.
const uploadGrace = time.Hour

// expect names an object that may be written. Its size isn't known.
func (q querier) expect(ctx context.Context, key string, notBefore time.Time) error {
	return q.exec(ctx, `INSERT INTO garbage (object_key, object_version, size_bytes, not_before) VALUES (?, '', NULL, ?)`, key, ms(notBefore))
}

// discard makes an object garbage unless something still refers to it.
func (q querier) discard(ctx context.Context, key, version string, size int64) error {
	n, err := q.count(ctx, `SELECT 1 FROM attachments WHERE object_key = ? AND NOT removed`, key)
	if err != nil || n > 0 || key == "" {
		return err
	}
	return q.exec(ctx, `INSERT INTO garbage (object_key, object_version, size_bytes, not_before) VALUES (?, ?, ?, ?) ON CONFLICT (object_key) DO NOTHING`, key, version, size, ms(now()))
}

func (q querier) removeFile(ctx context.Context, a domain.Attachment) error {
	if err := q.exec(ctx, `DELETE FROM attachments WHERE id = ?`, a.ID); err != nil {
		return err
	}
	return q.discard(ctx, a.ObjectKey, a.ObjectVersion, a.SizeBytes)
}

// ExpectObject implements domain.GarbageStore.
func (s *Store) ExpectObject(ctx context.Context, key string, notBefore time.Time) error {
	return s.tx(ctx, func(q querier) error { return q.expect(ctx, key, notBefore) })
}

// Garbage implements domain.GarbageStore.
func (s *Store) Garbage(ctx context.Context, t time.Time, limit int) ([]domain.Garbage, error) {
	return all(ctx, s.reader(), func(scan scan) (g domain.Garbage, err error) {
		err = scan(&g.ObjectKey, &g.ObjectVersion)
		return g, err
	}, `SELECT object_key, object_version FROM garbage WHERE not_before <= ? ORDER BY not_before, object_key LIMIT ?`, ms(t), limit)
}

// Collected implements domain.GarbageStore.
func (s *Store) Collected(ctx context.Context, key string) error {
	return s.tx(ctx, func(q querier) error { return q.exec(ctx, `DELETE FROM garbage WHERE object_key = ?`, key) })
}

// Expire implements domain.GarbageStore.
func (s *Store) Expire(ctx context.Context, t, eventsBefore time.Time) error {
	const intents, items, events = `finalized_revision = 0 AND expires_at <= ?`, `retention_expires_at <= ?`, `occurred_at < ?`
	n, err := s.reader().count(ctx, `SELECT 1 FROM upload_intents WHERE `+intents+` UNION ALL SELECT 1 FROM quarantine WHERE `+items+` UNION ALL SELECT 1 FROM events WHERE `+events,
		ms(t), ms(t), ms(eventsBefore))
	if err != nil || n == 0 {
		return err
	}
	return s.tx(ctx, func(q querier) error {
		// Their uploads are in the garbage already.
		if err := q.exec(ctx, `DELETE FROM upload_intents WHERE `+intents, ms(t)); err != nil {
			return err
		}
		expired, err := all(ctx, q, scanQuarantined, quarantineQuery+`WHERE `+items, ms(t))
		if err != nil {
			return err
		}
		for _, i := range expired {
			if err := q.unquarantine(ctx, i.ID, i.Revision); err != nil {
				return err
			}
		}
		if err := q.exec(ctx, `INSERT INTO event_floors (mailbox_id, sequence) SELECT mailbox_id, MAX(sequence) FROM events WHERE `+events+` GROUP BY mailbox_id
			ON CONFLICT (mailbox_id) DO UPDATE SET sequence = excluded.sequence`, ms(eventsBefore)); err != nil {
			return err
		}
		return q.exec(ctx, `DELETE FROM events WHERE `+events, ms(eventsBefore))
	})
}

// StoredObjects implements domain.StorageStore. Rows of one object follow each
// other, so only one is in memory at a time.
func (s *Store) StoredObjects(ctx context.Context, each func(domain.StoredBytes)) (err error) {
	rows, err := s.read.QueryContext(ctx, `
		SELECT DISTINCT 'message ' || c.id AS object, c.size_bytes AS bytes, 'mailbox' AS kind, d.mailbox_id AS bucket FROM message_contents c JOIN deliveries d ON d.content_id = c.id
		UNION SELECT 'file ' || a.object_key || ' ' || a.object_version, a.size_bytes, 'mailbox', d.mailbox_id FROM attachments a JOIN deliveries d ON d.id = a.owner_id WHERE NOT a.removed
		UNION SELECT 'file ' || a.object_key || ' ' || a.object_version, a.size_bytes, 'mailbox', d.mailbox_id FROM attachments a JOIN drafts d ON d.id = a.owner_id WHERE NOT a.removed
		UNION SELECT 'quarantined ' || id, stored_bytes, 'quarantine', 'quarantine' FROM quarantine
		ORDER BY object`)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var current domain.StoredBytes
	last := ""
	for rows.Next() {
		var object string
		var size int64
		var ref domain.BucketRef
		if err := rows.Scan(&object, &size, &ref.Kind, &ref.ID); err != nil {
			return err
		}
		if object != last {
			if last != "" {
				each(current)
			}
			last, current = strings.Clone(object), domain.StoredBytes{Bytes: size}
		}
		current.Buckets = append(current.Buckets, ref)
	}
	if last != "" {
		each(current)
	}
	return rows.Err()
}

// PendingGarbage implements domain.StorageStore.
func (s *Store) PendingGarbage(ctx context.Context, t time.Time) (*int64, error) {
	sizes, err := all(ctx, s.reader(), func(scan scan) (n sql.NullInt64, err error) {
		err = scan(&n)
		return n, err
	}, `SELECT size_bytes FROM garbage WHERE not_before <= ?`, ms(t))
	if err != nil {
		return nil, err
	}
	var total int64
	for _, n := range sizes {
		if !n.Valid || total > total+n.Int64 {
			return nil, nil
		}
		total += n.Int64
	}
	return &total, nil
}
