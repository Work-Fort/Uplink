// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"slices"
	"strings"
	"time"
)

// EmailAddress is an address with the name that its owner gave.
type EmailAddress struct {
	Address     string `json:"address"`
	DisplayName string `json:"display_name,omitempty"`
}

// MessageContent is a message. It is stored once, and nothing changes it. Whoever
// makes one cleans its texts: they are UTF-8 without NUL.
type MessageContent struct {
	ID       string
	From     EmailAddress
	ReplyTo  []EmailAddress
	To       []EmailAddress
	Cc       []EmailAddress
	Subject  string
	BodyText string
	BodyHTML string // sanitized, and only of what is sent; HTML that came in is never kept
	Blocks   []byte // the formatted body, encoded by its writer; nil without one
	HasHTML  bool
	SPF      string
	DKIM     string
	DMARC    string
	// MessageID is the Message-ID header, for replies. It is never shown.
	MessageID string
	SentAt    time.Time // the Date header, or when the provider accepted it
	CreatedAt time.Time
	// Attachments are the files, whose IDs are of each delivery.
	Attachments []StoredObject
}

// StoredObject is an immutable version of a file in storage.
type StoredObject struct {
	ObjectKey     string
	ObjectVersion string
	Filename      string
	MediaType     string
	SizeBytes     int64
	SHA256        string
}

// Attachment is a file of one delivery or draft, with an ID of its own there.
type Attachment struct {
	ID string
	StoredObject
	Removed bool
}

// Folder is where a delivery is in its mailbox.
type Folder string

// The folders.
const (
	FolderInbox   Folder = "INBOX"
	FolderSent    Folder = "SENT"
	FolderArchive Folder = "ARCHIVE"
	FolderTrash   Folder = "TRASH"
)

// Delivery is a message in one mailbox. It says nothing of other mailboxes.
type Delivery struct {
	ID           string
	MailboxID    string
	ContentID    string
	ThreadKey    string
	Direction    Direction
	Folder       Folder
	Read         bool
	Starred      bool
	Important    bool
	Labels       []string
	Bcc          []EmailAddress // only outbound
	SubmissionID string         // only outbound
	ReceivedAt   time.Time
	Revision     int64
	Attachments  []Attachment
	// Source is where inbound mail came from. Only the store sees it.
	Source InboundSource
	// SenderImportant is what a person decided with a change, for later mail of the same
	// sender too. Only the store sees it.
	SenderImportant *bool
	// Provenance is why inbound mail is in this mailbox: ENVELOPE_VERIFIED,
	// INBOX_IMPORT, or "" when that isn't known. Outbound mail has none.
	Provenance RecipientProvenance
	// Import is there with INBOX_IMPORT, and only then. Lists leave it out.
	Import *ImportProvenance
}

// InboundSource names a message at a provider, or nothing.
type InboundSource struct{ ConnectionID, MessageID string }

// DeliverySummary is a delivery in a list, without its files and all of its text.
type DeliverySummary struct {
	Delivery
	From            EmailAddress
	To              []EmailAddress
	Subject         string
	Snippet         string // how the text starts, on one line
	SentAt          time.Time
	AttachmentCount int
}

// SnippetSource is how much of a text is enough to make a snippet of.
const SnippetSource = 1000

const maxSnippet = 160

// Snippet returns how a plain text starts, on one line.
func Snippet(text string) string {
	line := []rune(strings.Join(strings.Fields(text), " "))
	return strings.TrimSpace(string(line[:min(len(line), maxSnippet)]))
}

// DeliveryFilter picks deliveries of one mailbox.
type DeliveryFilter struct {
	MailboxID string
	Folder    Folder // "": all but TRASH
	Label     string
	Unread    bool
	Starred   bool
	Important bool
	// Words are in lower case. Each must be in a field that the mailbox can see.
	Words []string
}

// DeliveryPatch changes what is not nil.
type DeliveryPatch struct {
	ExpectedRevision int64
	Read             *bool
	Starred          *bool
	Important        *bool
	// Remember applies Important to later mail of the same sender too.
	Remember     bool
	Folder       *Folder
	AddLabels    []string
	RemoveLabels []string
}

const maxLabels = 100

// CheckLabel checks one label.
func CheckLabel(field, label string) error { return checkName(field, label) }

