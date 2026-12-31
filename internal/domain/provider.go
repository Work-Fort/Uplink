// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// AdapterKind is the adapter that a connection uses.
type AdapterKind string

// The kinds of the contract.
const (
	AdapterResend     AdapterKind = "RESEND"
	AdapterSES        AdapterKind = "AMAZON_SES"
	AdapterCloudflare AdapterKind = "CLOUDFLARE_EMAIL_WORKER"
	AdapterIMAPSMTP   AdapterKind = "IMAP_SMTP"
	AdapterMailgun    AdapterKind = "MAILGUN"
)

// ProviderCapability is something that an adapter can do.
type ProviderCapability string

// The capabilities of the contract.
const (
	CapabilitySubmit         ProviderCapability = "SUBMIT"
	CapabilityInboundWebhook ProviderCapability = "INBOUND_WEBHOOK"
	CapabilityDeliveryEvents ProviderCapability = "DELIVERY_EVENTS"
	CapabilityDomainVerify   ProviderCapability = "DOMAIN_VERIFY"
	CapabilityCheckpointPull ProviderCapability = "CHECKPOINT_PULL"
)

// ProviderConnection is the Fort's own account at a provider.
type ProviderConnection struct {
	ID            string
	Name          string
	Adapter       AdapterKind
	CredentialRef string // the name of a secret, never the secret
	Enabled       bool
	DailyCap      *int64
	MonthlyCap    *int64
	// ThrottledUntil is until when the provider asked to wait.
	ThrottledUntil time.Time
	Revision       int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ConnectionPatch changes what is not nil. A cap is behind two pointers: the
// outer one is nil to keep it, the inner one to have none.
type ConnectionPatch struct {
	ExpectedRevision int64
	Name             *string
	CredentialRef    *string
	Enabled          *bool
	DailyCap         **int64
	MonthlyCap       **int64
}

// Validate checks a new connection.
func (c ProviderConnection) Validate() error {
	if err := checkName("name", c.Name); err != nil {
		return err
	}
	if err := CheckCredentialRef(c.CredentialRef); err != nil {
		return err
	}
	return firstError(checkCap("fort_daily_recipient_cap", c.DailyCap), checkCap("fort_monthly_recipient_cap", c.MonthlyCap))
}

// Patched returns the connection after p, with a new revision if it changed.
func (c ProviderConnection) Patched(p ConnectionPatch) (ProviderConnection, error) {
	if err := CheckRevision(p.ExpectedRevision, c.Revision); err != nil {
		return c, err
	}
	next := c
	set(&next.Name, p.Name)
	set(&next.CredentialRef, p.CredentialRef)
	set(&next.Enabled, p.Enabled)
	set(&next.DailyCap, p.DailyCap)
	set(&next.MonthlyCap, p.MonthlyCap)
	if err := next.Validate(); err != nil {
		return c, err
	}
	if next.Name != c.Name || next.CredentialRef != c.CredentialRef || next.Enabled != c.Enabled ||
		!equalPtr(next.DailyCap, c.DailyCap) || !equalPtr(next.MonthlyCap, c.MonthlyCap) {
		next.Revision++
	}
	return next, nil
}

func set[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

func equalPtr[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func checkCap[T int32 | int64](field string, n *T) error {
	if n != nil && *n < 0 {
		return Invalid(field, "it can't be negative")
	}
	return nil
}

const maxName = 200

// checkName checks a required name; checkText one that may be empty.
func checkName(field, s string) error {
	if strings.TrimSpace(s) == "" {
		return Invalid(field, "it is required")
	}
	return checkText(field, s)
}

func checkText(field, s string) error {
	if len(s) > maxName {
		return Invalid(field, "it is longer than %d bytes", maxName)
	}
	// Line breaks would add headers to a message.
	if hasControl(s) {
		return Invalid(field, "it has control characters")
	}
	return nil
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' })
}

var (
	refName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	// Prefixes of the keys that providers and others give out.
	secretPrefix = regexp.MustCompile(`(?i)^(re_|sk[-_]|pk[-_]|rk[-_]|key-|sg\.|akia|asia|gh[opsur]_|github_pat_|glpat-|xox[a-z]-|whsec_|sfk_|eyj|bearer|basic|aiza|ya29\.)`)
	longRun      = regexp.MustCompile(`[A-Za-z0-9]{20,}`)
)

// CheckCredentialRef takes the name of a secret and refuses what looks like a
// secret itself. The refusal never has the value.
func CheckCredentialRef(ref string) error {
	const field = "credential_ref"
	if ref == "" {
		return Invalid(field, "it is required")
	}
	if !refName.MatchString(ref) {
		return Invalid(field, "it must be the name of a secret: letters, digits, dots, dashes and underscores")
	}
	if secretPrefix.MatchString(ref) || longRun.MatchString(ref) {
		return Invalid(field, "it looks like a secret; send the name of the secret instead")
	}
	return nil
}

// Secret is a resolved credential. Printing or logging it shows nothing.
type Secret struct{ value string }

// NewSecret wraps a credential.
func NewSecret(value string) Secret { return Secret{value} }

// Reveal returns the credential, for the call that needs it.
func (s Secret) Reveal() string { return s.value }

func (Secret) String() string { return "[secret]" }

// GoString hides it from %#v.
func (Secret) GoString() string { return "[secret]" }

// LogValue hides it from slog.
func (Secret) LogValue() slog.Value { return slog.StringValue("[secret]") }

// MarshalText hides it from encoders.
func (Secret) MarshalText() ([]byte, error) { return []byte("[secret]"), nil }

// SecretResolver finds the secret that a credential_ref names. It fails with
// ErrNotFound when there is none, and its errors never have the secret.
type SecretResolver interface {
	Resolve(ctx context.Context, ref string) (Secret, error)
}

// EmailProvider is an adapter. What it can do is in the interfaces that it also
// implements: Submitter, InboundWebhookHandler, DeliveryEventHandler,
// DeliveryProver, DomainVerifier and CheckpointPuller. One that it doesn't is unsupported.
type EmailProvider interface {
	Adapter() AdapterKind
}

// Account is the connection that an adapter works for. It never falls back to
// another one.
type Account struct {
	ConnectionID string
	Credential   Secret
}

// OutgoingMessage is a message to send. IdempotencyKey is the same for each try.
type OutgoingMessage struct {
	IdempotencyKey string
	Content        MessageContent
	// InReplyTo is the Message-ID that it answers, or "".
	InReplyTo string
	// Recipients are the only ones to send it to. Those in Bcc must not be in any
	// header.
	Recipients []Recipient
	// Open reads an attachment of the content.
	Open func(ctx context.Context, o StoredObject) (io.ReadCloser, error)
}

// ErrRejected is a provider's refusal: it didn't take the message and never will.
var ErrRejected = errors.New("the provider refused the message")

// ThrottledError is a provider that didn't take the message, but may later.
type ThrottledError struct {
	Until time.Time
	// Quota says that the account's allowance is used up, and not just its rate.
	Quota bool
}

func (*ThrottledError) Error() string { return "the provider asked to wait" }

// SubmitResult is what the provider answered.
type SubmitResult struct {
	ProviderMessageID string // stays inside Uplink
	AcceptedAt        time.Time
	// Recipients has those that the provider didn't simply accept, by address. One
	// that is QUEUED is unknown: it may have been sent to.
	Recipients map[string]RecipientState
	// NotTaken are those that the provider surely didn't take, but may later. An
	// adapter that names any must take the IdempotencyKey again for only these.
	NotTaken []string
}

// Submitter sends mail.
type Submitter interface {
	EmailProvider
	// IdempotencyWindow is for how long after the first try a repeat with the same
	// IdempotencyKey can't send a message twice. 0: never repeat one.
	IdempotencyWindow() time.Duration
	// Submit fails with ErrRejected or a ThrottledError only when the provider
	// surely didn't take the message. After any other error that is unknown.
	Submit(ctx context.Context, account Account, m OutgoingMessage) (SubmitResult, error)
}

// SubmissionFinder reads what became of a message that Uplink never got an answer
// for, once an event names it.
type SubmissionFinder interface {
	EmailProvider
	// FindSubmission returns the message and the IdempotencyKey that it was sent
	// with, or "" when Uplink didn't send it.
	FindSubmission(ctx context.Context, account Account, providerMessageID string) (r SubmitResult, idempotencyKey string, err error)
}

// Webhook is a call of a provider, with the bytes that it signed.
type Webhook struct {
	Headers map[string][]string
	Body    []byte
	Now     time.Time
}

// WebhookKind is what a webhook event is about.
type WebhookKind string

// The kinds. WebhookOther is for what Uplink has no use for.
const (
	WebhookInbound  WebhookKind = "INBOUND"
	WebhookDelivery WebhookKind = "DELIVERY"
	// WebhookConfirm is a provider that asks whether to send events here.
	WebhookConfirm WebhookKind = "CONFIRM"
	WebhookOther   WebhookKind = "OTHER"
)

// WebhookEvent is a verified event. Payload is what the adapter needs of it
// later, in a form of its own.
type WebhookEvent struct {
	ID      string
	Kind    WebhookKind
	Payload []byte
	// Envelope has the recipients of the SMTP envelope when the provider signed
	// them with the event. It isn't stored.
	Envelope []string
	// Once is there when the signature covers a token and not the body. It isn't
	// stored with the event.
	Once WebhookToken
}

// WebhookToken is a signed token that counts only once, whatever connection and
// route it comes by: all that share the signing key accept its signature.
type WebhookToken struct {
	KeyFingerprint string // a hash of the signing key, or "" without a token
	Token          string
}

// WebhookReader verifies webhooks. What an event is follows from its body, and
// never from the route that it came by.
type WebhookReader interface {
	EmailProvider
	// ReadWebhook checks the signature over the raw bytes with the endpoint's
	// secret, and then its age, before it parses anything. It fails with
	// ErrUnauthenticated when either is wrong, and with ErrUnavailable when that
	// can't be known now.
	ReadWebhook(ctx context.Context, secret Secret, w Webhook) (WebhookEvent, error)
}

// WebhookOptions are how an adapter's webhooks differ from the usual ones.
type WebhookOptions struct {
	// MaxBytes is the largest body, or 0 for the usual limit.
	MaxBytes int64
	// SameCredential: the connection's credential itself verifies them, and not a
	// signing secret next to it.
	SameCredential bool
}

// WebhookOptioner is a WebhookReader with options.
type WebhookOptioner interface {
	WebhookReader
	WebhookOptions() WebhookOptions
}

// WebhookConfirmer answers CONFIRM events.
type WebhookConfirmer interface {
	WebhookReader
	ConfirmWebhook(ctx context.Context, account Account, payload []byte) error
}

// InboundHinter is an InboundWebhookHandler whose events aren't signed themselves.
// They only say where to look, and that must be a domain of the connection.
type InboundHinter interface {
	InboundWebhookHandler
	// InboundDomain returns the domain that the payload of an INBOUND event names.
	InboundDomain(payload []byte) (string, error)
}

// StoredWebhook is an event that waits for its processing.
type StoredWebhook struct {
	ConnectionID string
	WebhookEvent
	ReceivedAt time.Time
	Attempts   int
}

// RecipientProvenance says where the recipients of inbound mail come from.
type RecipientProvenance string

// The provenances. Anything else counts as AMBIGUOUS_UNPROVEN.
const (
	EnvelopeVerified  RecipientProvenance = "ENVELOPE_VERIFIED"
	AmbiguousUnproven RecipientProvenance = "AMBIGUOUS_UNPROVEN"
	// InboxImported is only of deliveries: a person had the whole inbox imported, and
	// nothing proves who the mail was for.
	InboxImported RecipientProvenance = "INBOX_IMPORT"
)

// InboundMessage is mail from a provider. EnvelopeRecipients count only when the
// Provenance is ENVELOPE_VERIFIED: the provider's trusted envelope has them.
// Headers never do.
type InboundMessage struct {
	// ProviderMessageID stays inside Uplink. A mailbox gets each only once.
	ProviderMessageID  string
	Provenance         RecipientProvenance
	EnvelopeRecipients []string
	// Claimed are addresses that the message or the provider names without proof.
	// They only help to tell whether the mail may be this Fort's, and route nothing.
	Claimed []string
	// Unreadable is mail that is over a limit or malformed, or that the provider
	// doesn't hand out. It has no content.
	Unreadable bool
	Content    MessageContent
	// HTML is the formatted body. Uplink makes blocks from it, and the text when
	// Content has none, and doesn't keep it.
	HTML string
	// ThreadID is the first Message-ID of the conversation, as claimed, or "".
	ThreadID string
	// References are the Message-IDs that it answers, as claimed.
	References []string
	// Automated is mail of a list, in bulk or from a program, by its own headers.
	Automated bool
	Files     []InboundFile
	SizeBytes int64
}

// InboundFile is a file in inbound mail.
type InboundFile struct {
	Filename  string
	MediaType string
	Data      []byte
}

// InboundWebhookHandler brings in the mail that webhooks announce.
type InboundWebhookHandler interface {
	WebhookReader
	// FetchInbound gets the message of an INBOUND event from the provider's API. It
	// can fail with a ThrottledError. With an error it still returns the
	// ProviderMessageID and what is Claimed.
	FetchInbound(ctx context.Context, account Account, payload []byte) (InboundMessage, error)
}

// DeliveryEvent is what a provider says of recipients that it names.
type DeliveryEvent struct {
	ProviderMessageID string
	// IdempotencyKey is the one that the message claims to be sent with, or "".
	IdempotencyKey string
	// AcceptedAt is when the provider took the message, if it signed that along with
	// an IdempotencyKey that only the account can set. That proves that the message
	// is the one with this key. Otherwise it is zero, and the provider is asked.
	AcceptedAt time.Time
	Recipients []string
	State      RecipientState
	// Suppress says why the recipients get no more mail, or "".
	Suppress   SuppressionReason
	OccurredAt time.Time
}

// Names says whether the event is about an address.
func (e DeliveryEvent) Names(address string) bool {
	return slices.ContainsFunc(e.Recipients, func(a string) bool { return strings.EqualFold(a, address) })
}

// DeliveryEventHandler reads the news of webhooks about sent mail.
type DeliveryEventHandler interface {
	WebhookReader
	// DeliveryEvents returns the news in the payload of a DELIVERY event.
	DeliveryEvents(payload []byte) ([]DeliveryEvent, error)
}

// DeliveryHint is what an unsigned event claims to be about. It only helps to find
// a submission, and to know which event to wait for.
type DeliveryHint struct {
	EventID           string
	ProviderMessageID string
	// IdempotencyKey is the one that the message seems to be sent with, or "".
	IdempotencyKey string
}

// DeliveryQuery says what to look for. All of it comes from the submission.
type DeliveryQuery struct {
	Domain string // of the sender
	// ProviderMessageID is "" when the provider's answer got lost.
	ProviderMessageID string
	IdempotencyKey    string
	Since, Until      time.Time
}

// ProvenDelivery is an event that the provider's API confirmed. ID is the
// provider's own.
type ProvenDelivery struct {
	ID string
	DeliveryEvent
}

// DeliveryProver has webhooks about sent mail that prove nothing. What they are
// about is read from the provider's API, and only that counts.
type DeliveryProver interface {
	WebhookReader
	// DeliveryHint returns what the payload of a DELIVERY event claims.
	DeliveryHint(payload []byte) (DeliveryHint, error)
	// ProveDeliveries returns what the API has on exactly this message, the oldest
	// first. Events that are missing or unclear are left out.
	ProveDeliveries(ctx context.Context, account Account, q DeliveryQuery) ([]ProvenDelivery, error)
}

// DomainVerifier checks one direction of a domain: its DNS records or, with a mail
// server of the Fort's own, whether the server lets Uplink send.
type DomainVerifier interface {
	EmailProvider
	VerifyDomain(ctx context.Context, account Account, domain string, direction Direction) (DomainCheck, error)
}

// PullScope is what a position in a mail account is good for. A position of one
// scope says nothing in another.
type PullScope struct {
	// AccountFingerprint is a hash of the server and the user, so that another
	// account behind the same credential_ref is noticed.
	AccountFingerprint string
	Protocol           string
	Folder             string // "" when the protocol has none
	// Epoch is IMAP's UIDVALIDITY, or "".
	Epoch string
}

// PullResult is new mail, and the position after it.
type PullResult struct {
	Scope PullScope
	Mail  []InboundMessage
	// Checkpoint is for the store, once all of Mail is safe.
	Checkpoint string
	// More says that there is more mail now.
	More bool
}

// CheckpointPuller fetches new mail from a stored position. It never changes
// anything in the account.
type CheckpointPuller interface {
	EmailProvider
	// Pull asks saved for the position, once it knows the scope. Without one it
	// returns no mail but the position after all that is there now: old mail is never
	// brought in. With the position "" it starts with the oldest. Its errors quote neither the server nor the credential.
	Pull(ctx context.Context, account Account, saved func(PullScope) (checkpoint string, found bool, err error)) (PullResult, error)
}

// PullLease is the right to pull a connection, which one worker has at a time.
type PullLease struct {
	Connection ProviderConnection
	// Import is the ACTIVE import of the whole inbox, or nil.
	Import *InboxImport
	// Bindings identifies the Import with its revision. Without one it identifies the
	// domains that receive through the connection, each with the revision of its binding.
	Bindings string
	Token    string
	Attempts int // since the last success
}

// ProviderRegistry has the adapters of this build.
type ProviderRegistry map[AdapterKind]EmailProvider

// Capabilities lists what the adapter of a kind can do: nothing without one.
func (r ProviderRegistry) Capabilities(kind AdapterKind) (out []ProviderCapability) {
	p := r[kind]
	if _, ok := p.(Submitter); ok {
		out = append(out, CapabilitySubmit)
	}
	if _, ok := p.(InboundWebhookHandler); ok {
		out = append(out, CapabilityInboundWebhook)
	}
	_, events := p.(DeliveryEventHandler)
	if _, ok := p.(DeliveryProver); ok || events {
		out = append(out, CapabilityDeliveryEvents)
	}
	if _, ok := p.(DomainVerifier); ok {
		out = append(out, CapabilityDomainVerify)
	}
	if _, ok := p.(CheckpointPuller); ok {
		out = append(out, CapabilityCheckpointPull)
	}
	return out
}
