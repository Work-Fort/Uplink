// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"context"
	"time"
)

// The storage ports. A store makes IDs and times, starts revisions at 1, and
// runs each call in one transaction. The functions that updates take get the
// current value and return the next one; the store writes it when its revision
// went up, and nothing when the function fails. They must be pure.

// Page is a part of a list, in the order in which things were made.
type Page struct {
	After string // the ID of the last one before; "" for the start
	Limit int
}

// Pinger says whether the database answers.
type Pinger interface {
	Ping(ctx context.Context) error
}

// ProviderStore keeps the connections.
type ProviderStore interface {
	CreateConnection(ctx context.Context, c ProviderConnection) (ProviderConnection, error)
	Connection(ctx context.Context, id string) (ProviderConnection, error)
	Connections(ctx context.Context, p Page) ([]ProviderConnection, error)
	// UpdateConnection also gives every domain direction that uses the connection
	// a new binding when its credential changes.
	UpdateConnection(ctx context.Context, id string, next func(ProviderConnection) (ProviderConnection, error)) (ProviderConnection, error)
	// DeleteConnection fails with ErrStateConflict while a domain uses it. It ends the
	// import of its inbox.
	DeleteConnection(ctx context.Context, by Actor, id string, expectedRevision int64) error
}

// DomainStore keeps the domains. A connection that doesn't exist is ErrInvalid.
type DomainStore interface {
	CreateDomain(ctx context.Context, d MailDomain) (MailDomain, error)
	Domain(ctx context.Context, id string) (MailDomain, error)
	Domains(ctx context.Context, p Page) ([]MailDomain, error)
	UpdateDomain(ctx context.Context, id string, next func(MailDomain) (MailDomain, error)) (MailDomain, error)
	// DeleteDomain fails with ErrStateConflict while an address is in it.
	DeleteDomain(ctx context.Context, id string, expectedRevision int64) error
}

// SenderFilter picks sender identities.
type SenderFilter struct {
	MailboxID string // "" for all
	// UsableOnly leaves out those that aren't verified and enabled now.
	UsableOnly bool
}

// SenderStore keeps the sender identities.
type SenderStore interface {
	CreateSender(ctx context.Context, s SenderIdentity) (SenderIdentity, error)
	Sender(ctx context.Context, id string) (SenderIdentity, error)
	Senders(ctx context.Context, f SenderFilter, p Page) ([]SenderIdentity, error)
	// UpdateSender gives the unsent drafts that use the identity a new revision,
	// and takes them back to EDITING, when next says that their snapshots change.
	UpdateSender(ctx context.Context, id string, next func(SenderIdentity) (s SenderIdentity, resnap bool, err error)) (SenderIdentity, error)
	// DeleteSender fails with ErrStateConflict while an unsent draft uses it.
	DeleteSender(ctx context.Context, id string, expectedRevision int64) error
}

// SuppressionStore keeps the suppressed addresses.
type SuppressionStore interface {
	// CreateSuppression fails with ErrStateConflict for an address that is
	// suppressed now.
	CreateSuppression(ctx context.Context, s Suppression) (Suppression, error)
	// Suppressions leaves out the ones that have expired. address "" is all.
	Suppressions(ctx context.Context, address string, p Page) ([]Suppression, error)
	DeleteSuppression(ctx context.Context, id string) error
}

// MailboxStore keeps the mailboxes. An address outside of the Fort's domains is
// ErrInvalid, and one that is active on another mailbox, or that another mailbox
// sends from, ErrAddressInUse.
type MailboxStore interface {
	CreateMailbox(ctx context.Context, m Mailbox) (Mailbox, error)
	Mailbox(ctx context.Context, id string) (Mailbox, error)
	Mailboxes(ctx context.Context, p Page) ([]Mailbox, error)
	UpdateMailbox(ctx context.Context, id string, next func(Mailbox) (Mailbox, error)) (Mailbox, error)
	UnreadCount(ctx context.Context, mailboxID string) (int64, error)
}

// QuotaStore counts recipients. Only a submission adds to them.
type QuotaStore interface {
	MailboxUsage(ctx context.Context, mailboxID string, now time.Time) (Usage, error)
	ConnectionUsage(ctx context.Context, connectionID string, now time.Time) (Usage, error)
	// SendingConnections are those that the usable identities of a mailbox send
	// through.
	SendingConnections(ctx context.Context, mailboxID string) ([]ProviderConnection, error)
}

// DeliveryStore keeps messages and their deliveries.
type DeliveryStore interface {
	// Deliver stores the content once, and a delivery in each mailbox. It gives
	// those without a ThreadKey a new one. A mailbox that had a delivery from the
	// same Source before, even one that is gone, is left out.
	Deliver(ctx context.Context, content MessageContent, to []Delivery) ([]Delivery, error)
	Delivery(ctx context.Context, mailboxID, id string) (Delivery, MessageContent, error)
	// Deliveries are the newest first; the page starts before p.After.
	Deliveries(ctx context.Context, f DeliveryFilter, p Page) ([]DeliverySummary, error)
	// UpdateDelivery also keeps the SenderImportant that next sets, for the sender.
	UpdateDelivery(ctx context.Context, mailboxID, id string, next func(Delivery) (Delivery, error)) (Delivery, error)
	// Correspondence looks for mail that the mailbox sent to an address, which is
	// normal or "", or in a thread: one with the key, or with one of the Message-IDs.
	Correspondence(ctx context.Context, mailboxID, sender, threadKey string, references []string) (Correspondence, error)
}

