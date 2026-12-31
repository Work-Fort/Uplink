// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	linkLifetime   = 5 * time.Minute
	uploadLifetime = 15 * time.Minute
	// objectGrace is how long an object may take from being written until
	// something refers to it.
	objectGrace    = time.Hour
	maxSearchWords = 10
	maxSearchBytes = 500
)

// Authority says what a caller may do with a mailbox now.
type Authority interface {
	Rights(ctx context.Context, by domain.Caller, m *domain.Mailbox) (r domain.Rights, stale bool, err error)
}

// MailStores are the stores that mail needs.
type MailStores struct {
	Mailboxes   domain.MailboxStore
	Deliveries  domain.DeliveryStore
	Drafts      domain.DraftStore
	Submissions domain.SubmissionStore
	Garbage     domain.GarbageStore
}

// Mail reads deliveries, and writes and submits drafts.
type Mail struct {
	stores  MailStores
	auth    Authority
	objects domain.ObjectStore
	html    domain.HTMLSanitizer
	pages   *Pager
	// canSend says whether this build can send through an adapter.
	canSend func(domain.AdapterKind) bool
	now     func() time.Time
	// queued is told that a submission waits.
	queued func()
}

// NewMail returns a Mail. Without an object store there are no attachments.
func NewMail(stores MailStores, auth Authority, objects domain.ObjectStore, html domain.HTMLSanitizer, adapters domain.ProviderRegistry, pages *Pager, now func() time.Time, queued func()) *Mail {
	return &Mail{stores, auth, orMissing(objects), html, pages, func(k domain.AdapterKind) bool {
		_, ok := adapters[k].(domain.Submitter)
		return ok
	}, now, queued}
}

// rights returns the rights to a mailbox. One that the caller may neither read nor
// manage is ErrNotFound, as if it didn't exist.
func (m *Mail) rights(ctx context.Context, by domain.Caller, mailboxID string) (domain.Rights, error) {
	return rights(ctx, m.stores.Mailboxes, m.auth, by, mailboxID)
}

func rights(ctx context.Context, mailboxes domain.MailboxStore, auth Authority, by domain.Caller, mailboxID string) (domain.Rights, error) {
	box, err := mailboxes.Mailbox(ctx, mailboxID)
	if err != nil {
		return domain.Rights{}, err
	}
	r, _, err := auth.Rights(ctx, by, &box)
	if err == nil && !r.Read && !r.Manage {
		err = domain.ErrNotFound
	}
	return r, err
}

func (m *Mail) mayRead(ctx context.Context, by domain.Caller, mailboxID string) error {
	r, err := m.rights(ctx, by, mailboxID)
	if err == nil && !r.Read {
		err = domain.ErrPermissionDenied
	}
	return err
}

// ---- Deliveries

// Deliveries lists or searches the deliveries of a mailbox.
func (m *Mail) Deliveries(ctx context.Context, by domain.Caller, f domain.DeliveryFilter, search string, r PageRequest) ([]domain.DeliverySummary, string, error) {
	if err := m.mayRead(ctx, by, f.MailboxID); err != nil {
		return nil, "", err
	}
	f.Words = strings.Fields(strings.ToLower(search))
	if len(search) > maxSearchBytes || len(f.Words) > maxSearchWords {
		return nil, "", domain.Invalid("q", "it has more than %d words or %d bytes", maxSearchWords, maxSearchBytes)
	}
	if f.Label != "" {
		if err := domain.CheckLabel("label", f.Label); err != nil {
			return nil, "", err
		}
	}
	b := m.pages.bind(by, "deliveries", r.Size, f.MailboxID, string(f.Folder), f.Label, fmt.Sprint(f.Unread, f.Starred, f.Important), search)
	return page(m.pages, b, r, func(d domain.DeliverySummary) string { return d.ID }, func(p domain.Page) ([]domain.DeliverySummary, error) {
		return m.stores.Deliveries.Deliveries(ctx, f, p)
	})
}

// Delivery returns a delivery and its message.
func (m *Mail) Delivery(ctx context.Context, by domain.Caller, mailboxID, id string) (domain.Delivery, domain.MessageContent, error) {
	if err := m.mayRead(ctx, by, mailboxID); err != nil {
		return domain.Delivery{}, domain.MessageContent{}, err
	}
	return m.stores.Deliveries.Delivery(ctx, mailboxID, id)
}