// Patched returns the delivery after p. The message itself never changes.
func (d Delivery) Patched(p DeliveryPatch) (Delivery, error) {
	if err := CheckRevision(p.ExpectedRevision, d.Revision); err != nil {
		return d, err
	}
	next := d
	set(&next.Read, p.Read)
	set(&next.Starred, p.Starred)
	set(&next.Important, p.Important)
	if p.Remember && d.Direction == Inbound {
		next.SenderImportant = p.Important
	}
	if p.Folder != nil {
		if *p.Folder == FolderSent && d.Direction != Outbound || *p.Folder == FolderInbox && d.Direction != Inbound {
			return d, Invalid("folder", "a message in this direction can't be there")
		}
		next.Folder = *p.Folder
	}
	next.Labels = slices.Clone(d.Labels)
	for _, l := range p.AddLabels {
		if err := CheckLabel("add_labels", l); err != nil {
			return d, err
		}
		if slices.Contains(p.RemoveLabels, l) {
			return d, Invalid("add_labels", "a label is in both lists")
		}
		if !slices.Contains(next.Labels, l) {
			next.Labels = append(next.Labels, l)
		}
	}
	for _, l := range p.RemoveLabels {
		if err := CheckLabel("remove_labels", l); err != nil {
			return d, err
		}
		next.Labels = slices.DeleteFunc(next.Labels, func(has string) bool { return has == l })
	}
	if len(next.Labels) > maxLabels {
		return d, Invalid("add_labels", "a delivery can't have more than %d labels", maxLabels)
	}
	if next.Read != d.Read || next.Starred != d.Starred || next.Important != d.Important || next.Folder != d.Folder || !slices.Equal(next.Labels, d.Labels) {
		next.Revision++
	}
	return next, nil
}

// DraftStatus is where a draft is.
type DraftStatus string

// The states.
const (
	DraftEditing       DraftStatus = "EDITING"
	DraftPendingReview DraftStatus = "PENDING_REVIEW"
	DraftSubmitted     DraftStatus = "SUBMITTED"
)

