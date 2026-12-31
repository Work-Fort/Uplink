// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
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
		err = scan(&a.ID, &a.ObjectKey, &a.ObjectVersion, &a.Filename, &a.MediaType, &a.SizeBytes, &a.SHA256, &a.Removed)
		return a, err
	}, `SELECT id, object_key, object_version, filename, media_type, size_bytes, sha256, removed FROM attachments WHERE owner_id = ? ORDER BY position`, ownerID)
}

// Deliver implements domain.DeliveryStore.
func (s *Store) Deliver(ctx context.Context, c domain.MessageContent, to []domain.Delivery) (out []domain.Delivery, err error) {
	err = s.tx(ctx, func(q querier) error {
		out, err = q.deliver(ctx, c, to)
		return err
	})
	return out, err
}

// searchable is text to search in. Words never match across two parts.
func searchable(parts ...string) string { return strings.ToLower(strings.Join(parts, "\n")) }

func addressTexts(lists ...[]domain.EmailAddress) (out []string) {
	for _, a := range slices.Concat(lists...) {
		out = append(out, a.Address, a.DisplayName)
	}
	return out
}

// receipt notes that a message of a provider reached a destination, and reports
// whether it did before.
func (q querier) receipt(ctx context.Context, from domain.InboundSource, destination string) (repeat bool, err error) {
	if from.MessageID == "" {
		return false, nil
	}
	n, err := q.count(ctx, `SELECT 1 FROM inbound_receipts WHERE connection_id = ? AND message_id = ? AND destination = ?`, from.ConnectionID, from.MessageID, destination)
	if err != nil || n > 0 {
		return n > 0, err
	}
	return false, q.exec(ctx, `INSERT INTO inbound_receipts (connection_id, message_id, destination, created_at) VALUES (?, ?, ?, ?)`,
		from.ConnectionID, from.MessageID, destination, ms(now()))
}