// UpdateDelivery changes what belongs to the mailbox. What a person says of importance
// also counts for later mail of the sender; an agent only sorts this message.
func (m *Mail) UpdateDelivery(ctx context.Context, by domain.Caller, mailboxID, id string, p domain.DeliveryPatch) (d domain.Delivery, c domain.MessageContent, err error) {
	if err := m.mayRead(ctx, by, mailboxID); err != nil {
		return d, c, err
	}
	p.Remember = by.Kind == domain.KindUser
	d, err = m.stores.Deliveries.UpdateDelivery(ctx, mailboxID, id, func(d domain.Delivery) (domain.Delivery, error) { return d.Patched(p) })
	if err != nil {
		return d, c, err
	}
	_, c, err = m.stores.Deliveries.Delivery(ctx, mailboxID, id)
	return d, c, err
}

// Link is a short-lived link to a file. Whoever has it can use it.
type Link struct {
	URL       string
	ExpiresAt time.Time
	File      domain.Attachment
}

func (m *Mail) link(ctx context.Context, a domain.Attachment, err error) (Link, error) {
	if err != nil {
		return Link{}, err
	}
	expires := m.now().Add(linkLifetime).Truncate(time.Second)
	u, err := m.objects.SignDownload(ctx, a.StoredObject, expires)
	return Link{u, expires, a}, err
}

// DeliveryLink returns a link to an attachment of a delivery.
func (m *Mail) DeliveryLink(ctx context.Context, by domain.Caller, mailboxID, id, attachmentID string) (Link, error) {
	d, _, err := m.Delivery(ctx, by, mailboxID, id)
	if err != nil {
		return Link{}, err
	}
	a, err := d.File(attachmentID)
	return m.link(ctx, a, err)
}

// ---- Drafts

// draft returns a draft that the caller may see.
func (m *Mail) draft(ctx context.Context, by domain.Caller, mailboxID, id string) (domain.Draft, domain.Rights, error) {
	r, err := m.rights(ctx, by, mailboxID)
	if err == nil && !r.SeeDraft {
		err = domain.ErrNotFound
	}
	if err != nil {
		return domain.Draft{}, r, err
	}
	d, err := m.stores.Drafts.Draft(ctx, mailboxID, id)
	return d, r, err
}

// changeable returns a draft that the caller may change.
func (m *Mail) changeable(ctx context.Context, by domain.Caller, mailboxID, id string) (domain.Draft, error) {
	d, r, err := m.draft(ctx, by, mailboxID, id)
	if err == nil {
		err = d.MayChange(by, r)
	}
	return d, err
}

// Drafts lists the drafts of a mailbox, the last changed first.
func (m *Mail) Drafts(ctx context.Context, by domain.Caller, mailboxID string, status domain.DraftStatus, r PageRequest) ([]domain.Draft, string, error) {
	rights, err := m.rights(ctx, by, mailboxID)
	if err == nil && !rights.SeeDraft {
		err = domain.ErrPermissionDenied
	}
	if err != nil {
		return nil, "", err
	}
	return page(m.pages, m.pages.bind(by, "drafts", r.Size, mailboxID, string(status)), r,
		func(d domain.Draft) string { return fmt.Sprint(d.UpdatedAt.UnixMilli(), d.ID) },
		func(p domain.Page) ([]domain.Draft, error) { return m.stores.Drafts.Drafts(ctx, mailboxID, status, p) })
}

// Draft returns a draft.
func (m *Mail) Draft(ctx context.Context, by domain.Caller, mailboxID, id string) (domain.Draft, error) {
	d, _, err := m.draft(ctx, by, mailboxID, id)
	return d, err
}

// checked makes a content that can be stored.
func (m *Mail) checked(c *domain.DraftContent) error {
	if err := c.Validate(); err != nil {
		return err
	}
	return c.Format(m.html)
}

// CreateDraft adds a draft, whose author is the caller for good.
func (m *Mail) CreateDraft(ctx context.Context, by domain.Caller, mailboxID string, c domain.DraftContent) (domain.Draft, error) {
	r, err := m.rights(ctx, by, mailboxID)
	if err == nil && !r.Draft {
		err = domain.ErrPermissionDenied
	}
	if err == nil {
		err = m.checked(&c)
	}
	if err != nil {
		return domain.Draft{}, err
	}
	return m.stores.Drafts.CreateDraft(ctx, domain.Draft{MailboxID: mailboxID, Author: by.Actor()}.With(c))
}