// Draft is a message that isn't sent yet. Author never changes.
type Draft struct {
	ID               string
	MailboxID        string
	Author           Actor
	SenderIdentityID string
	// From and SenderReplyTo are of the identity: as it is now, or as it was when
	// the draft was submitted. The store fills them in.
	From          EmailAddress
	SenderReplyTo string
	ReplyTo       []EmailAddress
	To            []EmailAddress
	Cc            []EmailAddress
	Bcc           []EmailAddress
	Subject       string
	BodyText      string
	BodyHTML      string // sanitized, or "" for plain text only
	InReplyTo     string // a delivery of the mailbox
	Attachments   []Attachment
	Status        DraftStatus
	Revision      int64
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// UploadIntent is a promise of one file for one revision of a draft.
type UploadIntent struct {
	AttachmentID  string
	MailboxID     string
	DraftID       string
	DraftRevision int64
	Caller        Actor
	ObjectKey     string
	Filename      string
	MediaType     string
	SizeBytes     int64
	SHA256        string
	ExpiresAt     time.Time
	Finalized     bool
}

// SubmissionState is the state of a whole submission.
type SubmissionState string

// The states.
const (
	SubmissionQueued             SubmissionState = "QUEUED"
	SubmissionDispatching        SubmissionState = "DISPATCHING"
	SubmissionReconciling        SubmissionState = "AMBIGUOUS_RECONCILING"
	SubmissionRevoked            SubmissionState = "REVOKED_BEFORE_DISPATCH"
	SubmissionAccepted           SubmissionState = "ACCEPTED"
	SubmissionDeferred           SubmissionState = "DEFERRED"
	SubmissionPartiallyDelivered SubmissionState = "PARTIALLY_DELIVERED"
	SubmissionPartiallyFailed    SubmissionState = "PARTIALLY_FAILED"
	SubmissionDelivered          SubmissionState = "DELIVERED"
	SubmissionFailedPermanent    SubmissionState = "FAILED_PERMANENT"
)

const maxIdempotencyKey = 255

// RecipientState is what is known of one recipient.
type RecipientState string

// The states.
const (
	RecipientQueued     RecipientState = "QUEUED"
	RecipientAccepted   RecipientState = "ACCEPTED"
	RecipientDelivered  RecipientState = "DELIVERED"
	RecipientDeferred   RecipientState = "DEFERRED"
	RecipientBounced    RecipientState = "BOUNCED"
	RecipientComplained RecipientState = "COMPLAINED"
	RecipientSuppressed RecipientState = "SUPPRESSED"
	RecipientFailed     RecipientState = "FAILED_PERMANENT"
)

// FailureReason says why something failed or waits.
type FailureReason string

// The reasons.
const (
	FailureThrottled  FailureReason = "PROVIDER_THROTTLED"
	FailureQuota      FailureReason = "QUOTA_EXHAUSTED"
	FailureSuppressed FailureReason = "SUPPRESSED"
	FailureRevoked    FailureReason = "POLICY_REVOKED"
	FailureSender     FailureReason = "SENDER_UNVERIFIED"
	FailureRejected   FailureReason = "PROVIDER_REJECTED"
	FailureTimedOut   FailureReason = "RECONCILIATION_TIMED_OUT"
	// FailureUnauthorized: the authorization of the agent was revoked or changed.
	FailureUnauthorized FailureReason = "AUTHORIZATION_REVOKED"
)

// HeaderKind is the header that a recipient is in.
type HeaderKind string

// The headers.
const (
	HeaderTo  HeaderKind = "TO"
	HeaderCc  HeaderKind = "CC"
	HeaderBcc HeaderKind = "BCC"
)

// Recipient is one recipient of a submission.
type Recipient struct {
	Address       string
	Header        HeaderKind
	State         RecipientState
	FailureReason FailureReason
	UpdatedAt     time.Time
}

// After returns the state after news from the provider. Late news never undo a
// final state, nor turn DELIVERED back.
func (s RecipientState) After(news RecipientState) RecipientState {
	switch s {
	case RecipientQueued, RecipientDeferred, RecipientAccepted:
		if s == RecipientDeferred && news == RecipientAccepted || news == RecipientQueued {
			return s
		}
		return news
	case RecipientDelivered:
		if news == RecipientComplained || news == RecipientBounced {
			return news
		}
	}
	return s
}

// StateOf returns the state that follows from the recipients, once the provider
// was called.
func StateOf(rs []Recipient) SubmissionState {
	var queued, got, failed, deferred int
	for _, r := range rs {
		switch r.State {
		case RecipientQueued:
			queued++
		case RecipientDelivered, RecipientComplained:
			got++
		case RecipientBounced, RecipientSuppressed, RecipientFailed:
			failed++
		case RecipientDeferred:
			deferred++
		}
	}
	switch {
	case queued > 0:
		return SubmissionDispatching
	case got == len(rs):
		return SubmissionDelivered
	case failed == len(rs):
		return SubmissionFailedPermanent
	case failed > 0:
		return SubmissionPartiallyFailed
	case got > 0:
		return SubmissionPartiallyDelivered
	case deferred > 0:
		return SubmissionDeferred
	}
	return SubmissionAccepted
}

// Submission is one draft that was sent, or is about to be.
type Submission struct {
	ID               string
	MailboxID        string
	DraftID          string
	SenderIdentityID string
	ConnectionID     string // the only one that it is ever sent through
	SubmittedBy      Actor
	// ApprovedBy is the person who approved the draft, and Authorization is there
	// instead when an agent sent it without one. Never both.
	ApprovedBy    *Actor
	Authorization *SendProvenance
	SnapshotHash  string
	Recipients    []Recipient
	State         SubmissionState
	FailureReason FailureReason
	RetryAfter    time.Time
	DeliveryID    string
	// FirstAttemptAt is when the provider was asked to take it, while its answer
	// isn't known for everyone who is QUEUED. Zero before that, and after it.
	FirstAttemptAt time.Time
	// Called is whether the provider was ever asked, whatever it answered.
	Called            bool
	ProviderMessageID string // stays inside Uplink
	Revision          int64
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// CheckIdempotencyKey checks a key of a request.
func CheckIdempotencyKey(key string) error {
	if key == "" || len(key) > maxIdempotencyKey {
		return Invalid("idempotency_key", "it must have 1 to %d bytes", maxIdempotencyKey)
	}
	return nil
}

// OutboxEntry is a submission that waits for its dispatch. One worker has it
// until LeasedUntil.
type OutboxEntry struct {
	SubmissionID string
	Attempts     int
	NotBefore    time.Time
	LeasedUntil  time.Time
}

// QuarantineReason says why mail is in quarantine.
type QuarantineReason string

// The reasons.
const (
	QuarantineEnvelopeUnproven QuarantineReason = "ENVELOPE_UNPROVEN"
	QuarantineUnknownRecipient QuarantineReason = "UNKNOWN_RECIPIENT"
	QuarantineAmbiguous        QuarantineReason = "AMBIGUOUS_DESTINATION"
	QuarantineLimit            QuarantineReason = "SIZE_OR_MIME_LIMIT"
)

// QuarantineSummary is what a quarantined message says of itself. All of it is a claim.
type QuarantineSummary struct {
	From    EmailAddress
	To      []EmailAddress
	Subject string
}

// QuarantinedItem is inbound mail without a proven destination. ObjectKey is where
// the message is, and never shown.
type QuarantinedItem struct {
	ID                 string
	ConnectionID       string
	ProviderMessageID  string // only to store it once
	Reason             QuarantineReason
	ObjectKey          string
	ReceivedAt         time.Time
	SizeBytes          int64
	StoredBytes        int64 // of the object
	ClaimedRecipients  int32
	RetentionExpiresAt time.Time
	Revision           int64
	Summary            *QuarantineSummary // nil when it isn't known
}

// EventKind is what changed in a mailbox.
type EventKind string

// The kinds.
const (
	EventDeliveryCreated   EventKind = "DELIVERY_CREATED"
	EventDeliveryUpdated   EventKind = "DELIVERY_UPDATED"
	EventDraftCreated      EventKind = "DRAFT_CREATED"
	EventDraftUpdated      EventKind = "DRAFT_UPDATED"
	EventDraftDeleted      EventKind = "DRAFT_DELETED"
	EventSubmissionCreated EventKind = "SUBMISSION_CREATED"
	EventSubmissionUpdated EventKind = "SUBMISSION_UPDATED"
	EventMailboxUpdated    EventKind = "MAILBOX_UPDATED"
)

// Event says that something changed. It has no content.
type Event struct {
	Sequence   int64
	MailboxID  string
	Kind       EventKind
	ResourceID string
	Revision   int64
	OccurredAt time.Time
}

// IdempotencyRecord is the recorded answer to a request with a key. Scope says
// whose key it is, such as a caller and a draft, or a connection's webhooks.
type IdempotencyRecord struct {
	Scope       string
	Key         string
	RequestHash string
	ResultID    string
}