// DraftStore keeps drafts and the uploads for them. A draft uses a sender and
// answers a delivery of its own mailbox: any other is ErrInvalid.
type DraftStore interface {
	// Drafts are the last changed first. status "" is all.
	Drafts(ctx context.Context, mailboxID string, status DraftStatus, p Page) ([]Draft, error)
	CreateDraft(ctx context.Context, d Draft) (Draft, error)
	Draft(ctx context.Context, mailboxID, id string) (Draft, error)
	UpdateDraft(ctx context.Context, mailboxID, id string, next func(Draft) (Draft, error)) (Draft, error)
	DeleteDraft(ctx context.Context, mailboxID, id string, expectedRevision int64) error
	CreateUploadIntent(ctx context.Context, u UploadIntent) (UploadIntent, error)
	UploadIntent(ctx context.Context, draftID, attachmentID string) (UploadIntent, error)
	// FinalizeUpload adds the file with its pinned object, which ExpectObject
	// named before, to the draft, while that still has the revision of the intent.
	// A repeat returns the draft, without the new object, as long as nothing else
	// changed it.
	FinalizeUpload(ctx context.Context, draftID, attachmentID, objectKey, objectVersion string, now time.Time) (Draft, error)
}

// SendAuthorizationStore keeps what agents may send without a review.
type SendAuthorizationStore interface {
	// CreateSendAuthorization fails with ErrStateConflict when the sender has an
	// ACTIVE one. check gets the mailbox and the sender, which is empty when there
	// is none.
	CreateSendAuthorization(ctx context.Context, a SendAuthorization, check func(Mailbox, SenderIdentity) error) (SendAuthorization, error)
	SendAuthorization(ctx context.Context, mailboxID, id string) (SendAuthorization, error)
	// SendAuthorizations are the newest first.
	SendAuthorizations(ctx context.Context, f SendAuthorizationFilter, p Page) ([]SendAuthorization, error)
	UpdateSendAuthorization(ctx context.Context, mailboxID, id string, next func(SendAuthorization) (SendAuthorization, error)) (SendAuthorization, error)
	SendAuthorizationUsage(ctx context.Context, id string, now time.Time) (Usage, error)
}

// SendAuthorizationFilter picks authorizations of one mailbox.
type SendAuthorizationFilter struct {
	MailboxID string
	State     AuthorizationState // "" for all
	AgentID   string             // "" for all
}

// SubmissionStore queues drafts and keeps what became of them.
type SubmissionStore interface {
	// Submit makes the draft SUBMITTED, reserves its recipients in all quotas and
	// adds an outbox entry: all or nothing. next checks the state and returns the
	// submission. A repeat with the same key and hash returns the recorded one.
	Submit(ctx context.Context, r SubmitRequest, now time.Time, next func(SubmitState) (Submission, error)) (Submission, error)
	Submission(ctx context.Context, mailboxID, id string) (Submission, error)
	// Submissions are the newest first. state "" is all.
	Submissions(ctx context.Context, mailboxID string, state SubmissionState, p Page) ([]Submission, error)
	// UpdateSubmission gives the reserved recipients back when the submission becomes
	// REVOKED_BEFORE_DISPATCH. It fails with ErrAuthorizationRequired when next calls
	// the provider for an agent whose authorization doesn't hold any more.
	UpdateSubmission(ctx context.Context, id string, next func(Submission) (Submission, error)) (Submission, error)
	// SubmissionOf finds the submission of a provider's message.
	SubmissionOf(ctx context.Context, connectionID, providerMessageID string) (Submission, error)
	// ClaimOutbox leases the entries that are due, so that no other worker has them.
	ClaimOutbox(ctx context.Context, now, until time.Time, limit int) ([]OutboxEntry, error)
	// Dispatch returns a queued submission with all that it is checked against.
	Dispatch(ctx context.Context, id string, now time.Time) (DispatchState, error)
	// AcceptSubmission updates the submission, puts a copy into its mailbox when the
	// provider first took it for someone, and finishes the outbox entry or, while a
	// recipient waits, makes it due at retry: all or nothing. It fails with
	// ErrStateConflict when the submission doesn't wait for an answer.
	AcceptSubmission(ctx context.Context, id string, copied MessageContent, to Delivery, retry time.Time, next func(Submission) (Submission, error)) (Submission, error)
	// RetryOutbox gives an entry back; FinishOutbox removes it.
	RetryOutbox(ctx context.Context, submissionID string, notBefore time.Time) error
	FinishOutbox(ctx context.Context, submissionID string) error
	// ThrottleConnection remembers until when a provider asked to wait.
	ThrottleConnection(ctx context.Context, connectionID string, until time.Time) error
	// Suppress stops mail to an address for good. One that is suppressed for good
	// already keeps its reason.
	Suppress(ctx context.Context, address string, why SuppressionReason) error
}