// UpdateDraft replaces the content of a draft.
func (m *Mail) UpdateDraft(ctx context.Context, by domain.Caller, mailboxID, id string, expected int64, c domain.DraftContent) (domain.Draft, error) {
	if d, err := m.changeable(ctx, by, mailboxID, id); err != nil {
		return d, err
	}
	if err := m.checked(&c); err != nil {
		return domain.Draft{}, err
	}
	return m.stores.Drafts.UpdateDraft(ctx, mailboxID, id, func(d domain.Draft) (domain.Draft, error) { return d.Rewritten(expected, c) })
}

// DeleteDraft removes a draft that wasn't submitted.
func (m *Mail) DeleteDraft(ctx context.Context, by domain.Caller, mailboxID, id string, expected int64) error {
	if _, err := m.changeable(ctx, by, mailboxID, id); err != nil {
		return err
	}
	return m.stores.Drafts.DeleteDraft(ctx, mailboxID, id, expected)
}

// RequestReview takes a draft to its review.
func (m *Mail) RequestReview(ctx context.Context, by domain.Caller, mailboxID, id string, expected int64, hash string) (domain.Draft, error) {
	if d, err := m.changeable(ctx, by, mailboxID, id); err != nil {
		return d, err
	}
	return m.stores.Drafts.UpdateDraft(ctx, mailboxID, id, func(d domain.Draft) (domain.Draft, error) { return d.InReview(expected, hash) })
}

// ---- Attachments of drafts

// UploadIntent lets the caller upload one file for a draft.
func (m *Mail) UploadIntent(ctx context.Context, by domain.Caller, mailboxID, draftID string, expected int64, f domain.StoredObject) (domain.UploadIntent, domain.SignedUpload, error) {
	var none domain.SignedUpload
	d, err := m.changeable(ctx, by, mailboxID, draftID)
	if err == nil {
		err = domain.CheckUpload(f)
	}
	if err == nil && d.Status == domain.DraftSubmitted {
		err = domain.ErrStateConflict
	}
	if err != nil {
		return domain.UploadIntent{}, none, err
	}
	u, err := m.stores.Drafts.CreateUploadIntent(ctx, domain.UploadIntent{MailboxID: mailboxID, DraftID: draftID, DraftRevision: expected, Caller: by.Actor(),
		Filename: f.Filename, MediaType: f.MediaType, SizeBytes: f.SizeBytes, SHA256: f.SHA256, ExpiresAt: m.now().Add(uploadLifetime).Truncate(time.Second)})
	if err != nil {
		return u, none, err
	}
	signed, err := m.objects.SignUpload(ctx, u.ObjectKey, f, u.ExpiresAt)
	return u, signed, err
}

// objectKey names a new object. Two with the same content are separate copies.
func objectKey(sha256 string) string { return "objects/" + sha256 + "/" + rand.Text() }

// Finalize checks an upload, pins its bytes and adds it to the draft.
func (m *Mail) Finalize(ctx context.Context, by domain.Caller, mailboxID, draftID, attachmentID string, expected int64) (domain.Draft, error) {
	d, err := m.changeable(ctx, by, mailboxID, draftID)
	if err != nil {
		return d, err
	}
	u, err := m.stores.Drafts.UploadIntent(ctx, draftID, attachmentID)
	if err != nil {
		return d, err
	}
	if u.Caller != by.Actor() {
		return d, domain.ErrPermissionDenied
	}
	if err := domain.CheckRevision(expected, u.DraftRevision); err != nil {
		return d, err
	}
	now := m.now()
	switch {
	case u.Finalized: // a repeat, which needs no storage
		return m.stores.Drafts.FinalizeUpload(ctx, draftID, attachmentID, "", "", now)
	case d.Status == domain.DraftSubmitted:
		return d, domain.ErrStateConflict
	case d.Revision != u.DraftRevision:
		return d, domain.ErrRevisionConflict
	case !now.Before(u.ExpiresAt):
		return d, fmt.Errorf("%w: the upload has expired", domain.ErrStateConflict)
	}
	key := objectKey(u.SHA256)
	if err := m.stores.Garbage.ExpectObject(ctx, key, now.Add(objectGrace)); err != nil {
		return d, err
	}
	version, err := m.objects.Pin(ctx, u.ObjectKey, key, u.SizeBytes, u.SHA256)
	if err != nil {
		return d, err
	}
	// It checks the revision again, as the copy took its time.
	return m.stores.Drafts.FinalizeUpload(ctx, draftID, attachmentID, key, version, m.now())
}

