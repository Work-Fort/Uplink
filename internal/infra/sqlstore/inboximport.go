// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const importColumns = `id, connection_id, mailbox_id, mailbox_class, state, import_mode, protocol, host, port, username, folder, account_fingerprint, revision, consent_digest,
	policy_revision, bundles_version, authorized_by_kind, authorized_by_id, authorized_by_issuer, authorized_at, revoked_by_kind, revoked_by_id, revoked_by_issuer, revoked_at,
	revocation_reason, created_at, updated_at`

func scanImport(scan scan) (b domain.InboxImport, err error) {
	var authorized, revoked, created, updated int64
	err = scan(&b.ID, &b.ConnectionID, &b.MailboxID, &b.MailboxClass, &b.State, &b.Mode, &b.Source.Protocol, &b.Source.Host, &b.Source.Port, &b.Source.Username, &b.Source.Folder,
		&b.Source.AccountFingerprint, &b.Revision, &b.ConsentDigest, &b.PolicyRevision, &b.BundlesVersion, &b.AuthorizedBy.Kind, &b.AuthorizedBy.ID, &b.AuthorizedBy.Issuer,
		&authorized, &b.RevokedBy.Kind, &b.RevokedBy.ID, &b.RevokedBy.Issuer, &revoked, &b.Reason, &created, &updated)
	b.AuthorizedAt, b.RevokedAt, b.CreatedAt, b.UpdatedAt = at(authorized), at(revoked), at(created), at(updated)
	return b, notFound(err)
}

// importKey names a binding with its revision, for the positions that belong to it.
func importKey(b *domain.InboxImport) string { return fmt.Sprintf("import %s %d", b.ID, b.Revision) }

// lastImport returns nil when the connection never had one. A new binding goes on from
// the revision of the one that it ends, so an ACTIVE one always has the highest.
func (q querier) lastImport(ctx context.Context, connectionID string) (*domain.InboxImport, error) {
	b, err := scanImport(q.row(ctx, `SELECT `+importColumns+` FROM inbox_import_bindings WHERE connection_id = ? ORDER BY revision DESC LIMIT 1`, connectionID).Scan)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return &b, nil
}

func (q querier) auditImport(ctx context.Context, action string, b *domain.InboxImport, by domain.Actor) error {
	return q.exec(ctx, `INSERT INTO inbox_import_audit (id, binding_id, connection_id, mailbox_id, action, reason, revision, actor_kind, actor_id, actor_issuer, import_mode, protocol, folder,
		account_fingerprint, consent_digest, occurred_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, newID("iia"), b.ID, b.ConnectionID, b.MailboxID, action, b.Reason, b.Revision,
		by.Kind, by.ID, by.Issuer, b.Mode, b.Source.Protocol, b.Source.Folder, b.Source.AccountFingerprint, b.ConsentDigest, ms(b.UpdatedAt))
}

// endImport revokes an ACTIVE binding.
func (q querier) endImport(ctx context.Context, b *domain.InboxImport, why domain.ImportEnd, by domain.Actor) error {
	before := b.Revision
	b.State, b.Reason, b.RevokedBy, b.RevokedAt = domain.ImportRevoked, why, by, now()
	b.UpdatedAt = b.RevokedAt
	b.Revision++
	if err := q.execOne(ctx, `UPDATE inbox_import_bindings SET state = ?, revocation_reason = ?, revoked_by_kind = ?, revoked_by_id = ?, revoked_by_issuer = ?, revoked_at = ?, updated_at = ?, revision = ?
		WHERE id = ? AND revision = ? AND state = 'ACTIVE'`, b.State, b.Reason, by.Kind, by.ID, by.Issuer, ms(b.RevokedAt), ms(b.UpdatedAt), b.Revision, b.ID, before); err != nil {
		return err
	}
	return q.auditImport(ctx, "REVOKED", b, by)
}

// LastInboxImport implements domain.InboxImportStore.
func (s *Store) LastInboxImport(ctx context.Context, connectionID string) (domain.InboxImport, error) {
	b, err := s.reader().lastImport(ctx, connectionID)
	if err != nil {
		return domain.InboxImport{}, err
	}
	if b == nil {
		return domain.InboxImport{}, domain.ErrNotFound
	}
	return *b, nil
}