// WebhookStore keeps the verified events of providers until they are processed,
// and their IDs after that.
type WebhookStore interface {
	// SaveWebhook stores an event once, by its connection and ID, and its token once
	// for the signing key, whatever the connection. A repeat of either changes
	// nothing.
	SaveWebhook(ctx context.Context, e StoredWebhook) (repeat bool, err error)
	// ClaimWebhooks leases the events that are due, so that no other worker has them.
	ClaimWebhooks(ctx context.Context, now, until time.Time, limit int) ([]StoredWebhook, error)
	RetryWebhook(ctx context.Context, connectionID, eventID string, notBefore time.Time) error
	// FinishWebhook forgets all but the ID.
	FinishWebhook(ctx context.Context, connectionID, eventID string) error
	// ConfirmEvent remembers an event that the provider's API confirmed, once it was
	// applied. These IDs have nothing to do with those of webhooks, which anybody
	// could make up.
	ConfirmEvent(ctx context.Context, connectionID, eventID string, now time.Time) error
	EventConfirmed(ctx context.Context, connectionID, eventID string) (bool, error)
}

// PullStore keeps how far each mail account was read. Nothing of it is shown.
type PullStore interface {
	// ClaimPull leases the connection that has waited longest, of those that are on,
	// use one of the adapters, receive for a domain or import an inbox, and are due. It fails with
	// ErrNotFound when there is none.
	ClaimPull(ctx context.Context, kinds []AdapterKind, now, until time.Time) (PullLease, error)
	// Checkpoint returns the position for the scope and the bindings of the lease.
	Checkpoint(ctx context.Context, l PullLease, s PullScope) (checkpoint string, found bool, err error)
	// SaveCheckpoint stores it, and forgets those of the connection for any other
	// scope or bindings, so that going back to one can't bring in old mail. It fails
	// with ErrStateConflict when the lease was lost or the bindings have changed.
	SaveCheckpoint(ctx context.Context, l PullLease, s PullScope, checkpoint string) error
	// PullStarted says whether there is a position for the bindings of the lease, for
	// any scope.
	PullStarted(ctx context.Context, l PullLease) (bool, error)
	// DeliverImported is Deliver to the mailbox of the lease's Import, and
	// QuarantineImported is Quarantine for it. Both, and SaveCheckpoint, fail with
	// ErrStateConflict and store nothing when, in the same transaction, the lease was
	// lost, the import isn't ACTIVE as it was leased, its mailbox is gone, or the
	// connection is off or has another credential.
	DeliverImported(ctx context.Context, l PullLease, content MessageContent, to Delivery) error
	QuarantineImported(ctx context.Context, l PullLease, q QuarantinedItem) error
	// ReleasePull ends the lease. The connection is due again at notBefore.
	ReleasePull(ctx context.Context, l PullLease, worked bool, notBefore time.Time) error
}

// QuarantineStore keeps mail that can't be routed.
type QuarantineStore interface {
	// Quarantine stores an item. The same message of a connection is there once for
	// each reason, also after the item is gone.
	Quarantine(ctx context.Context, q QuarantinedItem) (QuarantinedItem, error)
	QuarantinedItem(ctx context.Context, id string) (QuarantinedItem, error)
	QuarantinedItems(ctx context.Context, p Page) ([]QuarantinedItem, error)
	DeleteQuarantined(ctx context.Context, id string, expectedRevision int64) error
	// ReleaseQuarantined delivers the item, removes it and records the request:
	// all or nothing. A repeat of a recorded request does nothing.
	ReleaseQuarantined(ctx context.Context, id string, expectedRevision int64, c MessageContent, to Delivery, r IdempotencyRecord) error
}

// RouteStore finds where inbound mail goes. Both fail with ErrNotFound.
type RouteStore interface {
	DomainNamed(ctx context.Context, name string) (MailDomain, error)
	MailboxWithAddress(ctx context.Context, address string) (Mailbox, error)
}

// EventStore reads the change events, which the other calls write along.
type EventStore interface {
	// Events fails with ErrCursorExpired when events after that one were removed.
	// after 0 is from the oldest that is left.
	Events(ctx context.Context, mailboxID string, after int64, limit int) ([]Event, error)
	// LastEvent is the sequence of the newest event, also if it was removed.
	LastEvent(ctx context.Context, mailboxID string) (int64, error)
}

// IdempotencyStore records requests by their keys, such as webhook events.
type IdempotencyStore interface {
	// Record stores r, or returns the one with the same scope and key. With
	// another request hash it fails with ErrIdempotencyConflict.
	Record(ctx context.Context, r IdempotencyRecord) (recorded IdempotencyRecord, repeat bool, err error)
	// Recorded is Record without storing anything.
	Recorded(ctx context.Context, r IdempotencyRecord) (recorded IdempotencyRecord, repeat bool, err error)
}