// DeleteAttachment takes a file out of a draft.
func (m *Mail) DeleteAttachment(ctx context.Context, by domain.Caller, mailboxID, draftID, attachmentID string, expected int64) (domain.Draft, error) {
	if d, err := m.changeable(ctx, by, mailboxID, draftID); err != nil {
		return d, err
	}
	return m.stores.Drafts.UpdateDraft(ctx, mailboxID, draftID, func(d domain.Draft) (domain.Draft, error) { return d.Without(expected, attachmentID) })
}

// DraftLink returns a link to a finalized attachment, for whoever may see the draft.
func (m *Mail) DraftLink(ctx context.Context, by domain.Caller, mailboxID, draftID, attachmentID string) (Link, error) {
	d, err := m.Draft(ctx, by, mailboxID, draftID)
	if err != nil {
		return Link{}, err
	}
	a, err := d.File(attachmentID)
	return m.link(ctx, a, err)
}

// ---- Submissions

// SubmitDraft is what a client sends to submit a draft.
type SubmitDraft struct {
	ExpectedRevision int64
	SnapshotHash     string // may be "" for a draft that a person wrote
	IdempotencyKey   string
}

// Submit queues a draft, once.
func (m *Mail) Submit(ctx context.Context, by domain.Caller, mailboxID, draftID string, in SubmitDraft) (domain.Submission, error) {
	d, r, err := m.draft(ctx, by, mailboxID, draftID)
	if err == nil {
		err = d.MaySubmit(by, r)
	}
	if err != nil {
		return domain.Submission{}, err
	}
	hash := sha256.Sum256(fmt.Appendf(nil, "%d %s", in.ExpectedRevision, in.SnapshotHash))
	request := domain.SubmitRequest{MailboxID: mailboxID, DraftID: draftID, By: by.Actor(), IdempotencyKey: in.IdempotencyKey, RequestHash: hex.EncodeToString(hash[:])}
	return m.submit(ctx, request, func(s domain.SubmitState) (domain.Submission, error) {
		seen := in.SnapshotHash
		if seen == "" && !s.Draft.NeedsApproval() {
			seen = s.Draft.SnapshotHash() // the revision says which content that is
		}
		return s.Submission(request.By, in.ExpectedRevision, seen)
	})
}

func (m *Mail) submit(ctx context.Context, request domain.SubmitRequest, check func(domain.SubmitState) (domain.Submission, error)) (domain.Submission, error) {
	out, err := m.stores.Submissions.Submit(ctx, request, m.now(), func(s domain.SubmitState) (domain.Submission, error) {
		sub, err := check(s)
		if err == nil && !m.canSend(s.Connection.Adapter) {
			err = fmt.Errorf("%w: the mail provider can't send", domain.ErrStateConflict)
		}
		return sub, err
	})
	if err == nil {
		m.queued()
	}
	return out, err
}

// Submissions lists the submissions of a mailbox, the newest first.
func (m *Mail) Submissions(ctx context.Context, by domain.Caller, mailboxID string, state domain.SubmissionState, r PageRequest) ([]domain.Submission, string, error) {
	if err := m.mayRead(ctx, by, mailboxID); err != nil {
		return nil, "", err
	}
	return page(m.pages, m.pages.bind(by, "submissions", r.Size, mailboxID, string(state)), r, func(s domain.Submission) string { return s.ID },
		func(p domain.Page) ([]domain.Submission, error) {
			return m.stores.Submissions.Submissions(ctx, mailboxID, state, p)
		})
}

// Submission returns a submission.
func (m *Mail) Submission(ctx context.Context, by domain.Caller, mailboxID, id string) (domain.Submission, error) {
	if err := m.mayRead(ctx, by, mailboxID); err != nil {
		return domain.Submission{}, err
	}
	return m.stores.Submissions.Submission(ctx, mailboxID, id)
}