func (q querier) deliver(ctx context.Context, c domain.MessageContent, to []domain.Delivery) ([]domain.Delivery, error) {
	c.ID, c.CreatedAt = newID("msg"), now()
	var out []domain.Delivery
	for _, d := range to {
		repeat, err := q.receipt(ctx, d.Source, d.MailboxID)
		if err != nil {
			return nil, err
		}
		if !repeat {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	// Only what every mailbox with the message may see. Bcc is with its delivery.
	texts := append(addressTexts([]domain.EmailAddress{c.From}, c.ReplyTo, c.To, c.Cc), c.Subject, c.BodyText)
	for _, f := range c.Attachments {
		texts = append(texts, f.Filename)
	}
	size := len(c.Subject) + len(c.BodyText) + len(c.BodyHTML) + len(c.Blocks)
	if err := q.exec(ctx, `INSERT INTO message_contents (id, from_address, reply_to, to_addresses, cc_addresses, subject, body_text, body_blocks, has_html, spf, dkim, dmarc, sent_at, created_at, size_bytes, search_text, message_id, body_html)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, toJSON([]domain.EmailAddress{c.From}), toJSON(c.ReplyTo), toJSON(c.To), toJSON(c.Cc), c.Subject, c.BodyText,
		c.Blocks, c.HasHTML, c.SPF, c.DKIM, c.DMARC, ms(c.SentAt), ms(c.CreatedAt), size, searchable(texts...), c.MessageID, c.BodyHTML); err != nil {
		return nil, err
	}
	for _, f := range c.Attachments {
		if err := q.exec(ctx, `DELETE FROM garbage WHERE object_key = ?`, f.ObjectKey); err != nil {
			return nil, err
		}
	}
	for i := range out {
		d := &out[i]
		d.ID, d.ContentID, d.Revision = newID("dlv"), c.ID, 1
		if d.ThreadKey == "" {
			d.ThreadKey = newID("thr")
		}
		d.Attachments = nil
		var from domain.ImportProvenance
		if d.Import != nil {
			from = *d.Import
		}
		for _, file := range c.Attachments {
			d.Attachments = append(d.Attachments, domain.Attachment{ID: newID("att"), StoredObject: file})
		}
		if err := q.exec(ctx, `INSERT INTO deliveries (id, mailbox_id, content_id, thread_key, direction, folder, is_read, is_starred, is_important, labels, bcc_addresses, submission_id, received_at, revision, search_text,
			inbound_provenance, import_binding_id, import_connection_id, import_protocol, import_account_label, import_folder)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, d.ID, d.MailboxID, d.ContentID, d.ThreadKey, d.Direction, d.Folder, d.Read, d.Starred, d.Important, toJSON(d.Labels),
			toJSON(d.Bcc), d.SubmissionID, ms(d.ReceivedAt), d.Revision, searchable(append(addressTexts(d.Bcc), d.Labels...)...),
			d.Provenance, from.BindingID, from.ConnectionID, from.Protocol, from.AccountLabel, from.Folder); err != nil {
			return nil, err
		}
		if err := q.addAttachments(ctx, d.ID, 0, d.Attachments); err != nil {
			return nil, err
		}
		if err := q.event(ctx, d.MailboxID, domain.EventDeliveryCreated, d.ID, d.Revision); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// likeEscape: the escape character is one that both databases take as it is.
var likeEscape = strings.NewReplacer("~", "~~", "%", "~%", "_", "~_")

func contains(text string) string { return "%" + likeEscape.Replace(text) + "%" }

// Deliveries implements domain.DeliveryStore.
func (s *Store) Deliveries(ctx context.Context, f domain.DeliveryFilter, p domain.Page) ([]domain.DeliverySummary, error) {
	where, args := `d.mailbox_id = ?`, []any{f.MailboxID}
	and := func(condition string, values ...any) { where, args = where+` AND `+condition, append(args, values...) }
	if f.Folder != "" {
		and(`d.folder = ?`, f.Folder)
	} else {
		and(`d.folder <> 'TRASH'`)
	}
	if p.After != "" {
		and(`d.id < ?`, p.After)
	}
	if f.Unread {
		and(`NOT d.is_read`)
	}
	if f.Starred {
		and(`d.is_starred`)
	}
	if f.Important {
		and(`d.is_important`)
	}
	if f.Label != "" {
		and(`d.labels LIKE ? ESCAPE '~'`, contains(strings.Trim(toJSON([]string{f.Label}), "[]")))
	}
	for _, w := range f.Words {
		and(`(c.search_text LIKE ? ESCAPE '~' OR d.search_text LIKE ? ESCAPE '~')`, contains(w), contains(w))
	}
	return all(ctx, s.reader(), func(scan scan) (d domain.DeliverySummary, err error) {
		var labels, from, to string
		var received, sent int64
		if err := scan(&d.ID, &d.MailboxID, &d.ThreadKey, &d.Direction, &d.Folder, &d.Read, &d.Starred, &d.Important, &labels, &received, &d.Revision, &from, &to, &d.Subject, &d.Snippet, &sent, &d.Provenance, &d.AttachmentCount); err != nil {
			return d, err
		}
		d.Snippet = domain.Snippet(d.Snippet)
		d.ReceivedAt, d.SentAt = at(received), at(sent)
		if d.Labels, err = fromJSON[string](labels); err != nil {
			return d, err
		}
		var sender []domain.EmailAddress
		err = addressLists(map[*[]domain.EmailAddress]string{&sender: from, &d.To: to})
		if len(sender) == 1 {
			d.From = sender[0]
		}
		return d, err
	}, `SELECT d.id, d.mailbox_id, d.thread_key, d.direction, d.folder, d.is_read, d.is_starred, d.is_important, d.labels, d.received_at, d.revision, c.from_address, c.to_addresses, c.subject, SUBSTR(c.body_text, 1, ?), c.sent_at, d.inbound_provenance,
		(SELECT COUNT(*) FROM attachments a WHERE a.owner_id = d.id) FROM deliveries d JOIN message_contents c ON c.id = d.content_id WHERE `+where+` ORDER BY d.id DESC LIMIT ?`, slices.Concat([]any{domain.SnippetSource}, args, []any{p.Limit})...)
}

func (q querier) delivery(ctx context.Context, mailboxID, id string) (d domain.Delivery, err error) {
	var labels, bcc string
	var received int64
	var from domain.ImportProvenance
	if err := q.row(ctx, `SELECT id, mailbox_id, content_id, thread_key, direction, folder, is_read, is_starred, is_important, labels, bcc_addresses, submission_id, received_at, revision,
		inbound_provenance, import_binding_id, import_connection_id, import_protocol, import_account_label, import_folder FROM deliveries WHERE id = ? AND mailbox_id = ?`, id, mailboxID).Scan(&d.ID, &d.MailboxID, &d.ContentID, &d.ThreadKey, &d.Direction, &d.Folder, &d.Read, &d.Starred, &d.Important,
		&labels, &bcc, &d.SubmissionID, &received, &d.Revision,
		&d.Provenance, &from.BindingID, &from.ConnectionID, &from.Protocol, &from.AccountLabel, &from.Folder); err != nil {
		return d, notFound(err)
	}
	d.ReceivedAt = at(received)
	if d.Provenance == domain.InboxImported {
		d.Import = &from
	}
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
	var from, replyTo, to, cc string
	var sent, created int64
	if err := q.row(ctx, `SELECT id, from_address, reply_to, to_addresses, cc_addresses, subject, body_text, body_blocks, has_html, spf, dkim, dmarc, sent_at, created_at, message_id, body_html
		FROM message_contents WHERE id = ?`, d.ContentID).Scan(&c.ID, &from, &replyTo, &to, &cc, &c.Subject, &c.BodyText, &c.Blocks, &c.HasHTML, &c.SPF, &c.DKIM, &c.DMARC, &sent, &created, &c.MessageID, &c.BodyHTML); err != nil {
		return d, c, notFound(err)
	}
	c.SentAt, c.CreatedAt = at(sent), at(created)
	for _, a := range d.Attachments {
		c.Attachments = append(c.Attachments, a.StoredObject)
	}
	sender, err := fromJSON[domain.EmailAddress](from)
	if err == nil && len(sender) == 1 {
		c.From = sender[0]
	}
	err = errors.Join(err, addressLists(map[*[]domain.EmailAddress]string{&c.ReplyTo: replyTo, &c.To: to, &c.Cc: cc}))
	return d, c, err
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
		if out, err = next(before); err != nil {
			return err
		}
		if decided := out.SenderImportant; decided != nil {
			out.SenderImportant = nil
			if err := q.decideSender(ctx, before, *decided); err != nil {
				return err
			}
		}
		if out.Revision == before.Revision {
			return nil
		}
		if err := q.exec(ctx, `UPDATE deliveries SET folder = ?, is_read = ?, is_starred = ?, is_important = ?, labels = ?, search_text = ?, revision = ? WHERE id = ?`,
			out.Folder, out.Read, out.Starred, out.Important, toJSON(out.Labels), searchable(append(addressTexts(before.Bcc), out.Labels...)...), out.Revision, id); err != nil {
			return err
		}
		return q.event(ctx, mailboxID, domain.EventDeliveryUpdated, id, out.Revision)
	})
	return out, err
}

// decideSender keeps what a person said of the sender of d. A message without a
// proper address decides nothing.
func (q querier) decideSender(ctx context.Context, d domain.Delivery, important bool) error {
	var raw string
	if err := q.row(ctx, `SELECT from_address FROM message_contents WHERE id = ?`, d.ContentID).Scan(&raw); err != nil {
		return notFound(err)
	}
	from, err := fromJSON[domain.EmailAddress](raw)
	if err != nil || len(from) != 1 {
		return err
	}
	address, _, err := domain.NormalizeAddress("from", from[0].Address)
	if err != nil {
		return nil //nolint:nilerr // no later mail can be matched to it
	}
	return q.exec(ctx, `INSERT INTO sender_importance (mailbox_id, address, is_important) VALUES (?, ?, ?)
		ON CONFLICT (mailbox_id, address) DO UPDATE SET is_important = excluded.is_important`, d.MailboxID, address, important)
}

// Correspondence implements domain.DeliveryStore.
func (s *Store) Correspondence(ctx context.Context, mailboxID, sender, threadKey string, references []string) (c domain.Correspondence, err error) {
	q := s.reader()
	if sender != "" {
		var important bool
		err := q.row(ctx, `SELECT is_important FROM sender_importance WHERE mailbox_id = ? AND address = ?`, mailboxID, sender).Scan(&important)
		if err == nil {
			c.SenderImportant = &important
		} else if !errors.Is(err, sql.ErrNoRows) {
			return c, err
		}
		// Only what a provider took has a delivery.
		n, err := q.count(ctx, `SELECT 1 FROM submission_recipients r JOIN submissions s ON s.id = r.submission_id
			WHERE r.address = ? AND s.mailbox_id = ? AND s.delivery_id <> '' LIMIT 1`, sender, mailboxID)
		if err != nil {
			return c, err
		}
		c.WroteToSender = n > 0
	}
	threads, args := `SELECT CAST(? AS TEXT)`, []any{mailboxID, threadKey}
	if len(references) > 0 {
		// The threads of the messages that it answers, whatever theirs start with.
		threads += ` UNION SELECT a.thread_key FROM message_contents c JOIN deliveries a ON a.content_id = c.id
			WHERE a.mailbox_id = ? AND c.message_id IN (?` + strings.Repeat(`, ?`, len(references)-1) + `)`
		args = append(args, mailboxID)
		for _, id := range references {
			args = append(args, id)
		}
	}
	n, err := q.count(ctx, `SELECT 1 FROM deliveries WHERE mailbox_id = ? AND direction = 'OUTBOUND' AND thread_key IN (`+threads+`) LIMIT 1`, args...)
	c.WroteInThread = n > 0
	return c, err
}

// ---- Drafts

func (q querier) drafts(ctx context.Context, where string, args ...any) ([]domain.Draft, error) {
	out, err := all(ctx, q, func(scan scan) (d domain.Draft, err error) {
		var replyTo, to, cc, bcc string
		var created, updated int64
		if err := scan(&d.ID, &d.MailboxID, &d.Author.Kind, &d.Author.ID, &d.Author.Issuer, &d.SenderIdentityID, &replyTo, &to, &cc, &bcc, &d.Subject, &d.BodyText, &d.BodyHTML,
			&d.InReplyTo, &d.Status, &d.Revision, &created, &updated, &d.From.Address, &d.From.DisplayName, &d.SenderReplyTo); err != nil {
			return d, err
		}
		d.CreatedAt, d.UpdatedAt = at(created), at(updated)
		err = addressLists(map[*[]domain.EmailAddress]string{&d.ReplyTo: replyTo, &d.To: to, &d.Cc: cc, &d.Bcc: bcc})
		return d, err
	}, `SELECT d.id, d.mailbox_id, d.author_kind, d.author_id, d.author_issuer, d.sender_identity_id, d.reply_to, d.to_addresses, d.cc_addresses, d.bcc_addresses, d.subject, d.body_text, d.body_html,
		d.in_reply_to, d.status, d.revision, d.created_at, d.updated_at,
		CASE WHEN d.status = 'SUBMITTED' THEN d.frozen_address ELSE COALESCE(s.address, '') END,
		CASE WHEN d.status = 'SUBMITTED' THEN d.frozen_name ELSE COALESCE(s.display_name, '') END,
		CASE WHEN d.status = 'SUBMITTED' THEN d.frozen_reply_to ELSE COALESCE(s.reply_to_address, '') END
		FROM drafts d LEFT JOIN sender_identities s ON s.id = d.sender_identity_id `+where, args...)
	for i := range out {
		if err == nil {
			out[i].Attachments, err = q.attachments(ctx, out[i].ID)
		}
	}
	return out, err
}

func (q querier) draft(ctx context.Context, id string) (domain.Draft, error) {
	found, err := q.drafts(ctx, `WHERE d.id = ?`, id)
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
	if err := q.exec(ctx, `UPDATE drafts SET sender_identity_id = ?, reply_to = ?, to_addresses = ?, cc_addresses = ?, bcc_addresses = ?, subject = ?, body_text = ?, body_html = ?, in_reply_to = ?, status = ?, revision = ?, updated_at = ? WHERE id = ?`,
		d.SenderIdentityID, toJSON(d.ReplyTo), toJSON(d.To), toJSON(d.Cc), toJSON(d.Bcc), d.Subject, d.BodyText, d.BodyHTML, d.InReplyTo, d.Status, d.Revision, ms(now()), d.ID); err != nil {
		return err
	}
	return q.event(ctx, d.MailboxID, domain.EventDraftUpdated, d.ID, d.Revision)
}

// checkDraft: a draft uses an identity, and answers a delivery, of its own mailbox.
func (q querier) checkDraft(ctx context.Context, d domain.Draft) error {
	i, err := q.sender(ctx, d.SenderIdentityID)
	if errors.Is(err, domain.ErrNotFound) || err == nil && i.MailboxID != d.MailboxID {
		return domain.Invalid("sender_identity_id", "the mailbox has no such sender")
	}
	if err != nil || d.InReplyTo == "" {
		return err
	}
	n, err := q.count(ctx, `SELECT 1 FROM deliveries WHERE id = ? AND mailbox_id = ?`, d.InReplyTo, d.MailboxID)
	if err == nil && n == 0 {
		err = domain.Invalid("in_reply_to_delivery_id", "the mailbox has no such delivery")
	}
	return err
}

// Drafts implements domain.DraftStore. A page starts after the time and the ID of
// the last draft before it.
func (s *Store) Drafts(ctx context.Context, mailboxID string, status domain.DraftStatus, p domain.Page) ([]domain.Draft, error) {
	where, args := `WHERE d.mailbox_id = ?`, []any{mailboxID}
	if status != "" {
		where, args = where+` AND d.status = ?`, append(args, status)
	}
	if p.After != "" {
		updated, id, _ := strings.Cut(p.After, " ")
		n, err := strconv.ParseInt(updated, 10, 64)
		if err != nil {
			return nil, domain.Invalid("page_token", "it isn't one for this list")
		}
		where, args = where+` AND (d.updated_at < ? OR d.updated_at = ? AND d.id < ?)`, append(args, n, n, id)
	}
	return s.reader().drafts(ctx, where+` ORDER BY d.updated_at DESC, d.id DESC LIMIT ?`, append(args, p.Limit)...)
}

// CreateDraft implements domain.DraftStore.
func (s *Store) CreateDraft(ctx context.Context, d domain.Draft) (out domain.Draft, err error) {
	id, created := newID("drf"), ms(now())
	err = s.tx(ctx, func(q querier) error {
		if err := q.checkDraft(ctx, d); err != nil {
			return err
		}
		if err := q.exec(ctx, `INSERT INTO drafts (id, mailbox_id, author_kind, author_id, author_issuer, sender_identity_id, reply_to, to_addresses, cc_addresses, bcc_addresses, subject, body_text, body_html, in_reply_to, status, revision, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`, id, d.MailboxID, d.Author.Kind, d.Author.ID, d.Author.Issuer, d.SenderIdentityID, toJSON(d.ReplyTo), toJSON(d.To),
			toJSON(d.Cc), toJSON(d.Bcc), d.Subject, d.BodyText, d.BodyHTML, d.InReplyTo, domain.DraftEditing, created, created); err != nil {
			return err
		}
		if err := q.event(ctx, d.MailboxID, domain.EventDraftCreated, id, 1); err != nil {
			return err
		}
		out, err = q.draft(ctx, id)
		return err
	})
	return out, err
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
		if err := q.checkDraft(ctx, out); err != nil {
			return err
		}
		for _, a := range before.Attachments {
			if !slices.ContainsFunc(out.Attachments, func(b domain.Attachment) bool { return a.ID == b.ID }) {
				if err := q.removeFile(ctx, a); err != nil {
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
		for _, a := range d.Attachments {
			if err := q.removeFile(ctx, a); err != nil {
				return err
			}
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
	u.ObjectKey = "uploads/" + u.AttachmentID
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
		// What is uploaded there is only ever copied, so it is garbage in any case
		// once nobody can write it any more.
		if err := q.expect(ctx, u.ObjectKey, u.ExpiresAt.Add(uploadGrace)); err != nil {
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
func (s *Store) FinalizeUpload(ctx context.Context, draftID, attachmentID, objectKey, objectVersion string, t time.Time) (out domain.Draft, err error) {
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
		// The object is still there, and from now on it isn't garbage.
		if err := q.execOne(ctx, `DELETE FROM garbage WHERE object_key = ? AND not_before > ?`, objectKey, ms(t)); errors.Is(err, domain.ErrNotFound) {
			return domain.ErrStateConflict
		} else if err != nil {
			return err
		}
		var last sql.NullInt64
		if err := q.row(ctx, `SELECT MAX(position) FROM attachments WHERE owner_id = ?`, draftID).Scan(&last); err != nil {
			return err
		}
		file := domain.Attachment{ID: attachmentID, StoredObject: domain.StoredObject{ObjectKey: objectKey, ObjectVersion: objectVersion,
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
	var under domain.SendProvenance
	var retry, created, updated, first int64
	err = scan(&s.ID, &s.MailboxID, &s.DraftID, &s.SenderIdentityID, &s.ConnectionID, &s.SubmittedBy.Kind, &s.SubmittedBy.ID, &s.SubmittedBy.Issuer,
		&approved.Kind, &approved.ID, &approved.Issuer, &s.SnapshotHash, &s.State, &s.FailureReason, &retry, &s.DeliveryID, &s.Revision, &created, &updated, &first, &s.ProviderMessageID,
		&s.Called, &under.AuthorizationID, &under.Revision, &under.AuthorizedBy.Kind, &under.AuthorizedBy.ID, &under.AuthorizedBy.Issuer)
	if under.AuthorizationID != "" {
		s.Authorization = &under
	}
	if approved.ID != "" {
		s.ApprovedBy = &approved
	}
	s.RetryAfter, s.CreatedAt, s.UpdatedAt, s.FirstAttemptAt = at(retry), at(created), at(updated), at(first)
	return s, notFound(err)
}

func (q querier) submissions(ctx context.Context, where string, args ...any) ([]domain.Submission, error) {
	out, err := all(ctx, q, scanSubmission, `SELECT id, mailbox_id, draft_id, sender_identity_id, connection_id, submitted_kind, submitted_id, submitted_issuer,
		approved_kind, approved_id, approved_issuer, snapshot_hash, state, failure_reason, retry_after, delivery_id, revision, created_at, updated_at, first_attempt_at, provider_message_id,
		called, authorization_id, authorization_revision, authorized_kind, authorized_id, authorized_issuer FROM submissions `+where, args...)
	for i := range out {
		if err == nil {
			out[i].Recipients, err = all(ctx, q, func(scan scan) (r domain.Recipient, err error) {
				var updated int64
				err = scan(&r.Address, &r.Header, &r.State, &r.FailureReason, &updated)
				r.UpdatedAt = at(updated)
				return r, err
			}, `SELECT address, header_kind, state, failure_reason, updated_at FROM submission_recipients WHERE submission_id = ? ORDER BY position`, out[i].ID)
		}
	}
	return out, err
}

func (q querier) oneSubmission(ctx context.Context, where string, args ...any) (domain.Submission, error) {
	found, err := q.submissions(ctx, where+` ORDER BY id LIMIT 1`, args...)
	if err == nil && len(found) == 0 {
		err = domain.ErrNotFound
	}
	if err != nil {
		return domain.Submission{}, err
	}
	return found[0], nil
}

func (q querier) submission(ctx context.Context, id string) (domain.Submission, error) {
	return q.oneSubmission(ctx, `WHERE id = ?`, id)
}

// Submissions implements domain.SubmissionStore.
func (s *Store) Submissions(ctx context.Context, mailboxID string, state domain.SubmissionState, p domain.Page) ([]domain.Submission, error) {
	where, args := `WHERE mailbox_id = ?`, []any{mailboxID}
	if state != "" {
		where, args = where+` AND state = ?`, append(args, state)
	}
	if p.After != "" {
		where, args = where+` AND id < ?`, append(args, p.After)
	}
	return s.reader().submissions(ctx, where+` ORDER BY id DESC LIMIT ?`, append(args, p.Limit)...)
}

// SubmissionOf implements domain.SubmissionStore.
func (s *Store) SubmissionOf(ctx context.Context, connectionID, providerMessageID string) (domain.Submission, error) {
	if providerMessageID == "" {
		return domain.Submission{}, domain.ErrNotFound
	}
	return s.reader().oneSubmission(ctx, `WHERE connection_id = ? AND provider_message_id = ?`, connectionID, providerMessageID)
}

// submitState reads what a draft is checked against, for connectionID or, when
// that is "", the connection that the sender's domain uses.
func (q querier) submitState(ctx context.Context, d domain.Draft, connectionID string, t time.Time) (st domain.SubmitState, err error) {
	st.Draft = d
	if st.Mailbox, err = q.mailbox(ctx, d.MailboxID); err != nil {
		return st, err
	}
	// A sender or connection that is gone stays empty, which nothing can use.
	if st.Sender, err = q.sender(ctx, d.SenderIdentityID); errors.Is(err, domain.ErrNotFound) {
		return st, nil
	} else if err != nil {
		return st, err
	}
	in, err := q.domain(ctx, st.Sender.DomainID)
	if err != nil {
		return st, err
	}
	if in.Outbound.ConnectionID == "" || connectionID != "" && in.Outbound.ConnectionID != connectionID {
		return st, nil
	}
	if st.Connection, err = q.connection(ctx, in.Outbound.ConnectionID); err != nil {
		return st, err
	}
	if st.MailboxUsage, err = q.usage(ctx, mailboxOwner+d.MailboxID, t); err != nil {
		return st, err
	}
	if st.ConnectionUsage, err = q.usage(ctx, connectionOwner+st.Connection.ID, t); err != nil {
		return st, err
	}
	for _, r := range d.Recipients() {
		n, err := q.count(ctx, `SELECT 1 FROM suppressions WHERE address = ? AND (expires_at = 0 OR expires_at > ?)`, r.Address, ms(t))
		if err != nil {
			return st, err
		}
		if n > 0 {
			st.Suppressed = append(st.Suppressed, r.Address)
		}
	}
	return st, nil
}

// Submit implements domain.SubmissionStore.
func (s *Store) Submit(ctx context.Context, r domain.SubmitRequest, t time.Time, next func(domain.SubmitState) (domain.Submission, error)) (out domain.Submission, err error) {
	if err := domain.CheckIdempotencyKey(r.IdempotencyKey); err != nil {
		return out, err
	}
	err = s.tx(ctx, func(q querier) error {
		// The key belongs to the caller and the draft.
		record := domain.IdempotencyRecord{Scope: scopeOf("submit", string(r.By.Kind), r.By.Issuer, r.By.ID, r.DraftID), Key: r.IdempotencyKey, RequestHash: r.RequestHash}
		recorded, repeat, err := q.recorded(ctx, record)
		if err != nil {
			return err
		}
		if repeat {
			out, err = q.submission(ctx, recorded.ResultID)
			return err
		}
		d, err := inMailbox(q.draft(ctx, r.DraftID))(r.MailboxID)
		if err != nil {
			return err
		}
		state, err := q.submitState(ctx, d, "", t)
		if err != nil {
			return err
		}
		if state.Authorization, state.AuthorizationUsage, err = q.sendingUnder(ctx, r.AuthorizationID, t); err != nil {
			return err
		}
		sub, err := next(state)
		if err != nil {
			return err
		}
		for _, owner := range quotaOwners(sub) {
			if err := q.reserve(ctx, owner, len(sub.Recipients), t); err != nil {
				return err
			}
		}
		if err := q.exec(ctx, `UPDATE drafts SET frozen_address = ?, frozen_name = ?, frozen_reply_to = ? WHERE id = ?`, d.From.Address, d.From.DisplayName, d.SenderReplyTo, d.ID); err != nil {
			return err
		}
		d.Status = domain.DraftSubmitted
		d.Revision++
		if err := q.writeDraft(ctx, d); err != nil {
			return err
		}
		id, by := newID("sub"), sub.SubmittedBy
		var approved domain.Actor
		if sub.ApprovedBy != nil {
			approved = *sub.ApprovedBy
		}
		var under domain.SendProvenance
		if sub.Authorization != nil {
			under = *sub.Authorization
		}
		if err := q.exec(ctx, `INSERT INTO submissions (id, mailbox_id, draft_id, sender_identity_id, connection_id, submitted_kind, submitted_id, submitted_issuer, approved_kind, approved_id, approved_issuer,
			snapshot_hash, state, failure_reason, retry_after, delivery_id, revision, created_at, updated_at,
			authorization_id, authorization_revision, authorized_kind, authorized_id, authorized_issuer) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, '', 1, ?, ?, ?, ?, ?, ?, ?)`,
			id, sub.MailboxID, sub.DraftID, sub.SenderIdentityID, sub.ConnectionID, by.Kind, by.ID, by.Issuer, approved.Kind, approved.ID, approved.Issuer,
			sub.SnapshotHash, domain.SubmissionQueued, ms(t), ms(t),
			under.AuthorizationID, under.Revision, under.AuthorizedBy.Kind, under.AuthorizedBy.ID, under.AuthorizedBy.Issuer); err != nil {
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
		record.ResultID = id
		if err := q.record(ctx, record); err != nil {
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

// Dispatch implements domain.SubmissionStore.
func (s *Store) Dispatch(ctx context.Context, id string, t time.Time) (out domain.DispatchState, err error) {
	q := s.reader()
	sub, err := q.submission(ctx, id)
	if err != nil {
		return out, err
	}
	d, err := q.draft(ctx, sub.DraftID)
	if err != nil {
		return out, err
	}
	if out.SubmitState, err = q.submitState(ctx, d, sub.ConnectionID, t); err != nil {
		return out, err
	}
	out.Submission = sub
	if under := sub.Authorization; under != nil {
		if out.Authorization, out.AuthorizationUsage, err = q.sendingUnder(ctx, under.AuthorizationID, t); err != nil {
			return out, err
		}
	}
	if d.InReplyTo != "" {
		err = q.row(ctx, `SELECT d.thread_key, c.message_id FROM deliveries d JOIN message_contents c ON c.id = d.content_id WHERE d.id = ? AND d.mailbox_id = ?`,
			d.InReplyTo, d.MailboxID).Scan(&out.ThreadKey, &out.InReplyTo)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
	}
	return out, err
}

// AcceptSubmission implements domain.SubmissionStore.
func (s *Store) AcceptSubmission(ctx context.Context, id string, c domain.MessageContent, to domain.Delivery, retry time.Time, next func(domain.Submission) (domain.Submission, error)) (out domain.Submission, err error) {
	err = s.tx(ctx, func(q querier) error {
		waiting, err := q.submission(ctx, id)
		if err != nil {
			return err
		}
		if !waiting.Unanswered() || waiting.State != domain.SubmissionDispatching && waiting.State != domain.SubmissionReconciling {
			return domain.ErrStateConflict // another worker was faster
		}
		out, err = q.updateSubmission(ctx, id, func(s domain.Submission) (domain.Submission, error) {
			after, err := next(s)
			if err != nil || after.DeliveryID != "" || !after.Begun() {
				return after, err
			}
			copies, err := q.deliver(ctx, c, []domain.Delivery{to})
			if err == nil {
				after.DeliveryID = copies[0].ID
			}
			return after, err
		})
		if err != nil {
			return err
		}
		if !out.Waiting() {
			return q.exec(ctx, `DELETE FROM outbox WHERE submission_id = ?`, id)
		}
		return q.exec(ctx, `INSERT INTO outbox (submission_id, attempts, not_before, leased_until) VALUES (?, 0, ?, 0)
			ON CONFLICT (submission_id) DO UPDATE SET not_before = excluded.not_before, leased_until = 0`, id, ms(retry))
	})
	return out, err
}

// ThrottleConnection implements domain.SubmissionStore.
func (s *Store) ThrottleConnection(ctx context.Context, id string, until time.Time) error {
	return s.tx(ctx, func(q querier) error {
		return q.exec(ctx, `UPDATE provider_connections SET throttled_until = ? WHERE id = ? AND throttled_until < ?`, ms(until), id, ms(until))
	})
}

// Suppress implements domain.SubmissionStore.
func (s *Store) Suppress(ctx context.Context, address string, why domain.SuppressionReason) error {
	return s.tx(ctx, func(q querier) error {
		return q.exec(ctx, `INSERT INTO suppressions (id, address, reason, created_at, expires_at) VALUES (?, ?, ?, ?, 0)
			ON CONFLICT (address) DO UPDATE SET id = excluded.id, reason = excluded.reason, created_at = excluded.created_at, expires_at = 0 WHERE suppressions.expires_at > 0`,
			newID("spr"), address, why, ms(now()))
	})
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
		out, err = q.updateSubmission(ctx, id, next)
		return err
	})
	return out, err
}

func (q querier) updateSubmission(ctx context.Context, id string, next func(domain.Submission) (domain.Submission, error)) (domain.Submission, error) {
	before, err := q.submission(ctx, id)
	if err != nil {
		return before, err
	}
	shown := before
	shown.Recipients = slices.Clone(before.Recipients)
	out, err := next(shown)
	if err != nil || out.Revision == before.Revision {
		return out, err
	}
	if out.Authorization != nil && out.Unanswered() && !before.Unanswered() {
		// It is about to be sent. A revocation is either before this or after it.
		if under, _, err := q.sendingUnder(ctx, out.Authorization.AuthorizationID, out.CreatedAt); err != nil {
			return out, err
		} else if !out.Holds(under) {
			return out, domain.ErrAuthorizationRequired
		}
	}
	if out.State == domain.SubmissionRevoked && before.State != domain.SubmissionRevoked {
		for _, owner := range quotaOwners(before) {
			if err := q.release(ctx, owner, len(before.Recipients), before.CreatedAt); err != nil {
				return out, err
			}
		}
	}
	out.UpdatedAt = now()
	if err := q.exec(ctx, `UPDATE submissions SET state = ?, failure_reason = ?, retry_after = ?, delivery_id = ?, revision = ?, updated_at = ?, first_attempt_at = ?, provider_message_id = ?, called = ? WHERE id = ?`,
		out.State, out.FailureReason, ms(out.RetryAfter), out.DeliveryID, out.Revision, ms(out.UpdatedAt), ms(out.FirstAttemptAt), out.ProviderMessageID, out.Called, id); err != nil {
		return out, err
	}
	for _, r := range out.Recipients {
		if slices.Contains(before.Recipients, r) {
			continue
		}
		if err := q.execOne(ctx, `UPDATE submission_recipients SET state = ?, failure_reason = ?, updated_at = ? WHERE submission_id = ? AND address = ?`,
			r.State, r.FailureReason, ms(r.UpdatedAt), id, r.Address); err != nil {
			return out, err
		}
	}
	return out, q.event(ctx, out.MailboxID, domain.EventSubmissionUpdated, id, out.Revision)
}

// ClaimOutbox implements domain.SubmissionStore.
func (s *Store) ClaimOutbox(ctx context.Context, t, until time.Time, limit int) (out []domain.OutboxEntry, err error) {
	// Most of the time there is nothing, and then nobody has to wait for a lock.
	if n, err := s.reader().count(ctx, `SELECT 1 FROM outbox WHERE not_before <= ? AND leased_until <= ?`, ms(t), ms(t)); err != nil || n == 0 {
		return nil, err
	}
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

const quarantineQuery = `SELECT id, connection_id, reason, object_key, received_at, size_bytes, claimed_recipients, retention_expires_at, revision, stored_bytes, summary FROM quarantine `

func scanQuarantined(scan scan) (i domain.QuarantinedItem, err error) {
	var received, expires int64
	var summary string
	err = scan(&i.ID, &i.ConnectionID, &i.Reason, &i.ObjectKey, &received, &i.SizeBytes, &i.ClaimedRecipients, &expires, &i.Revision, &i.StoredBytes, &summary)
	i.ReceivedAt, i.RetentionExpiresAt = at(received), at(expires)
	if err == nil && summary != "" {
		err = json.Unmarshal([]byte(summary), &i.Summary)
	}
	return i, notFound(err)
}

// Quarantine implements domain.QuarantineStore.
func (s *Store) Quarantine(ctx context.Context, i domain.QuarantinedItem) (out domain.QuarantinedItem, err error) {
	err = s.tx(ctx, func(q querier) error {
		out, err = q.quarantine(ctx, i)
		return err
	})
	return out, err
}

func (q querier) quarantine(ctx context.Context, i domain.QuarantinedItem) (out domain.QuarantinedItem, err error) {
	id := newID("qua")
	repeat, err := q.receipt(ctx, domain.InboundSource{ConnectionID: i.ConnectionID, MessageID: i.ProviderMessageID}, "quarantine "+string(i.Reason))
	if err != nil || repeat {
		return out, err
	}
	var summary []byte
	if i.Summary != nil {
		if summary, err = json.Marshal(i.Summary); err != nil {
			return out, err
		}
	}
	if err := q.exec(ctx, `INSERT INTO quarantine (id, connection_id, reason, object_key, received_at, size_bytes, claimed_recipients, retention_expires_at, revision, stored_bytes, summary) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`,
		id, i.ConnectionID, i.Reason, i.ObjectKey, ms(i.ReceivedAt), i.SizeBytes, i.ClaimedRecipients, ms(i.RetentionExpiresAt), i.StoredBytes, string(summary)); err != nil {
		return out, err
	}
	if err := q.exec(ctx, `DELETE FROM garbage WHERE object_key = ?`, i.ObjectKey); err != nil {
		return out, err
	}
	return scanQuarantined(q.row(ctx, quarantineQuery+`WHERE id = ?`, id).Scan)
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
	return s.tx(ctx, func(q querier) error { return q.unquarantine(ctx, id, expected) })
}

func (q querier) unquarantine(ctx context.Context, id string, expected int64) error {
	i, err := scanQuarantined(q.row(ctx, quarantineQuery+`WHERE id = ?`, id).Scan)
	if err != nil {
		return err
	}
	if err := domain.CheckRevision(expected, i.Revision); err != nil {
		return err
	}
	if err := q.discard(ctx, i.ObjectKey, "", i.StoredBytes); err != nil {
		return err
	}
	return q.execOne(ctx, `DELETE FROM quarantine WHERE id = ?`, id)
}

// ReleaseQuarantined implements domain.QuarantineStore.
func (s *Store) ReleaseQuarantined(ctx context.Context, id string, expected int64, c domain.MessageContent, to domain.Delivery, r domain.IdempotencyRecord) error {
	return s.tx(ctx, func(q querier) error {
		if _, repeat, err := q.recorded(ctx, r); err != nil || repeat {
			return err
		}
		if err := q.unquarantine(ctx, id, expected); err != nil {
			return err
		}
		if _, err := q.deliver(ctx, c, []domain.Delivery{to}); err != nil {
			return err
		}
		return q.record(ctx, r)
	})
}

// DomainNamed implements domain.RouteStore.
func (s *Store) DomainNamed(ctx context.Context, name string) (domain.MailDomain, error) {
	q, id := s.reader(), ""
	if err := q.row(ctx, `SELECT id FROM domains WHERE name = ?`, name).Scan(&id); err != nil {
		return domain.MailDomain{}, notFound(err)
	}
	return q.domain(ctx, id)
}

// MailboxWithAddress implements domain.RouteStore.
func (s *Store) MailboxWithAddress(ctx context.Context, address string) (domain.Mailbox, error) {
	q, id := s.reader(), ""
	if err := q.row(ctx, `SELECT mailbox_id FROM mailbox_addresses WHERE address = ?`, address).Scan(&id); err != nil {
		return domain.Mailbox{}, notFound(err)
	}
	return q.mailbox(ctx, id)
}

func (q querier) eventFloor(ctx context.Context, mailboxID string) (floor int64, err error) {
	err = q.row(ctx, `SELECT COALESCE(MAX(sequence), 0) FROM event_floors WHERE mailbox_id = ?`, mailboxID).Scan(&floor)
	return floor, err
}

// Events implements domain.EventStore.
func (s *Store) Events(ctx context.Context, mailboxID string, after int64, limit int) ([]domain.Event, error) {
	q := s.reader()
	out, err := all(ctx, q, func(scan scan) (e domain.Event, err error) {
		var occurred int64
		err = scan(&e.Sequence, &e.MailboxID, &e.Kind, &e.ResourceID, &e.Revision, &occurred)
		e.OccurredAt = at(occurred)
		return e, err
	}, `SELECT sequence, mailbox_id, kind, resource_id, revision, occurred_at FROM events WHERE mailbox_id = ? AND sequence > ? ORDER BY sequence LIMIT ?`, mailboxID, after, limit)
	if err != nil || after == 0 {
		return out, err
	}
	// Read after the events, so that one that was removed meanwhile is noticed.
	floor, err := q.eventFloor(ctx, mailboxID)
	if err == nil && floor > 0 && after < floor {
		return nil, domain.ErrCursorExpired
	}
	return out, err
}

// LastEvent implements domain.EventStore.
func (s *Store) LastEvent(ctx context.Context, mailboxID string) (last int64, err error) {
	q := s.reader()
	if err := q.row(ctx, `SELECT COALESCE(MAX(sequence), 0) FROM events WHERE mailbox_id = ?`, mailboxID).Scan(&last); err != nil {
		return 0, err
	}
	floor, err := q.eventFloor(ctx, mailboxID)
	return max(last, floor), err
}

// Recorded implements domain.IdempotencyStore.
func (s *Store) Recorded(ctx context.Context, r domain.IdempotencyRecord) (domain.IdempotencyRecord, bool, error) {
	return s.reader().recorded(ctx, r)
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
