// SPDX-License-Identifier: Apache-2.0

package domain

import "time"

// SenderIdentity is an address that one mailbox may send from.
type SenderIdentity struct {
	ID             string
	DomainID       string
	Address        string
	DisplayName    string
	ReplyToAddress string
	MailboxID      string
	Enabled        bool
	// Verified is worked out with each read: the outbound direction of the domain
	// is proven now, or it sends through an enabled mail account of the Fort's own.
	Verified bool
	Revision int64
}

// Validate checks and normalizes a new identity.
func (s *SenderIdentity) Validate() (err error) {
	if s.DomainID == "" {
		return Invalid("domain_id", "it is required")
	}
	if s.MailboxID == "" {
		return Invalid("mailbox_id", "it is required")
	}
	if s.Address, _, err = NormalizeAddress("address", s.Address); err != nil {
		return err
	}
	return s.validateText()
}

func (s *SenderIdentity) validateText() (err error) {
	if s.ReplyToAddress != "" {
		if s.ReplyToAddress, _, err = NormalizeAddress("reply_to_address", s.ReplyToAddress); err != nil {
			return err
		}
	}
	return checkText("display_name", s.DisplayName)
}

// SenderPatch changes what is not nil.
type SenderPatch struct {
	ExpectedRevision int64
	DisplayName      *string
	ReplyToAddress   *string
	Enabled          *bool
}

// Patched returns the identity after p. resnap means that the snapshots of the
// drafts that use it change.
func (s SenderIdentity) Patched(p SenderPatch) (next SenderIdentity, resnap bool, err error) {
	if err := CheckRevision(p.ExpectedRevision, s.Revision); err != nil {
		return s, false, err
	}
	next = s
	set(&next.DisplayName, p.DisplayName)
	set(&next.ReplyToAddress, p.ReplyToAddress)
	set(&next.Enabled, p.Enabled)
	if err := next.validateText(); err != nil {
		return s, false, err
	}
	resnap = next.DisplayName != s.DisplayName || next.ReplyToAddress != s.ReplyToAddress
	if resnap || next.Enabled != s.Enabled {
		next.Revision++
	}
	return next, resnap, nil
}

// SuppressionReason says why an address gets no mail.
type SuppressionReason string

// The reasons.
const (
	SuppressedHardBounce SuppressionReason = "HARD_BOUNCE"
	SuppressedComplaint  SuppressionReason = "COMPLAINT"
	SuppressedManual     SuppressionReason = "MANUAL"
)

// Suppression is an address that the Fort doesn't send to.
type Suppression struct {
	ID        string
	Address   string
	Reason    SuppressionReason
	CreatedAt time.Time
	ExpiresAt time.Time // zero: for good
}
