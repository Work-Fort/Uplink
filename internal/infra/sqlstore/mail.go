// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// ---- Messages and deliveries

func (q querier) event(ctx context.Context, mailboxID string, kind domain.EventKind, resourceID string, revision int64) error {
	return q.exec(ctx, `INSERT INTO events (mailbox_id, kind, resource_id, revision, occurred_at) VALUES (?, ?, ?, ?, ?)`,
		mailboxID, kind, resourceID, revision, ms(now()))
}

func (q querier) addAttachments(ctx context.Context, ownerID string, from int, files []domain.Attachment) error {
	for i, a := range files {
		if err := q.exec(ctx, `INSERT INTO attachments (id, owner_id, position, object_key, object_version, filename, media_type, size_bytes, sha256, removed) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ID, ownerID, from+i, a.ObjectKey, a.ObjectVersion, a.Filename, a.MediaType, a.SizeBytes, a.SHA256, a.Removed); err != nil {
			return err
		}
	}
	return nil
}

func (q querier) attachments(ctx context.Context, ownerID string) ([]domain.Attachment, error) {
	return all(ctx, q, func(scan scan) (a domain.Attachment, err error) {
		return a, scan(&a.ID, &a.ObjectKey, &a.ObjectVersion, &a.Filename, &a.MediaType, &a.SizeBytes, &a.SHA256, &a.Removed)
	}, `SELECT id, object_key, object_version, filename, media_type, size_bytes, sha256, removed FROM attachments WHERE owner_id = ? ORDER BY position`, ownerID)
}

// Deliver implements domain.DeliveryStore.
func (s *Store) Deliver(ctx context.Context, c domain.MessageContent, to []domain.Delivery) ([]domain.Delivery, error) {
	c.ID, c.CreatedAt = newID("msg"), now()
	out := slices.Clone(to)
	return out, s.tx(ctx, func(q querier) error {
		if err := q.exec(ctx, `INSERT INTO message_contents (id, from_address, reply_to, to_addresses, cc_addresses, subject, body_text, body_blocks, has_html, spf, dkim, dmarc, sent_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, toJSON([]domain.EmailAddress{c.From}), toJSON(c.ReplyTo), toJSON(c.To), toJSON(c.Cc), c.Subject, c.BodyText,
			string(c.Blocks), c.HasHTML, c.SPF, c.DKIM, c.DMARC, ms(c.SentAt), ms(c.CreatedAt)); err != nil {
			return err
		}
		for i := range out {
			d := &out[i]
			d.ID, d.ContentID, d.Revision = newID("dlv"), c.ID, 1
			d.Attachments = nil
			for _, file := range c.Attachments {
				d.Attachments = append(d.Attachments, domain.Attachment{ID: newID("att"), StoredObject: file})
			}
			if err := q.exec(ctx, `INSERT INTO deliveries (id, mailbox_id, content_id, thread_key, direction, folder, is_read, is_starred, labels, bcc_addresses, submission_id, received_at, revision)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, d.ID, d.MailboxID, d.ContentID, d.ThreadKey, d.Direction, d.Folder, d.Read, d.Starred, toJSON(d.Labels),
				toJSON(d.Bcc), d.SubmissionID, ms(d.ReceivedAt), d.Revision); err != nil {
				return err
			}
			if err := q.addAttachments(ctx, d.ID, 0, d.Attachments); err != nil {
				return err
			}
			if err := q.event(ctx, d.MailboxID, domain.EventDeliveryCreated, d.ID, d.Revision); err != nil {
				return err
			}
		}
		return nil
	})
}

func (q querier) delivery(ctx context.Context, mailboxID, id string) (d domain.Delivery, err error) {
	var labels, bcc string
	var received int64
	if err := q.row(ctx, `SELECT id, mailbox_id, content_id, thread_key, direction, folder, is_read, is_starred, labels, bcc_addresses, submission_id, received_at, revision
		FROM deliveries WHERE id = ? AND mailbox_id = ?`, id, mailboxID).Scan(&d.ID, &d.MailboxID, &d.ContentID, &d.ThreadKey, &d.Direction, &d.Folder, &d.Read, &d.Starred,
		&labels, &bcc, &d.SubmissionID, &received, &d.Revision); err != nil {
		return d, notFound(err)
	}
	d.ReceivedAt = at(received)
	if d.Labels, err = fromJSON[string](labels); err != nil {
		return d, err
	}
	if d.Bcc, err = fromJSON[domain.EmailAddress](bcc); err != nil {
		return d, err
	}
	d.Attachments, err = q.attachments(ctx, id)
	return d, err
}

// Delivery implements domain.DeliveryStore.
func (s *Store) Delivery(ctx context.Context, mailboxID, id string) (d domain.Delivery, c domain.MessageContent, err error) {
	q := s.reader()
	if d, err = q.delivery(ctx, mailboxID, id); err != nil {
		return d, c, err
	}
	var from, replyTo, to, cc, blocks string
	var sent, created int64
	if err := q.row(ctx, `SELECT id, from_address, reply_to, to_addresses, cc_addresses, subject, body_text, body_blocks, has_html, spf, dkim, dmarc, sent_at, created_at
		FROM message_contents WHERE id = ?`, d.ContentID).Scan(&c.ID, &from, &replyTo, &to, &cc, &c.Subject, &c.BodyText, &blocks, &c.HasHTML, &c.SPF, &c.DKIM, &c.DMARC, &sent, &created); err != nil {
		return d, c, notFound(err)
	}
	c.SentAt, c.CreatedAt = at(sent), at(created)
	if blocks != "" {
		c.Blocks = []byte(blocks)
	}
	for _, a := range d.Attachments {
		c.Attachments = append(c.Attachments, a.StoredObject)
	}
	sender, err := fromJSON[domain.EmailAddress](from)
	if err == nil && len(sender) == 1 {
		c.From = sender[0]
	}
	return d, c, errors.Join(err, addressLists(map[*[]domain.EmailAddress]string{&c.ReplyTo: replyTo, &c.To: to, &c.Cc: cc}))
}

func addressLists(lists map[*[]domain.EmailAddress]string) (err error) {
	for dst, raw := range lists {
		list, e := fromJSON[domain.EmailAddress](raw)
		*dst, err = list, errors.Join(err, e)
	}
	return err
}

// UpdateDelivery implements domain.DeliveryStore. Only what belongs to the
// mailbox is written.
func (s *Store) UpdateDelivery(ctx context.Context, mailboxID, id string, next func(domain.Delivery) (domain.Delivery, error)) (out domain.Delivery, err error) {
	err = s.tx(ctx, func(q querier) error {
		before, err := q.delivery(ctx, mailboxID, id)
		if err != nil {
			return err
		}
		if out, err = next(before); err != nil || out.Revision == before.Revision {
			return err
		}
		if err := q.exec(ctx, `UPDATE deliveries SET folder = ?, is_read = ?, is_starred = ?, labels = ?, revision = ? WHERE id = ?`,
			out.Folder, out.Read, out.Starred, toJSON(out.Labels), out.Revision, id); err != nil {
			return err
		}
		return q.event(ctx, mailboxID, domain.EventDeliveryUpdated, id, out.Revision)
	})
	return out, err
}

// ---- Drafts

func (q querier) drafts(ctx context.Context, where string, args ...any) ([]domain.Draft, error) {
	out, err := all(ctx, q, func(scan scan) (d domain.Draft, err error) {
		var replyTo, to, cc, bcc string
		var created, updated int64
		if err := scan(&d.ID, &d.MailboxID, &d.Author.Kind, &d.Author.ID, &d.Author.Issuer, &d.SenderIdentityID, &replyTo, &to, &cc, &bcc, &d.Subject, &d.BodyText,
			&d.InReplyTo, &d.Status, &d.Revision, &created, &updated); err != nil {
			return d, err
		}
		d.CreatedAt, d.UpdatedAt = at(created), at(updated)
		return d, addressLists(map[*[]domain.EmailAddress]string{&d.ReplyTo: replyTo, &d.To: to, &d.Cc: cc, &d.Bcc: bcc})
	}, `SELECT id, mailbox_id, author_kind, author_id, author_issuer, sender_identity_id, reply_to, to_addresses, cc_addresses, bcc_addresses, subject, body_text,
		in_reply_to, status, revision, created_at, updated_at FROM drafts `+where, args...)
	for i := range out {
		if err == nil {
			out[i].Attachments, err = q.attachments(ctx, out[i].ID)
		}
	}
	return out, err
}

func (q querier) draft(ctx context.Context, id string) (domain.Draft, error) {
	found, err := q.drafts(ctx, `WHERE id = ?`, id)
	if err != nil {
		return domain.Draft{}, err
	}
	if len(found) == 0 {
		return domain.Draft{}, domain.ErrNotFound
	}
	return found[0], nil
}

// writeDraft writes what can change, and the event for it.
func (q querier) writeDraft(ctx context.Context, d domain.Draft) error {
	if err := q.exec(ctx, `UPDATE drafts SET sender_identity_id = ?, reply_to = ?, to_addresses = ?, cc_addresses = ?, bcc_addresses = ?, subject = ?, body_text = ?, in_reply_to = ?, status = ?, revision = ?, updated_at = ? WHERE id = ?`,
		d.SenderIdentityID, toJSON(d.ReplyTo), toJSON(d.To), toJSON(d.Cc), toJSON(d.Bcc), d.Subject, d.BodyText, d.InReplyTo, d.Status, d.Revision, ms(now()), d.ID); err != nil {
		return err
	}
	return q.event(ctx, d.MailboxID, domain.EventDraftUpdated, d.ID, d.Revision)
}

// checkSender: a draft uses an identity of its own mailbox.
func (q querier) checkSender(ctx context.Context, d domain.Draft) error {
	i, err := q.sender(ctx, d.SenderIdentityID)
	if errors.Is(err, domain.ErrNotFound) || err == nil && i.MailboxID != d.MailboxID {
		return domain.Invalid("sender_identity_id", "the mailbox has no such sender")
	}
	return err
}

// CreateDraft implements domain.DraftStore.
func (s *Store) CreateDraft(ctx context.Context, d domain.Draft) (domain.Draft, error) {
	d.ID, d.Status, d.Revision, d.CreatedAt, d.Attachments = newID("drf"), domain.DraftEditing, 1, now(), nil
	d.UpdatedAt = d.CreatedAt
	return d, s.tx(ctx, func(q querier) error {
		if err := q.checkSender(ctx, d); err != nil {
			return err
		}
		if err := q.exec(ctx, `INSERT INTO drafts (id, mailbox_id, author_kind, author_id, author_issuer, sender_identity_id, reply_to, to_addresses, cc_addresses, bcc_addresses, subject, body_text, in_reply_to, status, revision, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, d.ID, d.MailboxID, d.Author.Kind, d.Author.ID, d.Author.Issuer, d.SenderIdentityID, toJSON(d.ReplyTo), toJSON(d.To),
			toJSON(d.Cc), toJSON(d.Bcc), d.Subject, d.BodyText, d.InReplyTo, d.Status, d.Revision, ms(d.CreatedAt), ms(d.UpdatedAt)); err != nil {
			return err
		}
		return q.event(ctx, d.MailboxID, domain.EventDraftCreated, d.ID, d.Revision)
	})
}

// Draft implements domain.DraftStore.
func (s *Store) Draft(ctx context.Context, mailboxID, id string) (domain.Draft, error) {
	return inMailbox(s.reader().draft(ctx, id))(mailboxID)
}

// inMailbox hides a draft of another mailbox.
func inMailbox(d domain.Draft, err error) func(mailboxID string) (domain.Draft, error) {
	return func(mailboxID string) (domain.Draft, error) {
		if err == nil && d.MailboxID != mailboxID {
			return domain.Draft{}, domain.ErrNotFound
		}
		return d, err
	}
}

// UpdateDraft implements domain.DraftStore. The author is never written, and
// neither are attachments, except that those that next leaves out are removed.
func (s *Store) UpdateDraft(ctx context.Context, mailboxID, id string, next func(domain.Draft) (domain.Draft, error)) (out domain.Draft, err error) {
	err = s.tx(ctx, func(q querier) error {
		before, err := inMailbox(q.draft(ctx, id))(mailboxID)
		if err != nil {
			return err
		}
		if before.Status == domain.DraftSubmitted {
			return domain.ErrStateConflict
		}
		if out, err = next(before); err != nil || out.Revision == before.Revision {
			return err
		}
		if err := q.checkSender(ctx, out); err != nil {
			return err
		}
		for _, a := range before.Attachments {
			if !slices.ContainsFunc(out.Attachments, func(b domain.Attachment) bool { return a.ID == b.ID }) {
				if err := q.exec(ctx, `DELETE FROM attachments WHERE id = ?`, a.ID); err != nil {
					return err
				}
			}
		}
		if err := q.writeDraft(ctx, out); err != nil {
			return err
		}
		out, err = q.draft(ctx, id)
		return err
	})
	return out, err
}

// DeleteDraft implements domain.DraftStore.
func (s *Store) DeleteDraft(ctx context.Context, mailboxID, id string, expected int64) error {
	return s.tx(ctx, func(q querier) error {
		d, err := inMailbox(q.draft(ctx, id))(mailboxID)
		if err != nil {
			return err
		}
		if d.Status == domain.DraftSubmitted {
			return domain.ErrStateConflict
		}
		if err := domain.CheckRevision(expected, d.Revision); err != nil {
			return err
		}
		if err := q.exec(ctx, `DELETE FROM attachments WHERE owner_id = ?`, id); err != nil {
			return err
		}
		if err := q.execOne(ctx, `DELETE FROM drafts WHERE id = ?`, id); err != nil {
			return err
		}
		return q.event(ctx, mailboxID, domain.EventDraftDeleted, id, d.Revision)
	})
}

// CreateUploadIntent implements domain.DraftStore.
func (s *Store) CreateUploadIntent(ctx context.Context, u domain.UploadIntent) (domain.UploadIntent, error) {
	u.AttachmentID, u.Finalized, u.ExpiresAt = newID("att"), false, at(ms(u.ExpiresAt))
	u.ObjectKey = "drafts/" + u.AttachmentID
	return u, s.tx(ctx, func(q querier) error {
		d, err := inMailbox(q.draft(ctx, u.DraftID))(u.MailboxID)
		if err != nil {
			return err
		}
		if d.Status == domain.DraftSubmitted {
			return domain.ErrStateConflict
		}
		if err := domain.CheckRevision(u.DraftRevision, d.Revision); err != nil {
			return err
		}
		return q.exec(ctx, `INSERT INTO upload_intents (attachment_id, mailbox_id, draft_id, draft_revision, finalized_revision, caller_kind, caller_id, caller_issuer, object_key, filename, media_type, size_bytes, sha256, expires_at)
			VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, u.AttachmentID, u.MailboxID, u.DraftID, u.DraftRevision, u.Caller.Kind, u.Caller.ID, u.Caller.Issuer, u.ObjectKey,
			u.Filename, u.MediaType, u.SizeBytes, u.SHA256, ms(u.ExpiresAt))
	})
}

func (q querier) intent(ctx context.Context, draftID, attachmentID string) (u domain.UploadIntent, finalized int64, err error) {
	var expires int64
	err = q.row(ctx, `SELECT attachment_id, mailbox_id, draft_id, draft_revision, finalized_revision, caller_kind, caller_id, caller_issuer, object_key, filename, media_type, size_bytes, sha256, expires_at
		FROM upload_intents WHERE attachment_id = ? AND draft_id = ?`, attachmentID, draftID).Scan(&u.AttachmentID, &u.MailboxID, &u.DraftID, &u.DraftRevision, &finalized,
		&u.Caller.Kind, &u.Caller.ID, &u.Caller.Issuer, &u.ObjectKey, &u.Filename, &u.MediaType, &u.SizeBytes, &u.SHA256, &expires)
	u.ExpiresAt, u.Finalized = at(expires), finalized > 0
	return u, finalized, notFound(err)
}

// UploadIntent implements domain.DraftStore.
func (s *Store) UploadIntent(ctx context.Context, draftID, attachmentID string) (domain.UploadIntent, error) {
	u, _, err := s.reader().intent(ctx, draftID, attachmentID)
	return u, err
}

// FinalizeUpload implements domain.DraftStore.
func (s *Store) FinalizeUpload(ctx context.Context, draftID, attachmentID, objectVersion string, t time.Time) (out domain.Draft, err error) {
	err = s.tx(ctx, func(q querier) error {
		u, finalized, err := q.intent(ctx, draftID, attachmentID)
		if err != nil {
			return err
		}
		if out, err = q.draft(ctx, draftID); err != nil {
			return err
		}
		switch {
		case finalized > 0 && finalized == out.Revision:
			return nil // a repeat
		case finalized > 0:
			return domain.ErrRevisionConflict
		case out.Status == domain.DraftSubmitted, !t.Before(u.ExpiresAt):
			return domain.ErrStateConflict
		case u.DraftRevision != out.Revision:
			return domain.ErrRevisionConflict
		}
		var last sql.NullInt64
		if err := q.row(ctx, `SELECT MAX(position) FROM attachments WHERE owner_id = ?`, draftID).Scan(&last); err != nil {
			return err
		}
		file := domain.Attachment{ID: attachmentID, StoredObject: domain.StoredObject{ObjectKey: u.ObjectKey, ObjectVersion: objectVersion,
			Filename: u.Filename, MediaType: u.MediaType, SizeBytes: u.SizeBytes, SHA256: u.SHA256}}
		position := 0
		if last.Valid {
			position = int(last.Int64) + 1
		}
		if err := q.addAttachments(ctx, draftID, position, []domain.Attachment{file}); err != nil {
			return err
		}
		out.Status = domain.DraftEditing
		out.Revision++
		if err := q.exec(ctx, `UPDATE upload_intents SET finalized_revision = ? WHERE attachment_id = ?`, out.Revision, attachmentID); err != nil {
			return err
		}
		if err := q.writeDraft(ctx, out); err != nil {
			return err
		}
		out, err = q.draft(ctx, draftID)
		return err
	})
	return out, err
}

// ---- Submissions

func scanSubmission(scan scan) (s domain.Submission, err error) {
	var approved domain.Actor
	var retry, created, updated int64
	err = scan(&s.ID, &s.MailboxID, &s.DraftID, &s.SenderIdentityID, &s.ConnectionID, &s.SubmittedBy.Kind, &s.SubmittedBy.ID, &s.SubmittedBy.Issuer,
		&approved.Kind, &approved.ID, &approved.Issuer, &s.SnapshotHash, &s.State, &s.FailureReason, &retry, &s.DeliveryID, &s.Revision, &created, &updated)
	if approved.ID != "" {
		s.ApprovedBy = &approved
	}
	s.RetryAfter, s.CreatedAt, s.UpdatedAt = at(retry), at(created), at(updated)
	return s, notFound(err)
}

func (q querier) submission(ctx context.Context, id string) (domain.Submission, error) {
	s, err := scanSubmission(q.row(ctx, `SELECT id, mailbox_id, draft_id, sender_identity_id, connection_id, submitted_kind, submitted_id, submitted_issuer,
		approved_kind, approved_id, approved_issuer, snapshot_hash, state, failure_reason, retry_after, delivery_id, revision, created_at, updated_at FROM submissions WHERE id = ?`, id).Scan)
	if err != nil {
		return s, err
	}
	s.Recipients, err = all(ctx, q, func(scan scan) (r domain.Recipient, err error) {
		var updated int64
		err = scan(&r.Address, &r.Header, &r.State, &r.FailureReason, &updated)
		r.UpdatedAt = at(updated)
		return r, err
	}, `SELECT address, header_kind, state, failure_reason, updated_at FROM submission_recipients WHERE submission_id = ? ORDER BY position`, id)
	return s, err
}

// over reports whether n more would pass a cap.
func over(used int64, n int, limit *int64) bool { return limit != nil && used+int64(n) > *limit }

// Submit implements domain.SubmissionStore.
func (s *Store) Submit(ctx context.Context, in domain.Submit, t time.Time) (out domain.Submission, err error) {
	if err := domain.CheckIdempotencyKey(in.IdempotencyKey); err != nil {
		return out, err
	}
	sub := in.Submission
	err = s.tx(ctx, func(q querier) error {
		// The key belongs to the caller and the draft.
		by := sub.SubmittedBy
		scope := scopeOf("submit", string(by.Kind), by.Issuer, by.ID, sub.DraftID)
		recorded, repeat, err := q.recorded(ctx, domain.IdempotencyRecord{Scope: scope, Key: in.IdempotencyKey, RequestHash: in.RequestHash})
		if err != nil {
			return err
		}
		if repeat {
			out, err = q.submission(ctx, recorded.ResultID)
			return err
		}
		d, err := inMailbox(q.draft(ctx, sub.DraftID))(sub.MailboxID)
		if err != nil {
			return err
		}
		if d.Status == domain.DraftSubmitted {
			return domain.ErrStateConflict
		}
		if err := domain.CheckRevision(in.ExpectedRevision, d.Revision); err != nil {
			return err
		}
		n := len(sub.Recipients)
		if n == 0 {
			return domain.Invalid("to", "the draft has no recipients")
		}
		mailbox, err := q.usage(ctx, mailboxOwner+sub.MailboxID, t)
		if err != nil {
			return err
		}
		connection, err := q.usage(ctx, connectionOwner+sub.ConnectionID, t)
		if err != nil {
			return err
		}
		if over(mailbox.Hour, n, in.Limits.HourlyCap) || over(mailbox.Day, n, in.Limits.DailyCap) ||
			over(connection.Day, n, in.DailyCap) || over(connection.Month, n, in.MonthlyCap) {
			return domain.ErrQuotaExhausted
		}
		if err := errors.Join(q.reserve(ctx, mailboxOwner+sub.MailboxID, n, t), q.reserve(ctx, connectionOwner+sub.ConnectionID, n, t)); err != nil {
			return err
		}
		d.Status = domain.DraftSubmitted
		d.Revision++
		if err := q.writeDraft(ctx, d); err != nil {
			return err
		}
		id := newID("sub")
		var approved domain.Actor
		if sub.ApprovedBy != nil {
			approved = *sub.ApprovedBy
		}
		if err := q.exec(ctx, `INSERT INTO submissions (id, mailbox_id, draft_id, sender_identity_id, connection_id, submitted_kind, submitted_id, submitted_issuer, approved_kind, approved_id, approved_issuer,
			snapshot_hash, state, failure_reason, retry_after, delivery_id, revision, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, '', 1, ?, ?)`,
			id, sub.MailboxID, sub.DraftID, sub.SenderIdentityID, sub.ConnectionID, by.Kind, by.ID, by.Issuer, approved.Kind, approved.ID, approved.Issuer,
			sub.SnapshotHash, domain.SubmissionQueued, ms(t), ms(t)); err != nil {
			return err
		}
		for i, r := range sub.Recipients {
			if err := q.exec(ctx, `INSERT INTO submission_recipients (submission_id, address, header_kind, position, state, failure_reason, updated_at) VALUES (?, ?, ?, ?, ?, '', ?)`,
				id, r.Address, r.Header, i, domain.RecipientQueued, ms(t)); err != nil {
				return err
			}
		}
		if err := q.exec(ctx, `INSERT INTO outbox (submission_id, attempts, not_before, leased_until) VALUES (?, 0, ?, 0)`, id, ms(t)); err != nil {
			return err
		}
		if err := q.record(ctx, domain.IdempotencyRecord{Scope: scope, Key: in.IdempotencyKey, RequestHash: in.RequestHash, ResultID: id}); err != nil {
			return err
		}
		if err := q.event(ctx, sub.MailboxID, domain.EventSubmissionCreated, id, 1); err != nil {
			return err
		}
		out, err = q.submission(ctx, id)
		return err
	})
	return out, err
}

// scopeOf joins parts so that no two lists of parts give the same scope.
func scopeOf(parts ...string) string {
	sum := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(sum, "%d:%s", len(p), p) // never fails
	}
	return parts[0] + ":" + hex.EncodeToString(sum.Sum(nil))
}

// Submission implements domain.SubmissionStore.
func (s *Store) Submission(ctx context.Context, mailboxID, id string) (domain.Submission, error) {
	out, err := s.reader().submission(ctx, id)
	if err == nil && out.MailboxID != mailboxID {
		return domain.Submission{}, domain.ErrNotFound
	}
	return out, err
}

// UpdateSubmission implements domain.SubmissionStore. Recipients can't be added.
func (s *Store) UpdateSubmission(ctx context.Context, id string, next func(domain.Submission) (domain.Submission, error)) (out domain.Submission, err error) {
	err = s.tx(ctx, func(q querier) error {
		before, err := q.submission(ctx, id)
		if err != nil {
			return err
		}
		shown := before
		shown.Recipients = slices.Clone(before.Recipients)
		if out, err = next(shown); err != nil || out.Revision == before.Revision {
			return err
		}
		out.UpdatedAt = now()
		if err := q.exec(ctx, `UPDATE submissions SET state = ?, failure_reason = ?, retry_after = ?, delivery_id = ?, revision = ?, updated_at = ? WHERE id = ?`,
			out.State, out.FailureReason, ms(out.RetryAfter), out.DeliveryID, out.Revision, ms(out.UpdatedAt), id); err != nil {
			return err
		}
		for _, r := range out.Recipients {
			if slices.Contains(before.Recipients, r) {
				continue
			}
			if err := q.execOne(ctx, `UPDATE submission_recipients SET state = ?, failure_reason = ?, updated_at = ? WHERE submission_id = ? AND address = ?`,
				r.State, r.FailureReason, ms(r.UpdatedAt), id, r.Address); err != nil {
				return err
			}
		}
		return q.event(ctx, out.MailboxID, domain.EventSubmissionUpdated, id, out.Revision)
	})
	return out, err
}

// ClaimOutbox implements domain.SubmissionStore.
func (s *Store) ClaimOutbox(ctx context.Context, t, until time.Time, limit int) (out []domain.OutboxEntry, err error) {
	err = s.tx(ctx, func(q querier) error {
		out, err = all(ctx, q, func(scan scan) (e domain.OutboxEntry, err error) {
			var notBefore int64
			err = scan(&e.SubmissionID, &e.Attempts, &notBefore)
			e.NotBefore, e.LeasedUntil = at(notBefore), at(ms(until))
			e.Attempts++
			return e, err
		}, `SELECT submission_id, attempts, not_before FROM outbox WHERE not_before <= ? AND leased_until <= ? ORDER BY not_before, submission_id LIMIT ?`, ms(t), ms(t), limit)
		if err != nil {
			return err
		}
		for _, e := range out {
			if err := q.execOne(ctx, `UPDATE outbox SET attempts = ?, leased_until = ? WHERE submission_id = ?`, e.Attempts, ms(until), e.SubmissionID); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// RetryOutbox implements domain.SubmissionStore.
func (s *Store) RetryOutbox(ctx context.Context, id string, notBefore time.Time) error {
	return s.tx(ctx, func(q querier) error {
		return q.execOne(ctx, `UPDATE outbox SET not_before = ?, leased_until = 0 WHERE submission_id = ?`, ms(notBefore), id)
	})
}

// FinishOutbox implements domain.SubmissionStore.
func (s *Store) FinishOutbox(ctx context.Context, id string) error {
	return s.tx(ctx, func(q querier) error { return q.execOne(ctx, `DELETE FROM outbox WHERE submission_id = ?`, id) })
}

// ---- Quarantine, events, idempotency and policy

const quarantineQuery = `SELECT id, connection_id, reason, object_key, received_at, size_bytes, claimed_recipients, retention_expires_at, revision FROM quarantine `

func scanQuarantined(scan scan) (i domain.QuarantinedItem, err error) {
	var received, expires int64
	err = scan(&i.ID, &i.ConnectionID, &i.Reason, &i.ObjectKey, &received, &i.SizeBytes, &i.ClaimedRecipients, &expires, &i.Revision)
	i.ReceivedAt, i.RetentionExpiresAt = at(received), at(expires)
	return i, notFound(err)
}

// Quarantine implements domain.QuarantineStore.
func (s *Store) Quarantine(ctx context.Context, i domain.QuarantinedItem) (out domain.QuarantinedItem, err error) {
	id := newID("qua")
	err = s.tx(ctx, func(q querier) error {
		if err := q.exec(ctx, `INSERT INTO quarantine (id, connection_id, reason, object_key, received_at, size_bytes, claimed_recipients, retention_expires_at, revision) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1)`,
			id, i.ConnectionID, i.Reason, i.ObjectKey, ms(i.ReceivedAt), i.SizeBytes, i.ClaimedRecipients, ms(i.RetentionExpiresAt)); err != nil {
			return err
		}
		out, err = scanQuarantined(q.row(ctx, quarantineQuery+`WHERE id = ?`, id).Scan)
		return err
	})
	return out, err
}

// QuarantinedItem implements domain.QuarantineStore.
func (s *Store) QuarantinedItem(ctx context.Context, id string) (domain.QuarantinedItem, error) {
	return scanQuarantined(s.reader().row(ctx, quarantineQuery+`WHERE id = ?`, id).Scan)
}

// QuarantinedItems implements domain.QuarantineStore.
func (s *Store) QuarantinedItems(ctx context.Context, p domain.Page) ([]domain.QuarantinedItem, error) {
	return all(ctx, s.reader(), scanQuarantined, quarantineQuery+`WHERE id > ? ORDER BY id LIMIT ?`, p.After, p.Limit)
}

// DeleteQuarantined implements domain.QuarantineStore.
func (s *Store) DeleteQuarantined(ctx context.Context, id string, expected int64) error {
	return s.tx(ctx, func(q querier) error {
		i, err := scanQuarantined(q.row(ctx, quarantineQuery+`WHERE id = ?`, id).Scan)
		if err != nil {
			return err
		}
		if err := domain.CheckRevision(expected, i.Revision); err != nil {
			return err
		}
		return q.execOne(ctx, `DELETE FROM quarantine WHERE id = ?`, id)
	})
}

// Events implements domain.EventStore.
func (s *Store) Events(ctx context.Context, mailboxID string, after int64, limit int) ([]domain.Event, error) {
	return all(ctx, s.reader(), func(scan scan) (e domain.Event, err error) {
		var occurred int64
		err = scan(&e.Sequence, &e.MailboxID, &e.Kind, &e.ResourceID, &e.Revision, &occurred)
		e.OccurredAt = at(occurred)
		return e, err
	}, `SELECT sequence, mailbox_id, kind, resource_id, revision, occurred_at FROM events WHERE mailbox_id = ? AND sequence > ? ORDER BY sequence LIMIT ?`, mailboxID, after, limit)
}

func (q querier) recorded(ctx context.Context, r domain.IdempotencyRecord) (domain.IdempotencyRecord, bool, error) {
	found := r
	err := q.row(ctx, `SELECT request_hash, result_id FROM idempotency_records WHERE scope = ? AND key = ?`, r.Scope, r.Key).Scan(&found.RequestHash, &found.ResultID)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err == nil && found.RequestHash != r.RequestHash {
		err = domain.ErrIdempotencyConflict
	}
	return found, err == nil, err
}

func (q querier) record(ctx context.Context, r domain.IdempotencyRecord) error {
	return q.exec(ctx, `INSERT INTO idempotency_records (scope, key, request_hash, result_id, created_at) VALUES (?, ?, ?, ?, ?)`, r.Scope, r.Key, r.RequestHash, r.ResultID, ms(now()))
}

// Record implements domain.IdempotencyStore.
func (s *Store) Record(ctx context.Context, r domain.IdempotencyRecord) (out domain.IdempotencyRecord, repeat bool, err error) {
	err = s.tx(ctx, func(q querier) error {
		if out, repeat, err = q.recorded(ctx, r); err != nil || repeat {
			return err
		}
		return q.record(ctx, r)
	})
	return out, repeat, err
}

const policyQuery = `SELECT revision, sha256, created_by, note, created_at, rolled_back_from, hujson FROM policy_revisions `

func scanPolicy(scan scan) (p domain.PolicyRevision, err error) {
	var created int64
	err = scan(&p.Revision, &p.SHA256, &p.CreatedBy, &p.Note, &created, &p.RolledBackFrom, &p.HuJSON)
	p.CreatedAt = at(created)
	return p, notFound(err)
}

// CurrentPolicy implements domain.PolicyStore.
func (s *Store) CurrentPolicy(ctx context.Context) (domain.PolicyRevision, error) {
	return scanPolicy(s.reader().row(ctx, policyQuery+`ORDER BY revision DESC LIMIT 1`).Scan)
}

// PolicyRevision implements domain.PolicyStore.
func (s *Store) PolicyRevision(ctx context.Context, revision int64) (domain.PolicyRevision, error) {
	return scanPolicy(s.reader().row(ctx, policyQuery+`WHERE revision = ?`, revision).Scan)
}

// PolicyRevisions implements domain.PolicyStore.
func (s *Store) PolicyRevisions(ctx context.Context, before int64, limit int) ([]domain.PolicyRevision, error) {
	where, args := ``, []any{}
	if before > 0 {
		where, args = `WHERE revision < ? `, append(args, before)
	}
	return all(ctx, s.reader(), scanPolicy, policyQuery+where+`ORDER BY revision DESC LIMIT ?`, append(args, limit)...)
}

// SavePolicy implements domain.PolicyStore.
func (s *Store) SavePolicy(ctx context.Context, base *int64, next domain.PolicyRevision) (domain.PolicyRevision, error) {
	sum := sha256.Sum256([]byte(next.HuJSON))
	next.SHA256, next.CreatedAt = hex.EncodeToString(sum[:]), now()
	err := s.tx(ctx, func(q querier) error {
		var current int64
		if err := q.row(ctx, `SELECT COALESCE(MAX(revision), 0) FROM policy_revisions`).Scan(&current); err != nil {
			return err
		}
		if base != nil && *base != current {
			return domain.ErrRevisionConflict
		}
		next.Revision = current + 1
		return q.exec(ctx, `INSERT INTO policy_revisions (revision, sha256, created_by, note, created_at, rolled_back_from, hujson) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			next.Revision, next.SHA256, next.CreatedBy, next.Note, ms(next.CreatedAt), next.RolledBackFrom, next.HuJSON)
	})
	return next, err
}
