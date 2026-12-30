// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"regexp"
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
// DomainVerifier and CheckpointPuller. One that it doesn't is unsupported.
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
type ThrottledError struct{ Until time.Time }

func (*ThrottledError) Error() string { return "the provider asked to wait" }

// SubmitResult is what the provider answered.
type SubmitResult struct {
	ProviderMessageID string // stays inside Uplink
	AcceptedAt        time.Time
	// Recipients has those that the provider didn't simply accept, by address.
	Recipients map[string]RecipientState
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

// Webhook is a call of a provider, with the bytes that it signed.
type Webhook struct {
	Headers map[string][]string
	Body    []byte
	Now     time.Time
}

// InboundMessage is mail from a provider. EnvelopeRecipients is empty unless the
// provider's trusted envelope has them; headers never count.
type InboundMessage struct {
	EventID            string
	EnvelopeRecipients []string
	Content            MessageContent
	// HTML is the formatted body. Uplink makes blocks from it, and the text when
	// Content has none, and doesn't keep it.
	HTML string
	// ThreadID is the first Message-ID of the conversation, as claimed, or "".
	ThreadID  string
	Files     []InboundFile
	SizeBytes int64
}

// InboundFile is a file in inbound mail.
type InboundFile struct {
	Filename  string
	MediaType string
	Data      []byte
}

// InboundWebhookHandler verifies and reads webhooks with inbound mail.
type InboundWebhookHandler interface {
	EmailProvider
	HandleInbound(ctx context.Context, account Account, w Webhook) ([]InboundMessage, error)
}

// DeliveryEvent is what a provider says of recipients that it names.
type DeliveryEvent struct {
	EventID           string
	ProviderMessageID string
	Recipients        []string
	State             RecipientState
	OccurredAt        time.Time
}

// DeliveryEventHandler verifies and reads webhooks with delivery events.
type DeliveryEventHandler interface {
	EmailProvider
	HandleDeliveryEvents(ctx context.Context, account Account, w Webhook) ([]DeliveryEvent, error)
}

// DomainVerifier checks the DNS records of one direction of a domain.
type DomainVerifier interface {
	EmailProvider
	VerifyDomain(ctx context.Context, account Account, domain string, direction Direction) (DomainCheck, error)
}

// CheckpointPuller fetches new mail from a stored position.
type CheckpointPuller interface {
	EmailProvider
	Pull(ctx context.Context, account Account, checkpoint string) (mail []InboundMessage, next string, err error)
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
	if _, ok := p.(DeliveryEventHandler); ok {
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
