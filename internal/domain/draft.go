// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxDraftAddresses = 1000
	maxSubject        = 900 // a header line has at most 998
)

// DraftContent is what the writer of a draft gives.
type DraftContent struct {
	SenderIdentityID string
	ReplyTo          []EmailAddress
	To               []EmailAddress
	Cc               []EmailAddress
	Bcc              []EmailAddress
	Subject          string
	BodyText         string
	BodyHTML         string // "" for plain text only
	InReplyTo        string
}

// Validate checks and normalizes it. A draft may still lack recipients.
func (c *DraftContent) Validate() error {
	if c.SenderIdentityID == "" {
		return Invalid("sender_identity_id", "it is required")
	}
	total := 0
	for _, l := range []struct {
		field string
		list  *[]EmailAddress
	}{{"reply_to", &c.ReplyTo}, {"to", &c.To}, {"cc", &c.Cc}, {"bcc", &c.Bcc}} {
		if total += len(*l.list); total > maxDraftAddresses {
			return Invalid(l.field, "the draft has more than %d addresses", maxDraftAddresses)
		}
		out := make([]EmailAddress, 0, len(*l.list))
		for _, a := range *l.list {
			address, _, err := NormalizeAddress(l.field, a.Address)
			if err != nil {
				return err
			}
			if err := checkText(l.field, a.DisplayName); err != nil {
				return err
			}
			out = append(out, EmailAddress{address, a.DisplayName})
		}
		if *l.list = out; len(out) == 0 {
			*l.list = nil
		}
	}
	if len(c.Subject) > maxSubject {
		return Invalid("subject", "it is longer than %d bytes", maxSubject)
	}
	if hasControl(c.Subject) {
		return Invalid("subject", "it has control characters")
	}
	if !utf8.ValidString(c.BodyText) || strings.ContainsRune(c.BodyText, 0) {
		return Invalid("body_text", "it isn't plain text")
	}
	if !utf8.ValidString(c.BodyHTML) || strings.ContainsRune(c.BodyHTML, 0) {
		return Invalid("body_html", "it isn't text")
	}
	return nil
}

// Format sanitizes the HTML. What has no text beside it gets that of the HTML, so
// that everybody can read the message.
func (c *DraftContent) Format(with HTMLSanitizer) (err error) {
	if c.BodyHTML == "" {
		return nil
	}
	if c.BodyHTML, err = with.SanitizeHTML(c.BodyHTML); err != nil || c.BodyHTML == "" {
		return err
	}
	if strings.TrimSpace(c.BodyText) == "" {
		c.BodyText, _ = with.ReadHTML(c.BodyHTML)
	}
	return nil
}

func (d Draft) content() DraftContent {
	return DraftContent{d.SenderIdentityID, d.ReplyTo, d.To, d.Cc, d.Bcc, d.Subject, d.BodyText, d.BodyHTML, d.InReplyTo}
}

func (c DraftContent) equal(o DraftContent) bool {
	return c.SenderIdentityID == o.SenderIdentityID && c.Subject == o.Subject && c.BodyText == o.BodyText && c.BodyHTML == o.BodyHTML && c.InReplyTo == o.InReplyTo &&
		slices.Equal(c.ReplyTo, o.ReplyTo) && slices.Equal(c.To, o.To) && slices.Equal(c.Cc, o.Cc) && slices.Equal(c.Bcc, o.Bcc)
}

// With returns the draft with a valid content, unchanged otherwise.
func (d Draft) With(c DraftContent) Draft {
	d.SenderIdentityID, d.ReplyTo, d.To, d.Cc, d.Bcc = c.SenderIdentityID, c.ReplyTo, c.To, c.Cc, c.Bcc
	d.Subject, d.BodyText, d.BodyHTML, d.InReplyTo = c.Subject, c.BodyText, c.BodyHTML, c.InReplyTo
	return d
}

// Rewritten replaces the content. A change ends the review.
func (d Draft) Rewritten(expected int64, c DraftContent) (Draft, error) {
	if err := CheckRevision(expected, d.Revision); err != nil {
		return d, err
	}
	if d.content().equal(c) {
		return d, nil
	}
	return d.With(c).edited(), nil
}

func (d Draft) edited() Draft {
	d.Status = DraftEditing
	d.Revision++
	return d
}

// Without removes an attachment.
func (d Draft) Without(expected int64, attachmentID string) (Draft, error) {
	file, err := d.File(attachmentID)
	if err != nil {
		return d, err
	}
	if err := CheckRevision(expected, d.Revision); err != nil {
		return d, err
	}
	d.Attachments = slices.DeleteFunc(slices.Clone(d.Attachments), func(a Attachment) bool { return a.ID == file.ID })
	return d.edited(), nil
}

