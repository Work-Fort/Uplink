// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Direction is a direction of mail.
type Direction string

// The directions.
const (
	Inbound  Direction = "INBOUND"
	Outbound Direction = "OUTBOUND"
)

// VerificationStatus is the state of one direction of a domain.
type VerificationStatus string

// The states.
const (
	StatusUnverified  VerificationStatus = "UNVERIFIED"
	StatusPending     VerificationStatus = "PENDING"
	StatusVerified    VerificationStatus = "VERIFIED"
	StatusFailed      VerificationStatus = "FAILED"
	StatusUnsupported VerificationStatus = "UNSUPPORTED"
)

// DNSRecord is a record that a direction needs.
type DNSRecord struct {
	Type     string             `json:"type"`
	Name     string             `json:"name"`
	Value    string             `json:"value"`
	Priority *int32             `json:"priority,omitempty"`
	Status   VerificationStatus `json:"status"`
}

// DomainCheck is what an adapter found out about a domain's DNS records.
type DomainCheck struct {
	Status  VerificationStatus
	Records []DNSRecord
}

// BindingProof says what exactly was proven.
type BindingProof struct {
	Domain          string
	ConnectionID    string
	BindingRevision int64
	ProvenAt        time.Time
}

// Binding is one direction of a domain: its connection and what is known of it.
type Binding struct {
	ConnectionID  string
	Status        VerificationStatus
	Records       []DNSRecord
	LastCheckedAt time.Time
	Revision      int64
	Proof         *BindingProof
	// EnvelopeProven is Uplink's own evidence, for this binding, that it learns
	// the real recipients. Only for inbound.
	EnvelopeProven bool
}

// MailDomain is a mail domain of the Fort.
type MailDomain struct {
	ID        string
	Name      string
	Outbound  Binding
	Inbound   Binding
	Revision  int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

// NewMailDomain returns a domain that nothing is known of.
func NewMailDomain(name, outboundID, inboundID string) (MailDomain, error) {
	name, err := NormalizeDomain("domain", name)
	return MailDomain{Name: name, Revision: 1,
		Outbound: Binding{ConnectionID: outboundID, Status: StatusUnverified, Revision: 1},
		Inbound:  Binding{ConnectionID: inboundID, Status: StatusUnverified, Revision: 1}}, err
}

// Binding returns a direction.
func (d *MailDomain) Binding(dir Direction) *Binding {
	if dir == Outbound {
		return &d.Outbound
	}
	return &d.Inbound
}

// Proven reports whether mail may pass in the direction: its status is VERIFIED,
// with a proof of exactly the current binding and, inbound, of the envelope.
func (d MailDomain) Proven(dir Direction) bool {
	b := d.Binding(dir)
	return b.ConnectionID != "" && b.Status == StatusVerified && b.Proof != nil && b.Proof.Domain == d.Name &&
		b.Proof.ConnectionID == b.ConnectionID && b.Proof.BindingRevision == b.Revision && (dir == Outbound || b.EnvelopeProven)
}

// DomainPatch binds the directions that are not nil; "" takes the connection away.
type DomainPatch struct {
	ExpectedRevision int64
	OutboundID       *string
	InboundID        *string
}

// Patched returns the domain after p. A direction that gets another connection
// loses its proof; the other one stays as it is.
func (d MailDomain) Patched(p DomainPatch) (MailDomain, error) {
	if err := CheckRevision(p.ExpectedRevision, d.Revision); err != nil {
		return d, err
	}
	next := d
	for dir, id := range map[Direction]*string{Outbound: p.OutboundID, Inbound: p.InboundID} {
		if b := next.Binding(dir); id != nil && *id != b.ConnectionID {
			b.rebind(*id)
			next.Revision = d.Revision + 1
		}
	}
	return next, nil
}

func (b *Binding) rebind(connectionID string) {
	*b = Binding{ConnectionID: connectionID, Status: StatusUnverified, Revision: b.Revision + 1}
}

// CredentialChanged returns the domain after the connection got another
// credential, which can be another account.
func (d MailDomain) CredentialChanged(connectionID string) MailDomain {
	next := d
	for _, dir := range []Direction{Outbound, Inbound} {
		if b := next.Binding(dir); b.ConnectionID == connectionID {
			b.rebind(connectionID)
			next.Revision = d.Revision + 1
		}
	}
	return next
}

// Checked returns the domain after a check of the binding with this connection
// and revision. A result for a binding that has changed since is dropped.
func (d MailDomain) Checked(dir Direction, connectionID string, bindingRevision int64, c DomainCheck, now time.Time) MailDomain {
	if b := d.Binding(dir); b.ConnectionID != connectionID || b.Revision != bindingRevision {
		return d
	}
	next := d
	next.Revision++
	b := next.Binding(dir)
	b.Status, b.Records, b.LastCheckedAt, b.Proof = c.Status, c.Records, now, nil
	if b.Status == StatusVerified && dir == Inbound && !b.EnvelopeProven {
		b.Status = StatusPending // DNS records alone prove no envelope
	}
	if b.Status == StatusVerified {
		b.Proof = &BindingProof{Domain: d.Name, ConnectionID: connectionID, BindingRevision: bindingRevision, ProvenAt: now}
	}
	return next
}

// EnvelopeObserved returns the domain after Uplink saw the provider's trusted
// envelope for this binding. The next check of the direction can then verify it.
func (d MailDomain) EnvelopeObserved(connectionID string, bindingRevision int64) MailDomain {
	if d.Inbound.ConnectionID == "" || d.Inbound.ConnectionID != connectionID || d.Inbound.Revision != bindingRevision || d.Inbound.EnvelopeProven {
		return d
	}
	next := d
	next.Inbound.EnvelopeProven = true
	next.Revision++
	return next
}

var domainName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

// NormalizeDomain returns a domain in lower case. An international one must be in
// its ASCII form.
func NormalizeDomain(field, name string) (string, error) {
	ascii := isASCII(name) // some other letters have an ASCII one as their lower case
	name = strings.ToLower(name)
	if !ascii || len(name) > 253 || !domainName.MatchString(name) {
		return "", Invalid(field, "it must be a domain name, in its ASCII form")
	}
	return name, nil
}

var localPart = regexp.MustCompile("^[a-z0-9!#$%&'*+/=?^_`{|}~-]+(\\.[a-z0-9!#$%&'*+/=?^_`{|}~-]+)*$")

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > unicode.MaxASCII })
}

// NormalizeAddress returns an email address in lower case, and its domain.
func NormalizeAddress(field, address string) (normal, domain string, err error) {
	if !isASCII(address) {
		return "", "", Invalid(field, "it must be an email address")
	}
	normal = strings.ToLower(address)
	at := strings.LastIndexByte(normal, '@')
	if at < 1 || at > 64 || !localPart.MatchString(normal[:at]) {
		return "", "", Invalid(field, "it must be an email address")
	}
	if domain, err = NormalizeDomain(field, normal[at+1:]); err != nil {
		return "", "", Invalid(field, "it must be an email address")
	}
	return normal, domain, nil
}