// SetInboxImport implements domain.InboxImportStore.
func (s *Store) SetInboxImport(ctx context.Context, connectionID, mailboxID string, baseline *domain.InboxPosition, next func(domain.InboxImportFacts) (domain.InboxImport, error)) (b domain.InboxImport, err error) {
	err = s.tx(ctx, func(q querier) error {
		var f domain.InboxImportFacts
		if f.Mailbox, err = q.mailbox(ctx, mailboxID); err != nil {
			return err
		}
		if f.Connection, err = q.connection(ctx, connectionID); err != nil {
			return err
		}
		if f.Last, err = q.lastImport(ctx, connectionID); err != nil {
			return err
		}
		if err := q.row(ctx, `SELECT COALESCE(MAX(revision), 0) FROM policy_revisions`).Scan(&f.PolicyRevision); err != nil {
			return err
		}
		if b, err = next(f); err != nil {
			return err
		}
		if active := f.Active(); active != nil {
			if err := q.endImport(ctx, active, domain.ImportRemapped, b.AuthorizedBy); err != nil {
				return err
			}
		}
		b.ID, b.ConnectionID, b.MailboxID, b.MailboxClass = newID("imp"), connectionID, mailboxID, f.Mailbox.Class
		b.State, b.Reason, b.RevokedBy, b.Revision = domain.ImportActive, "", domain.Actor{}, f.LastRevision()+1
		b.CreatedAt = now()
		b.AuthorizedAt, b.UpdatedAt = b.CreatedAt, b.CreatedAt
		if err := q.exec(ctx, `INSERT INTO inbox_import_bindings (`+importColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', '', 0, '', ?, ?)`,
			b.ID, b.ConnectionID, b.MailboxID, b.MailboxClass, b.State, b.Mode, b.Source.Protocol, b.Source.Host, b.Source.Port, b.Source.Username, b.Source.Folder,
			b.Source.AccountFingerprint, b.Revision, b.ConsentDigest, b.PolicyRevision, b.BundlesVersion, b.AuthorizedBy.Kind, b.AuthorizedBy.ID, b.AuthorizedBy.Issuer,
			ms(b.AuthorizedAt), ms(b.CreatedAt), ms(b.UpdatedAt)); err != nil {
			return err
		}
		if err := q.auditImport(ctx, "ENABLED", &b, b.AuthorizedBy); err != nil {
			return err
		}
		if baseline != nil {
			err = q.savePosition(ctx, connectionID, importKey(&b), *baseline)
		} else {
			err = q.exec(ctx, `DELETE FROM pull_checkpoints WHERE connection_id = ?`, connectionID)
		}
		if err != nil {
			return err
		}
		return q.exec(ctx, `UPDATE pull_leases SET not_before = 0, attempts = 0 WHERE connection_id = ?`, connectionID)
	})
	return b, err
}

// RevokeInboxImport implements domain.InboxImportStore.
func (s *Store) RevokeInboxImport(ctx context.Context, connectionID string, expected int64, by domain.Actor) (b domain.InboxImport, err error) {
	err = s.tx(ctx, func(q querier) error {
		last, err := q.lastImport(ctx, connectionID)
		switch {
		case err != nil:
			return err
		case last == nil:
			return domain.ErrNotFound
		case last.Revision != expected:
			return domain.ErrRevisionConflict
		case last.State != domain.ImportActive:
			return domain.ErrStateConflict
		}
		err = q.endImport(ctx, last, domain.ImportUserRevoked, by)
		b = *last
		return err
	})
	return b, err
}

// EndInboxImport implements domain.InboxImportStore.
func (s *Store) EndInboxImport(ctx context.Context, b domain.InboxImport, why domain.ImportEnd) error {
	return s.tx(ctx, func(q querier) error {
		last, err := q.lastImport(ctx, b.ConnectionID)
		if err != nil || last == nil || last.ID != b.ID || last.Revision != b.Revision || last.State != domain.ImportActive {
			return err
		}
		return q.endImport(ctx, last, why, domain.Actor{})
	})
}

// importHeld fails with ErrStateConflict unless the import of the lease still holds,
// in the transaction that stores something for it.
func (q querier) importHeld(ctx context.Context, l domain.PullLease) error {
	b := l.Import
	if b == nil {
		return domain.ErrStateConflict
	}
	n, err := q.count(ctx, `SELECT 1 FROM inbox_import_bindings i JOIN mailboxes m ON m.id = i.mailbox_id JOIN provider_connections c ON c.id = i.connection_id
		JOIN pull_leases p ON p.connection_id = i.connection_id
		WHERE i.id = ? AND i.revision = ? AND i.state = 'ACTIVE' AND i.connection_id = ? AND i.mailbox_id = ? AND i.account_fingerprint = ? AND i.protocol = ? AND i.folder = ?
		AND c.enabled AND c.credential_ref = ? AND p.token = ?`,
		b.ID, b.Revision, l.Connection.ID, b.MailboxID, b.Source.AccountFingerprint, b.Source.Protocol, b.Source.Folder, l.Connection.CredentialRef, l.Token)
	if err == nil && n == 0 {
		err = domain.ErrStateConflict
	}
	return err
}

// DeliverImported implements domain.PullStore.
func (s *Store) DeliverImported(ctx context.Context, l domain.PullLease, c domain.MessageContent, to domain.Delivery) error {
	return s.tx(ctx, func(q querier) error {
		if err := q.importHeld(ctx, l); err != nil {
			return err
		}
		if to.MailboxID != l.Import.MailboxID {
			return domain.ErrStateConflict
		}
		_, err := q.deliver(ctx, c, []domain.Delivery{to})
		return err
	})
}

// QuarantineImported implements domain.PullStore.
func (s *Store) QuarantineImported(ctx context.Context, l domain.PullLease, i domain.QuarantinedItem) error {
	return s.tx(ctx, func(q querier) error {
		if err := q.importHeld(ctx, l); err != nil {
			return err
		}
		_, err := q.quarantine(ctx, i)
		return err
	})
}