// File returns a finalized attachment.
func (d Draft) File(id string) (Attachment, error) { return fileOf(d.Attachments, id) }

// File returns an attachment that is still there.
func (d Delivery) File(id string) (Attachment, error) { return fileOf(d.Attachments, id) }

func fileOf(files []Attachment, id string) (Attachment, error) {
	for _, a := range files {
		if a.ID == id && !a.Removed {
			return a, nil
		}
	}
	return Attachment{}, ErrNotFound
}

// CheckSnapshot compares what the caller has seen with the draft as it is.
func (d Draft) CheckSnapshot(revision int64, hash string) error {
	if err := CheckRevision(revision, d.Revision); err != nil {
		return err
	}
	if hash == "" {
		return Invalid("expected_snapshot_hash", "it is required")
	}
	if hash != d.SnapshotHash() {
		return ErrSnapshotConflict
	}
	return nil
}

// InReview returns the draft waiting for its review.
func (d Draft) InReview(revision int64, hash string) (Draft, error) {
	if err := d.CheckSnapshot(revision, hash); err != nil {
		return d, err
	}
	if d.Status != DraftEditing {
		return d, fmt.Errorf("%w: the draft is in review already", ErrStateConflict)
	}
	d.Status = DraftPendingReview
	d.Revision++
	return d, nil
}

// ResolvedReplyTo is Reply-To as it is sent.
func (d Draft) ResolvedReplyTo() []EmailAddress {
	if len(d.ReplyTo) == 0 && d.SenderReplyTo != "" {
		return []EmailAddress{{Address: d.SenderReplyTo}}
	}
	return d.ReplyTo
}

