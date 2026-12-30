// SPDX-License-Identifier: Apache-2.0

package domain

import "time"

// EmailAddress is an address with the name that its owner gave.
type EmailAddress struct {
	Address     string `json:"address"`
	DisplayName string `json:"display_name,omitempty"`
}

// MessageContent is a message. It is stored once, and nothing changes it. Whoever
// makes one cleans its texts: they are UTF-8 without NUL.
type MessageContent struct {
	ID        string
	From      EmailAddress
	ReplyTo   []EmailAddress
	To        []EmailAddress
	Cc        []EmailAddress
	Subject   string
	BodyText  string
	Blocks    []byte // the formatted body, encoded by its writer; nil without one
	HasHTML   bool
	SPF       string
	DKIM      string
	DMARC     string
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
	Labels       []string
	Bcc          []EmailAddress // only outbound
	SubmissionID string         // only outbound
	ReceivedAt   time.Time
	Revision     int64
	Attachments  []Attachment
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
	ReplyTo          []EmailAddress
	To               []EmailAddress
	Cc               []EmailAddress
	Bcc              []EmailAddress
	Subject          string
	BodyText         string
	InReplyTo        string
	Attachments      []Attachment
	Status           DraftStatus
	Revision         int64
	CreatedAt        time.Time
	UpdatedAt        time.Time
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
	FailureReason string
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
	ApprovedBy       *Actor
	SnapshotHash     string
	Recipients       []Recipient
	State            SubmissionState
	FailureReason    string
	RetryAfter       time.Time
	DeliveryID       string
	Revision         int64
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Submit is all that the store needs to queue a draft in one transaction.
type Submit struct {
	Submission       Submission
	ExpectedRevision int64 // of the draft
	IdempotencyKey   string
	// RequestHash says whether a repeat is of the same request.
	RequestHash string
	// The caps, checked in the same transaction that reserves the recipients.
	Limits     OutboundLimits
	DailyCap   *int64 // of the connection
	MonthlyCap *int64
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

// QuarantinedItem is inbound mail without a proven destination. It has metadata
// only; ObjectKey is where the message is, and never shown.
type QuarantinedItem struct {
	ID                 string
	ConnectionID       string
	Reason             QuarantineReason
	ObjectKey          string
	ReceivedAt         time.Time
	SizeBytes          int64
	ClaimedRecipients  int32
	RetentionExpiresAt time.Time
	Revision           int64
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
