// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

type scan = func(...any) error

// toJSON writes lists as arrays, also empty ones.
func toJSON[T any](v []T) string {
	if v == nil {
		return "[]"
	}
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err) // only plain values get here
	}
	return string(raw)
}

func fromJSON[T any](raw string) ([]T, error) {
	var v []T
	err := json.Unmarshal([]byte(raw), &v)
	if len(v) == 0 {
		return nil, err
	}
	return v, err
}

func nullable(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// ---- Provider connections

const connectionColumns = `c.id, c.name, c.adapter, c.credential_ref, c.enabled, c.daily_cap, c.monthly_cap, c.throttled_until, c.revision, c.created_at, c.updated_at`

func scanConnection(scan scan) (c domain.ProviderConnection, err error) {
	var throttled, created, updated int64
	err = scan(&c.ID, &c.Name, &c.Adapter, &c.CredentialRef, &c.Enabled, &c.DailyCap, &c.MonthlyCap, &throttled, &c.Revision, &created, &updated)
	c.ThrottledUntil, c.CreatedAt, c.UpdatedAt = at(throttled), at(created), at(updated)
	return c, notFound(err)
}

func (q querier) connection(ctx context.Context, id string) (domain.ProviderConnection, error) {
	return scanConnection(q.row(ctx, `SELECT `+connectionColumns+` FROM provider_connections c WHERE c.id = ?`, id).Scan)
}

// CreateConnection implements domain.ProviderStore.
func (s *Store) CreateConnection(ctx context.Context, c domain.ProviderConnection) (domain.ProviderConnection, error) {
	c.ID, c.Revision, c.CreatedAt = newID("con"), 1, now()
	c.UpdatedAt = c.CreatedAt
	return c, s.tx(ctx, func(q querier) error {
		return q.exec(ctx, `INSERT INTO provider_connections (id, name, adapter, credential_ref, enabled, daily_cap, monthly_cap, throttled_until, revision, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, c.Name, c.Adapter, c.CredentialRef, c.Enabled, c.DailyCap, c.MonthlyCap,
			ms(c.ThrottledUntil), c.Revision, ms(c.CreatedAt), ms(c.UpdatedAt))
	})
}

// Connection implements domain.ProviderStore.
func (s *Store) Connection(ctx context.Context, id string) (domain.ProviderConnection, error) {
	return s.reader().connection(ctx, id)
}

// Connections implements domain.ProviderStore.
func (s *Store) Connections(ctx context.Context, p domain.Page) ([]domain.ProviderConnection, error) {
	return all(ctx, s.reader(), scanConnection, `SELECT `+connectionColumns+` FROM provider_connections c WHERE c.id > ? ORDER BY c.id LIMIT ?`, p.After, p.Limit)
}

// UpdateConnection implements domain.ProviderStore.
func (s *Store) UpdateConnection(ctx context.Context, id string, next func(domain.ProviderConnection) (domain.ProviderConnection, error)) (out domain.ProviderConnection, err error) {
	err = s.tx(ctx, func(q querier) error {
		before, err := q.connection(ctx, id)
		if err != nil {
			return err
		}
		if out, err = next(before); err != nil || out.Revision == before.Revision {
			return err
		}
		out.UpdatedAt = now()
		if err := q.exec(ctx, `UPDATE provider_connections SET name = ?, credential_ref = ?, enabled = ?, daily_cap = ?, monthly_cap = ?, throttled_until = ?, revision = ?, updated_at = ? WHERE id = ?`,
			out.Name, out.CredentialRef, out.Enabled, out.DailyCap, out.MonthlyCap, ms(out.ThrottledUntil), out.Revision, ms(out.UpdatedAt), id); err != nil {
			return err
		}
		if out.CredentialRef == before.CredentialRef {
			return nil
		}
		bound, err := all(ctx, q, scanDomain, `SELECT `+domainColumns+` FROM domains d WHERE d.out_connection_id = ? OR d.in_connection_id = ?`, id, id)
		if err != nil {
			return err
		}
		for _, d := range bound {
			if err := q.writeDomain(ctx, d.CredentialChanged(id)); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// DeleteConnection implements domain.ProviderStore.
func (s *Store) DeleteConnection(ctx context.Context, by domain.Actor, id string, expected int64) error {
	return s.tx(ctx, func(q querier) error {
		c, err := q.connection(ctx, id)
		if err != nil {
			return err
		}
		if err := domain.CheckRevision(expected, c.Revision); err != nil {
			return err
		}
		if err := q.unused(ctx, "a domain uses the connection", `SELECT 1 FROM domains WHERE out_connection_id = ? OR in_connection_id = ?`, id, id); err != nil {
			return err
		}
		if last, err := q.lastImport(ctx, id); err != nil {
			return err
		} else if last != nil && last.State == domain.ImportActive {
			if err := q.endImport(ctx, last, domain.ImportConnectionDeleted, by); err != nil {
				return err
			}
		}
		for _, table := range []string{"pull_checkpoints", "pull_leases"} {
			if err := q.exec(ctx, `DELETE FROM `+table+` WHERE connection_id = ?`, id); err != nil {
				return err
			}
		}
		return q.execOne(ctx, `DELETE FROM provider_connections WHERE id = ?`, id)
	})
}

// unused fails with ErrStateConflict when the query finds something.
func (q querier) unused(ctx context.Context, why, query string, args ...any) error {
	n, err := q.count(ctx, query, args...)
	if err == nil && n > 0 {
		return fmt.Errorf("%w: %s", domain.ErrStateConflict, why)
	}
	return err
}

// ---- Domains

const domainColumns = `d.id, d.name, d.out_connection_id, d.out_status, d.out_records, d.out_checked_at, d.out_revision, d.out_proof_domain, d.out_proof_connection_id, d.out_proof_revision, d.out_proven_at,
	d.in_connection_id, d.in_status, d.in_records, d.in_checked_at, d.in_revision, d.in_proof_domain, d.in_proof_connection_id, d.in_proof_revision, d.in_proven_at, d.in_envelope_proven,
	d.revision, d.created_at, d.updated_at`

// verified is domain.MailDomain.Proven(Outbound), or a connection to a mail server of
// the Fort's own (domain.AdapterIMAPSMTP): that server decides itself what the account
// may send, so no provider has to verify the domain. usable is so that lists can leave
// out the others before they make pages.
const (
	verified = `(d.out_connection_id IN (SELECT own.id FROM provider_connections own WHERE own.adapter = 'IMAP_SMTP' AND own.enabled) OR ` + proven + `)`
	proven   = `d.out_connection_id IS NOT NULL AND d.out_status = 'VERIFIED' AND d.out_proof_domain = d.name
	AND d.out_proof_connection_id = d.out_connection_id AND d.out_proof_revision = d.out_revision`
	usable = `s.enabled AND ` + verified
)

// bindingRow is a direction as it is stored.
type bindingRow struct {
	connection            sql.NullString
	records               string
	checked, provenAt     int64
	proofDomain, proofCon string
	proofRevision         int64
}

func (r bindingRow) into(b *domain.Binding) (err error) {
	b.ConnectionID, b.LastCheckedAt = r.connection.String, at(r.checked)
	if r.proofRevision > 0 {
		b.Proof = &domain.BindingProof{Domain: r.proofDomain, ConnectionID: r.proofCon, BindingRevision: r.proofRevision, ProvenAt: at(r.provenAt)}
	}
	b.Records, err = fromJSON[domain.DNSRecord](r.records)
	return err
}

func scanDomain(scan scan) (d domain.MailDomain, err error) {
	var out, in bindingRow
	var created, updated int64
	if err := scan(&d.ID, &d.Name,
		&out.connection, &d.Outbound.Status, &out.records, &out.checked, &d.Outbound.Revision, &out.proofDomain, &out.proofCon, &out.proofRevision, &out.provenAt,
		&in.connection, &d.Inbound.Status, &in.records, &in.checked, &d.Inbound.Revision, &in.proofDomain, &in.proofCon, &in.proofRevision, &in.provenAt, &d.Inbound.EnvelopeProven,
		&d.Revision, &created, &updated); err != nil {
		return d, notFound(err)
	}
	d.CreatedAt, d.UpdatedAt = at(created), at(updated)
	err = errors.Join(out.into(&d.Outbound), in.into(&d.Inbound))
	return d, err
}

func (q querier) domain(ctx context.Context, id string) (domain.MailDomain, error) {
	return scanDomain(q.row(ctx, `SELECT `+domainColumns+` FROM domains d WHERE d.id = ?`, id).Scan)
}

func bindingArgs(b domain.Binding) []any {
	var p domain.BindingProof
	if b.Proof != nil {
		p = *b.Proof
	}
	return []any{nullable(b.ConnectionID), b.Status, toJSON(b.Records), ms(b.LastCheckedAt), b.Revision, p.Domain, p.ConnectionID, p.BindingRevision, ms(p.ProvenAt)}
}

func (q querier) checkConnections(ctx context.Context, d domain.MailDomain) error {
	for field, id := range map[string]string{"outbound_connection_id": d.Outbound.ConnectionID, "inbound_connection_id": d.Inbound.ConnectionID} {
		if id == "" {
			continue
		}
		if _, err := q.connection(ctx, id); errors.Is(err, domain.ErrNotFound) {
			return domain.Invalid(field, "there is no such connection")
		} else if err != nil {
			return err
		}
	}
	return nil
}

// CreateDomain implements domain.DomainStore.
func (s *Store) CreateDomain(ctx context.Context, d domain.MailDomain) (domain.MailDomain, error) {
	d.ID, d.CreatedAt = newID("dom"), now()
	d.UpdatedAt = d.CreatedAt
	return d, s.tx(ctx, func(q querier) error {
		if err := q.checkConnections(ctx, d); err != nil {
			return err
		}
		if err := q.unused(ctx, "the Fort has this domain already", `SELECT 1 FROM domains WHERE name = ?`, d.Name); err != nil {
			return err
		}
		args := append([]any{d.ID, d.Name}, bindingArgs(d.Outbound)...)
		args = append(append(args, bindingArgs(d.Inbound)...), d.Inbound.EnvelopeProven, d.Revision, ms(d.CreatedAt), ms(d.UpdatedAt))
		return q.exec(ctx, `INSERT INTO domains (id, name, out_connection_id, out_status, out_records, out_checked_at, out_revision, out_proof_domain, out_proof_connection_id, out_proof_revision, out_proven_at,
			in_connection_id, in_status, in_records, in_checked_at, in_revision, in_proof_domain, in_proof_connection_id, in_proof_revision, in_proven_at, in_envelope_proven, revision, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
	})
}

func (q querier) writeDomain(ctx context.Context, d domain.MailDomain) error {
	args := append(bindingArgs(d.Outbound), bindingArgs(d.Inbound)...)
	args = append(args, d.Inbound.EnvelopeProven, d.Revision, ms(now()), d.ID)
	return q.exec(ctx, `UPDATE domains SET out_connection_id = ?, out_status = ?, out_records = ?, out_checked_at = ?, out_revision = ?, out_proof_domain = ?, out_proof_connection_id = ?, out_proof_revision = ?, out_proven_at = ?,
		in_connection_id = ?, in_status = ?, in_records = ?, in_checked_at = ?, in_revision = ?, in_proof_domain = ?, in_proof_connection_id = ?, in_proof_revision = ?, in_proven_at = ?, in_envelope_proven = ?,
		revision = ?, updated_at = ? WHERE id = ?`, args...)
}

// Domain implements domain.DomainStore.
func (s *Store) Domain(ctx context.Context, id string) (domain.MailDomain, error) {
	return s.reader().domain(ctx, id)
}

// Domains implements domain.DomainStore.
func (s *Store) Domains(ctx context.Context, p domain.Page) ([]domain.MailDomain, error) {
	return all(ctx, s.reader(), scanDomain, `SELECT `+domainColumns+` FROM domains d WHERE d.id > ? ORDER BY d.id LIMIT ?`, p.After, p.Limit)
}

// UpdateDomain implements domain.DomainStore.
func (s *Store) UpdateDomain(ctx context.Context, id string, next func(domain.MailDomain) (domain.MailDomain, error)) (out domain.MailDomain, err error) {
	err = s.tx(ctx, func(q querier) error {
		before, err := q.domain(ctx, id)
		if err != nil {
			return err
		}
		if out, err = next(before); err != nil || out.Revision == before.Revision {
			return err
		}
		if err := q.checkConnections(ctx, out); err != nil {
			return err
		}
		if err := q.writeDomain(ctx, out); err != nil {
			return err
		}
		out, err = q.domain(ctx, id)
		return err
	})
	return out, err
}

// DeleteDomain implements domain.DomainStore.
func (s *Store) DeleteDomain(ctx context.Context, id string, expected int64) error {
	return s.tx(ctx, func(q querier) error {
		d, err := q.domain(ctx, id)
		if err != nil {
			return err
		}
		if err := domain.CheckRevision(expected, d.Revision); err != nil {
			return err
		}
		if err := q.unused(ctx, "a mailbox address or a sender identity is in the domain",
			`SELECT 1 FROM mailbox_addresses WHERE domain_id = ? UNION ALL SELECT 1 FROM sender_identities WHERE domain_id = ?`, id, id); err != nil {
			return err
		}
		return q.execOne(ctx, `DELETE FROM domains WHERE id = ?`, id)
	})
}

// ---- Sender identities

const senderQuery = `SELECT s.id, s.domain_id, s.address, s.display_name, s.reply_to_address, s.mailbox_id, s.enabled, s.revision,
	CASE WHEN ` + verified + ` THEN 1 ELSE 0 END FROM sender_identities s JOIN domains d ON d.id = s.domain_id `

func scanSender(scan scan) (s domain.SenderIdentity, err error) {
	var verified int
	err = scan(&s.ID, &s.DomainID, &s.Address, &s.DisplayName, &s.ReplyToAddress, &s.MailboxID, &s.Enabled, &s.Revision, &verified)
	s.Verified = verified == 1
	return s, notFound(err)
}

func (q querier) sender(ctx context.Context, id string) (domain.SenderIdentity, error) {
	return scanSender(q.row(ctx, senderQuery+`WHERE s.id = ?`, id).Scan)
}

// CreateSender implements domain.SenderStore.
func (s *Store) CreateSender(ctx context.Context, i domain.SenderIdentity) (out domain.SenderIdentity, err error) {
	err = s.tx(ctx, func(q querier) error {
		d, err := q.domain(ctx, i.DomainID)
		if errors.Is(err, domain.ErrNotFound) {
			return domain.Invalid("domain_id", "there is no such domain")
		} else if err != nil {
			return err
		}
		if _, name, err := domain.NormalizeAddress("address", i.Address); err != nil || name != d.Name {
			return domain.Invalid("address", "it must be in the domain")
		}
		if _, err := q.mailbox(ctx, i.MailboxID); errors.Is(err, domain.ErrNotFound) {
			return domain.Invalid("mailbox_id", "there is no such mailbox")
		} else if err != nil {
			return err
		}
		// Nobody sends as another mailbox.
		if n, err := q.count(ctx, `SELECT 1 FROM mailbox_addresses WHERE address = ? AND mailbox_id <> ? UNION ALL SELECT 1 FROM sender_identities WHERE address = ? AND mailbox_id <> ?`,
			i.Address, i.MailboxID, i.Address, i.MailboxID); err != nil {
			return err
		} else if n > 0 {
			return domain.ErrAddressInUse
		}
		if err := q.unused(ctx, "the mailbox has this sender already", `SELECT 1 FROM sender_identities WHERE address = ?`, i.Address); err != nil {
			return err
		}
		id := newID("snd")
		if err := q.exec(ctx, `INSERT INTO sender_identities (id, domain_id, address, display_name, reply_to_address, mailbox_id, enabled, revision) VALUES (?, ?, ?, ?, ?, ?, ?, 1)`,
			id, i.DomainID, i.Address, i.DisplayName, i.ReplyToAddress, i.MailboxID, i.Enabled); err != nil {
			return err
		}
		out, err = q.sender(ctx, id)
		return err
	})
	return out, err
}

// Sender implements domain.SenderStore.
func (s *Store) Sender(ctx context.Context, id string) (domain.SenderIdentity, error) {
	return s.reader().sender(ctx, id)
}

// Senders implements domain.SenderStore.
func (s *Store) Senders(ctx context.Context, f domain.SenderFilter, p domain.Page) ([]domain.SenderIdentity, error) {
	query, args := senderQuery+`WHERE s.id > ?`, []any{p.After}
	if f.MailboxID != "" {
		query, args = query+` AND s.mailbox_id = ?`, append(args, f.MailboxID)
	}
	if f.UsableOnly {
		query += ` AND ` + usable
	}
	return all(ctx, s.reader(), scanSender, query+` ORDER BY s.id LIMIT ?`, append(args, p.Limit)...)
}

// UpdateSender implements domain.SenderStore.
func (s *Store) UpdateSender(ctx context.Context, id string, next func(domain.SenderIdentity) (domain.SenderIdentity, bool, error)) (out domain.SenderIdentity, err error) {
	err = s.tx(ctx, func(q querier) error {
		before, err := q.sender(ctx, id)
		if err != nil {
			return err
		}
		var resnap bool
		out, resnap, err = next(before)
		if err != nil || out.Revision == before.Revision {
			return err
		}
		if err := q.exec(ctx, `UPDATE sender_identities SET display_name = ?, reply_to_address = ?, enabled = ?, revision = ? WHERE id = ?`,
			out.DisplayName, out.ReplyToAddress, out.Enabled, out.Revision, id); err != nil || !resnap {
			return err
		}
		drafts, err := q.drafts(ctx, `WHERE d.sender_identity_id = ? AND d.status <> 'SUBMITTED' ORDER BY d.id`, id)
		if err != nil {
			return err
		}
		for _, d := range drafts {
			d.Status = domain.DraftEditing
			d.Revision++
			if err := q.writeDraft(ctx, d); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// DeleteSender implements domain.SenderStore.
func (s *Store) DeleteSender(ctx context.Context, id string, expected int64) error {
	return s.tx(ctx, func(q querier) error {
		i, err := q.sender(ctx, id)
		if err != nil {
			return err
		}
		if err := domain.CheckRevision(expected, i.Revision); err != nil {
			return err
		}
		if err := q.unused(ctx, "a draft uses the sender", `SELECT 1 FROM drafts WHERE sender_identity_id = ? AND status <> 'SUBMITTED'`, id); err != nil {
			return err
		}
		return q.execOne(ctx, `DELETE FROM sender_identities WHERE id = ?`, id)
	})
}

// ---- Suppressions

func scanSuppression(scan scan) (s domain.Suppression, err error) {
	var created, expires int64
	err = scan(&s.ID, &s.Address, &s.Reason, &created, &expires)
	s.CreatedAt, s.ExpiresAt = at(created), at(expires)
	return s, notFound(err)
}

// CreateSuppression implements domain.SuppressionStore.
func (s *Store) CreateSuppression(ctx context.Context, e domain.Suppression) (domain.Suppression, error) {
	e.ID, e.CreatedAt, e.ExpiresAt = newID("spr"), now(), at(ms(e.ExpiresAt))
	return e, s.tx(ctx, func(q querier) error {
		if err := q.exec(ctx, `DELETE FROM suppressions WHERE address = ? AND expires_at > 0 AND expires_at <= ?`, e.Address, ms(e.CreatedAt)); err != nil {
			return err
		}
		if err := q.unused(ctx, "the address is suppressed already", `SELECT 1 FROM suppressions WHERE address = ?`, e.Address); err != nil {
			return err
		}
		return q.exec(ctx, `INSERT INTO suppressions (id, address, reason, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
			e.ID, e.Address, e.Reason, ms(e.CreatedAt), ms(e.ExpiresAt))
	})
}

// Suppressions implements domain.SuppressionStore.
func (s *Store) Suppressions(ctx context.Context, address string, p domain.Page) ([]domain.Suppression, error) {
	query, args := `SELECT id, address, reason, created_at, expires_at FROM suppressions WHERE id > ? AND (expires_at = 0 OR expires_at > ?)`, []any{p.After, ms(now())}
	if address != "" {
		query, args = query+` AND address = ?`, append(args, address)
	}
	return all(ctx, s.reader(), scanSuppression, query+` ORDER BY id LIMIT ?`, append(args, p.Limit)...)
}

// DeleteSuppression implements domain.SuppressionStore.
func (s *Store) DeleteSuppression(ctx context.Context, id string) error {
	return s.tx(ctx, func(q querier) error { return q.execOne(ctx, `DELETE FROM suppressions WHERE id = ?`, id) })
}

// ---- Mailboxes

const mailboxQuery = `SELECT id, name, class, sensitive, assigned_agent_id, daily_cap, hourly_cap, max_per_message, allowed_recipients, allowed_domains, revision, created_at, updated_at FROM mailboxes `

func scanMailbox(scan scan) (m domain.Mailbox, err error) {
	var recipients, domains string
	var created, updated int64
	l := &m.Limits
	if err := scan(&m.ID, &m.Name, &m.Class, &m.Sensitive, &m.AssignedAgentID, &l.DailyCap, &l.HourlyCap, &l.MaxPerMessage, &recipients, &domains,
		&m.Revision, &created, &updated); err != nil {
		return m, notFound(err)
	}
	m.CreatedAt, m.UpdatedAt = at(created), at(updated)
	if l.AllowedRecipients, err = fromJSON[string](recipients); err != nil {
		return m, err
	}
	l.AllowedDomains, err = fromJSON[string](domains)
	return m, err
}

func (q querier) mailbox(ctx context.Context, id string) (domain.Mailbox, error) {
	found, err := q.mailboxes(ctx, `WHERE id = ?`, id)
	if err != nil {
		return domain.Mailbox{}, err
	}
	if len(found) == 0 {
		return domain.Mailbox{}, domain.ErrNotFound
	}
	return found[0], nil
}

func (q querier) mailboxes(ctx context.Context, where string, args ...any) ([]domain.Mailbox, error) {
	out, err := all(ctx, q, scanMailbox, mailboxQuery+where, args...)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	index := map[string]*domain.Mailbox{}
	for i := range out {
		index[out[i].ID] = &out[i]
	}
	// All of them lie between the first and the last one.
	type row struct{ mailbox, address string }
	rows, err := all(ctx, q, func(scan scan) (r row, err error) {
		err = scan(&r.mailbox, &r.address)
		return r, err
	},
		`SELECT mailbox_id, address FROM mailbox_addresses WHERE mailbox_id >= ? AND mailbox_id <= ? ORDER BY mailbox_id, position`, out[0].ID, out[len(out)-1].ID)
	for _, r := range rows {
		if m := index[r.mailbox]; m != nil {
			m.Addresses = append(m.Addresses, r.address)
		}
	}
	return out, err
}

func (q querier) writeAddresses(ctx context.Context, m domain.Mailbox) error {
	if err := q.exec(ctx, `DELETE FROM mailbox_addresses WHERE mailbox_id = ?`, m.ID); err != nil {
		return err
	}
	for i, address := range m.Addresses {
		// A sender of another mailbox has it too, or that one could go on sending as this one.
		if n, err := q.count(ctx, `SELECT 1 FROM mailbox_addresses WHERE address = ? UNION ALL SELECT 1 FROM sender_identities WHERE address = ? AND mailbox_id <> ?`,
			address, address, m.ID); err != nil {
			return err
		} else if n > 0 {
			return domain.ErrAddressInUse
		}
		_, name, err := domain.NormalizeAddress("addresses", address)
		if err != nil {
			return err
		}
		var domainID string
		if err := q.row(ctx, `SELECT id FROM domains WHERE name = ?`, name).Scan(&domainID); errors.Is(err, sql.ErrNoRows) {
			return domain.Invalid("addresses", "each must be in a domain of the Fort")
		} else if err != nil {
			return err
		}
		if err := q.exec(ctx, `INSERT INTO mailbox_addresses (address, mailbox_id, domain_id, position) VALUES (?, ?, ?, ?)`, address, m.ID, domainID, i); err != nil {
			return err
		}
	}
	return nil
}

// CreateMailbox implements domain.MailboxStore.
func (s *Store) CreateMailbox(ctx context.Context, m domain.Mailbox) (domain.Mailbox, error) {
	m.ID, m.Revision, m.CreatedAt = newID("mbx"), 1, now()
	m.UpdatedAt = m.CreatedAt
	return m, s.tx(ctx, func(q querier) error {
		l := m.Limits
		if err := q.exec(ctx, `INSERT INTO mailboxes (id, name, class, sensitive, assigned_agent_id, daily_cap, hourly_cap, max_per_message, allowed_recipients, allowed_domains, revision, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, m.ID, m.Name, m.Class, m.Sensitive, m.AssignedAgentID, l.DailyCap, l.HourlyCap, l.MaxPerMessage,
			toJSON(l.AllowedRecipients), toJSON(l.AllowedDomains), m.Revision, ms(m.CreatedAt), ms(m.UpdatedAt)); err != nil {
			return err
		}
		return q.writeAddresses(ctx, m)
	})
}

// Mailbox implements domain.MailboxStore.
func (s *Store) Mailbox(ctx context.Context, id string) (domain.Mailbox, error) {
	return s.reader().mailbox(ctx, id)
}

// Mailboxes implements domain.MailboxStore.
func (s *Store) Mailboxes(ctx context.Context, p domain.Page) ([]domain.Mailbox, error) {
	return s.reader().mailboxes(ctx, `WHERE id > ? ORDER BY id LIMIT ?`, p.After, p.Limit)
}

// UpdateMailbox implements domain.MailboxStore. The class and the assigned agent
// aren't written, whatever next returns.
func (s *Store) UpdateMailbox(ctx context.Context, id string, next func(domain.Mailbox) (domain.Mailbox, error)) (out domain.Mailbox, err error) {
	err = s.tx(ctx, func(q querier) error {
		before, err := q.mailbox(ctx, id)
		if err != nil {
			return err
		}
		if out, err = next(before); err != nil || out.Revision == before.Revision {
			return err
		}
		l := out.Limits
		if err := q.exec(ctx, `UPDATE mailboxes SET name = ?, sensitive = ?, daily_cap = ?, hourly_cap = ?, max_per_message = ?, allowed_recipients = ?, allowed_domains = ?, revision = ?, updated_at = ? WHERE id = ?`,
			out.Name, out.Sensitive, l.DailyCap, l.HourlyCap, l.MaxPerMessage, toJSON(l.AllowedRecipients), toJSON(l.AllowedDomains), out.Revision, ms(now()), id); err != nil {
			return err
		}
		if err := q.writeAddresses(ctx, out); err != nil {
			return err
		}
		if err := q.event(ctx, id, domain.EventMailboxUpdated, id, out.Revision); err != nil {
			return err
		}
		out, err = q.mailbox(ctx, id)
		return err
	})
	return out, err
}

// UnreadCount implements domain.MailboxStore.
func (s *Store) UnreadCount(ctx context.Context, mailboxID string) (n int64, err error) {
	return s.reader().count(ctx, `SELECT 1 FROM deliveries WHERE mailbox_id = ? AND folder <> 'TRASH' AND NOT is_read`, mailboxID)
}

// ---- Quotas

const (
	mailboxOwner    = "mailbox:"
	connectionOwner = "connection:"
	// authorizationOwner is before the ID of what an agent sends under.
	authorizationOwner = "authorization:"
)

func (q querier) usage(ctx context.Context, owner string, t time.Time) (u domain.Usage, err error) {
	hour, day, month := domain.Windows(t)
	for _, w := range []struct {
		period string
		start  time.Time
		used   *int64
	}{{"hour", hour, &u.Hour}, {"day", day, &u.Day}, {"month", month, &u.Month}} {
		err := q.row(ctx, `SELECT used FROM quota_usage WHERE owner = ? AND period = ? AND starts_at = ?`, owner, w.period, ms(w.start)).Scan(w.used)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return u, err
		}
	}
	return u, nil
}

// reserve counts n recipients. A count stops at the largest int64 instead of
// wrapping around.
func (q querier) reserve(ctx context.Context, owner string, n int, t time.Time) error {
	hour, day, month := domain.Windows(t)
	for period, start := range map[string]time.Time{"hour": hour, "day": day, "month": month} {
		if err := q.exec(ctx, `INSERT INTO quota_usage (owner, period, starts_at, used) VALUES (?, ?, ?, ?)
			ON CONFLICT (owner, period, starts_at) DO UPDATE SET used = CASE WHEN quota_usage.used > 9223372036854775807 - excluded.used
				THEN 9223372036854775807 ELSE quota_usage.used + excluded.used END`, owner, period, ms(start), n); err != nil {
			return err
		}
	}
	return nil
}

// release takes back what reserve counted at t, whose windows can be over.
func (q querier) release(ctx context.Context, owner string, n int, t time.Time) error {
	hour, day, month := domain.Windows(t)
	for period, start := range map[string]time.Time{"hour": hour, "day": day, "month": month} {
		if err := q.exec(ctx, `UPDATE quota_usage SET used = CASE WHEN used > ? THEN used - ? ELSE 0 END WHERE owner = ? AND period = ? AND starts_at = ?`,
			n, n, owner, period, ms(start)); err != nil {
			return err
		}
	}
	return nil
}

// quotaOwners are those whose quotas have the recipients of a submission.
func quotaOwners(s domain.Submission) []string {
	out := []string{mailboxOwner + s.MailboxID, connectionOwner + s.ConnectionID}
	if s.Authorization != nil {
		out = append(out, authorizationOwner+s.Authorization.AuthorizationID)
	}
	return out
}

// MailboxUsage implements domain.QuotaStore.
func (s *Store) MailboxUsage(ctx context.Context, id string, t time.Time) (domain.Usage, error) {
	return s.reader().usage(ctx, mailboxOwner+id, t)
}

// ConnectionUsage implements domain.QuotaStore.
func (s *Store) ConnectionUsage(ctx context.Context, id string, t time.Time) (domain.Usage, error) {
	return s.reader().usage(ctx, connectionOwner+id, t)
}

// SendingConnections implements domain.QuotaStore.
func (s *Store) SendingConnections(ctx context.Context, mailboxID string) ([]domain.ProviderConnection, error) {
	return all(ctx, s.reader(), scanConnection, `SELECT `+connectionColumns+` FROM provider_connections c WHERE c.enabled AND c.id IN (
		SELECT d.out_connection_id FROM sender_identities s JOIN domains d ON d.id = s.domain_id WHERE s.mailbox_id = ? AND `+usable+`) ORDER BY c.id`, mailboxID)
}