// SnapshotHash covers everything that is approved and sent. The same content has
// the same hash.
func (d Draft) SnapshotHash() string {
	type file struct{ Name, Type, SHA256, Key, Version string }
	files := []file{}
	for _, a := range d.Attachments {
		files = append(files, file{a.Filename, a.MediaType, a.SHA256, a.ObjectKey, a.ObjectVersion})
	}
	list := func(l []EmailAddress) []EmailAddress { return append([]EmailAddress{}, l...) }
	all := []any{"uplink draft 1", d.From, list(d.ResolvedReplyTo()), list(d.To), list(d.Cc), list(d.Bcc), d.Subject, d.BodyText, d.InReplyTo, files}
	if d.BodyHTML != "" { // a draft without it keeps the hash that it always had
		all = append(all, d.BodyHTML)
	}
	raw, err := json.Marshal(all)
	if err != nil {
		panic(err) // only plain values get here
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Recipients are To, Cc and Bcc, each address once and where it is first.
func (d Draft) Recipients() (out []Recipient) {
	seen := map[string]bool{}
	for _, l := range []struct {
		kind HeaderKind
		list []EmailAddress
	}{{HeaderTo, d.To}, {HeaderCc, d.Cc}, {HeaderBcc, d.Bcc}} {
		for _, a := range l.list {
			if !seen[a.Address] {
				seen[a.Address] = true
				out = append(out, Recipient{Address: a.Address, Header: l.kind, State: RecipientQueued})
			}
		}
	}
	return out
}

// NeedsApproval: only a draft that a user created goes without.
func (d Draft) NeedsApproval() bool { return d.Author.Kind != KindUser }

// MayChange says whether a caller with these rights to the mailbox may change
// the draft. An agent changes only its own.
func (d Draft) MayChange(by Caller, r Rights) error {
	switch {
	case !r.SeeDraft:
		return ErrNotFound
	case !r.Draft, by.Kind != KindUser && (by.Kind != KindAgent || d.Author.Kind != KindAgent || d.Author.ID != by.ID):
		return ErrPermissionDenied
	}
	return nil
}

// MaySubmit says whether a caller with these rights to the mailbox may send the
// draft.
func (d Draft) MaySubmit(by Caller, r Rights) error {
	switch {
	case !r.SeeDraft:
		return ErrNotFound
	case by.Kind != KindUser, !r.Send, d.NeedsApproval() && !r.Approve:
		return ErrPermissionDenied
	}
	return nil
}

// MaySend says whether an agent with these rights to the mailbox may send the
// draft, if it is authorized to. It is for the agent that created it.
func (d Draft) MaySend(by Caller, r Rights) error {
	if err := d.MayChange(by, r); err != nil {
		return err
	}
	if by.Kind != KindAgent {
		return ErrPermissionDenied
	}
	return nil
}

// Allows says whether the limits let a message go to these recipients.
func (l OutboundLimits) Allows(rs []Recipient) error {
	if l.MaxPerMessage != nil && len(rs) > int(*l.MaxPerMessage) {
		return fmt.Errorf("%w: the mailbox may not send to that many recipients at once", ErrStateConflict)
	}
	if len(l.AllowedRecipients)+len(l.AllowedDomains) == 0 {
		return nil
	}
	for _, r := range rs {
		_, domain, _ := strings.Cut(r.Address, "@")
		if !slices.Contains(l.AllowedRecipients, r.Address) && !slices.Contains(l.AllowedDomains, domain) {
			return fmt.Errorf("%w: the mailbox may not send to one of the recipients", ErrStateConflict)
		}
	}
	return nil
}

// SubmitRequest says who sends which draft. The key belongs to both of them.
type SubmitRequest struct {
	MailboxID      string
	DraftID        string
	By             Actor
	IdempotencyKey string
	// RequestHash says whether a repeat is of the same request.
	RequestHash string
	// AuthorizationID is what an agent sends under, or "".
	AuthorizationID string
}

// SubmitState is what a submission is checked against, read in the transaction
// that queues it.
type SubmitState struct {
	Draft           Draft
	Mailbox         Mailbox
	Sender          SenderIdentity
	Connection      ProviderConnection // the one that the sender's domain sends through
	MailboxUsage    Usage
	ConnectionUsage Usage
	Suppressed      []string // of the recipients
	// Authorization is the one that an agent names, and empty when there is none.
	Authorization      SendAuthorization
	AuthorizationUsage Usage
}

// over says whether n more don't fit. The sum could be more than an int64 holds.
func over(used, n int64, limit *int64) bool { return limit != nil && n > *limit-used }

// someone returns who gets the draft: at least one.
func (d Draft) someone() ([]Recipient, error) {
	rs := d.Recipients()
	if len(rs) == 0 {
		return nil, fmt.Errorf("%w: the draft has no recipients", ErrStateConflict)
	}
	return rs, nil
}

// Submission checks everything after the caller's rights, in the order of the
// contract, and returns what to queue.
func (s SubmitState) Submission(by Actor, revision int64, hash string) (Submission, error) {
	d, no := s.Draft, func(why string) (Submission, error) {
		return Submission{}, fmt.Errorf("%w: %s", ErrStateConflict, why)
	}
	if d.Status == DraftSubmitted {
		return no("the draft was submitted already")
	}
	if err := d.CheckSnapshot(revision, hash); err != nil {
		return Submission{}, err
	}
	if d.NeedsApproval() && d.Status != DraftPendingReview {
		return no("the draft needs a review first")
	}
	rs, err := d.someone()
	if err != nil {
		return Submission{}, err
	}
	out, err := s.queue(by, hash, rs)
	if d.NeedsApproval() {
		out.ApprovedBy = &by
	}
	return out, err
}

// queue checks what holds for all mail of the mailbox, whoever sends it.
func (s SubmitState) queue(by Actor, hash string, rs []Recipient) (Submission, error) {
	d, no := s.Draft, func(why string) (Submission, error) {
		return Submission{}, fmt.Errorf("%w: %s", ErrStateConflict, why)
	}
	if !s.Sender.Verified || !s.Sender.Enabled || !s.Connection.Enabled {
		return no("the sender can't be used now")
	}
	if err := s.Mailbox.Limits.Allows(rs); err != nil {
		return Submission{}, err
	}
	if len(s.Suppressed) == len(rs) {
		return no("every recipient is suppressed")
	}
	n, l := int64(len(rs)), s.Mailbox.Limits
	if over(s.MailboxUsage.Hour, n, l.HourlyCap) || over(s.MailboxUsage.Day, n, l.DailyCap) ||
		over(s.ConnectionUsage.Day, n, s.Connection.DailyCap) || over(s.ConnectionUsage.Month, n, s.Connection.MonthlyCap) {
		return Submission{}, ErrQuotaExhausted
	}
	return Submission{MailboxID: d.MailboxID, DraftID: d.ID, SenderIdentityID: d.SenderIdentityID, ConnectionID: s.Connection.ID,
		SubmittedBy: by, SnapshotHash: hash, Recipients: rs, State: SubmissionQueued}, nil
}

// DispatchState is a submission with what it is checked against again before the
// provider is called. The draft is as it was submitted.
type DispatchState struct {
	Submission Submission
	SubmitState
	// InReplyTo is the Message-ID of the message that the draft answers.
	InReplyTo string
	ThreadKey string
}

// Failure says why the submission can't be sent any more, or "".
func (s DispatchState) Failure() FailureReason {
	l, m, c := s.Mailbox.Limits, s.MailboxUsage, s.ConnectionUsage
	switch {
	case !s.Sender.Verified, !s.Sender.Enabled, !s.Connection.Enabled, s.Connection.ID != s.Submission.ConnectionID, s.Sender.MailboxID != s.Submission.MailboxID:
		return FailureSender
	case l.Allows(s.Submission.Recipients) != nil:
		return FailureRevoked
	// The usage has these recipients already.
	case over(m.Hour, 0, l.HourlyCap), over(m.Day, 0, l.DailyCap), over(c.Day, 0, s.Connection.DailyCap), over(c.Month, 0, s.Connection.MonthlyCap):
		return FailureQuota
	}
	return ""
}

// Suppress marks the recipients that are suppressed now, and returns the others.
func (s *Submission) Suppress(suppressed []string, now time.Time) (send []Recipient) {
	s.Recipients = slices.Clone(s.Recipients)
	for i := range s.Recipients {
		r := &s.Recipients[i]
		if r.State != RecipientQueued {
			continue
		}
		if slices.Contains(suppressed, r.Address) {
			r.State, r.FailureReason, r.UpdatedAt = RecipientSuppressed, FailureSuppressed, now
			continue
		}
		send = append(send, *r)
	}
	return send
}

// Fail ends the submission for every recipient that is still waiting. It is only
// for what the provider surely doesn't have. A right that is gone is
// REVOKED_BEFORE_DISPATCH only if the provider was never called.
func (s *Submission) Fail(why FailureReason, now time.Time) {
	revoked := why == FailureRevoked || why == FailureUnauthorized
	s.Recipients = slices.Clone(s.Recipients)
	for i := range s.Recipients {
		if r := &s.Recipients[i]; r.State == RecipientQueued || revoked && r.State == RecipientDeferred {
			r.State, r.FailureReason, r.UpdatedAt = RecipientFailed, why, now
		}
	}
	s.FailureReason, s.RetryAfter, s.FirstAttemptAt = why, time.Time{}, time.Time{}
	if s.State = StateOf(s.Recipients); revoked && !s.Called {
		s.State = SubmissionRevoked
	}
	s.Revision++
}

// Call records that the provider is asked now. Until it answers, it may have the
// message.
func (s *Submission) Call(now time.Time) {
	s.State, s.FirstAttemptAt, s.Called, s.FailureReason, s.RetryAfter = SubmissionDispatching, now, true, "", time.Time{}
	s.Revision++
}

// Unanswered says whether the provider may have the message for those who are
// QUEUED.
func (s Submission) Unanswered() bool { return !s.FirstAttemptAt.IsZero() }

// Begun says whether something is known of a recipient from the provider.
func (s Submission) Begun() bool {
	return slices.ContainsFunc(s.Recipients, func(r Recipient) bool { return r.State != RecipientQueued && r.State != RecipientSuppressed })
}

// Waiting says whether a recipient is QUEUED.
func (s Submission) Waiting() bool {
	return slices.ContainsFunc(s.Recipients, func(r Recipient) bool { return r.State == RecipientQueued })
}

// follow sets the state that follows from the recipients.
func (s *Submission) follow() {
	if s.State = StateOf(s.Recipients); s.Waiting() && s.Unanswered() {
		s.State = SubmissionReconciling
	}
}

// Accept records the provider's answer for the recipients that were waiting. As
// long as it is unknown for one, that one may have been sent to.
func (s *Submission) Accept(r SubmitResult, now time.Time) {
	before, unknown := *s, false
	s.Recipients = slices.Clone(s.Recipients)
	for i := range s.Recipients {
		to := &s.Recipients[i]
		if to.State != RecipientQueued || slices.Contains(r.NotTaken, to.Address) {
			continue
		}
		news, ok := r.Recipients[to.Address]
		if !ok {
			news = RecipientAccepted
		}
		if news == RecipientQueued {
			unknown = true
			continue
		}
		if to.State, to.UpdatedAt = news, now; news == RecipientFailed {
			to.FailureReason = FailureRejected
		}
	}
	if !unknown {
		s.FirstAttemptAt, s.RetryAfter, s.FailureReason = time.Time{}, time.Time{}, ""
	}
	s.follow()
	if r.ProviderMessageID != "" {
		s.ProviderMessageID = r.ProviderMessageID
	}
	if !slices.Equal(s.Recipients, before.Recipients) || s.State != before.State || s.FirstAttemptAt != before.FirstAttemptAt || s.ProviderMessageID != before.ProviderMessageID {
		s.Revision++
	}
}

// Observe applies news about the recipients that it names, and only those. It
// returns the ones that are of this submission.
func (s *Submission) Observe(e DeliveryEvent, now time.Time) (named []string) {
	changed := false
	s.Recipients = slices.Clone(s.Recipients)
	for i := range s.Recipients {
		r := &s.Recipients[i]
		if !e.Names(r.Address) {
			continue
		}
		named = append(named, r.Address)
		if next := r.State.After(e.State); next != r.State {
			r.State, r.UpdatedAt, changed = next, now, true
		}
	}
	if changed {
		if !s.Waiting() {
			s.FirstAttemptAt = time.Time{}
		}
		s.follow()
		s.Revision++
	}
	return named
}
