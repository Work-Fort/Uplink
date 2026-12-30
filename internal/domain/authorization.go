// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// SendRecipientMode says who an agent may send to. Anything but these is nobody.
type SendRecipientMode string

// The modes.
const (
	SendToAny       SendRecipientMode = "ANY"
	SendToAllowlist SendRecipientMode = "ALLOWLIST"
)

// SendRecipients is who an agent may send to. Allowed has exact addresses, only
// with ALLOWLIST.
type SendRecipients struct {
	Mode    SendRecipientMode
	Allowed []string
}

// SendLimitMode says whether an authorization limits how much is sent. Anything
// but these is nothing.
type SendLimitMode string

// The modes.
const (
	SendUnlimited SendLimitMode = "UNLIMITED"
	SendLimited   SendLimitMode = "LIMITED"
)

// SendLimits is how much an agent may send. With LIMITED one that is nil doesn't
// limit, and at least one is there.
type SendLimits struct {
	Mode          SendLimitMode
	Hourly        *int64
	Daily         *int64
	MaxPerMessage *int32
}

func (l SendLimits) none() bool { return l.Hourly == nil && l.Daily == nil && l.MaxPerMessage == nil }

// AuthorizationState is whether an authorization can be used. Anything but ACTIVE
// can't.
type AuthorizationState string

// The states. REVOKED is final.
const (
	AuthorizationActive  AuthorizationState = "ACTIVE"
	AuthorizationRevoked AuthorizationState = "REVOKED"
)

// SendAuthorization is a person's decision that an agent of a mailbox may send
// its own drafts without a review of each. It approves no message and opens no
// mailbox. It stays when that person loses their rights.
type SendAuthorization struct {
	ID string
	// MailboxID, AgentID and SenderIdentityID never change.
	MailboxID        string
	AgentID          string
	SenderIdentityID string
	ReplyTo          string // where replies may go; never empty
	Recipients       SendRecipients
	Limits           SendLimits
	State            AuthorizationState
	Revision         int64
	AuthorizedBy     Actor // who chose what it says now
	RevokedBy        Actor
	CreatedAt        time.Time
	UpdatedAt        time.Time
	RevokedAt        time.Time
}

// Validate checks and normalizes a new authorization by itself.
func (a *SendAuthorization) Validate() error {
	if a.AgentID == "" {
		return Invalid("agent_id", "it is required")
	}
	if a.SenderIdentityID == "" {
		return Invalid("sender_identity_id", "it is required")
	}
	if err := checkChoice(&a.ReplyTo, &a.Recipients, a.Limits); err != nil {
		return err
	}
	if a.Limits.Mode == SendLimited && a.Limits.none() {
		return errNoLimit()
	}
	return nil
}

func errNoLimit() error {
	return Invalid("limits", "at least one limit is needed; choose UNLIMITED for none")
}

// checkChoice checks what both a new authorization and a change of one say.
func checkChoice(replyTo *string, to *SendRecipients, l SendLimits) (err error) {
	if *replyTo, _, err = NormalizeAddress("reply_to_address", *replyTo); err != nil {
		return err
	}
	const list = "recipients.allowed_addresses"
	switch to.Mode {
	case SendToAny:
		if len(to.Allowed) > 0 {
			return Invalid(list, "it is only for ALLOWLIST")
		}
		to.Allowed = nil
	case SendToAllowlist:
		if len(to.Allowed) == 0 {
			return Invalid(list, "it is required for ALLOWLIST")
		}
		out, seen := make([]string, 0, len(to.Allowed)), map[string]bool{}
		for _, a := range to.Allowed {
			address, _, err := NormalizeAddress(list, a)
			if err != nil {
				return err
			}
			if strings.Contains(address, "*") { // it would look like a pattern, and there are none
				return Invalid(list, "it must be an exact email address")
			}
			if seen[address] {
				return Invalid(list, "an address is there twice")
			}
			seen[address] = true
			out = append(out, address)
		}
		to.Allowed = out
	default:
		return Invalid("recipients.mode", "it is required")
	}
	switch l.Mode {
	case SendUnlimited:
		if !l.none() {
			return Invalid("limits", "UNLIMITED has no limits")
		}
	case SendLimited:
		return firstError(checkLimit("limits.hourly_recipient_limit", l.Hourly), checkLimit("limits.daily_recipient_limit", l.Daily),
			checkLimit("limits.max_recipients_per_message", l.MaxPerMessage))
	default:
		return Invalid("limits.mode", "it is required")
	}
	return nil
}

func checkLimit[T int32 | int64](field string, n *T) error {
	if n != nil && *n < 1 {
		return Invalid(field, "it must be at least 1; revoke the authorization to stop the agent")
	}
	return nil
}

// Fits says whether a new authorization can be made for this mailbox and sender.
// active is whether a fresh directory has the agent as ACTIVE, and granted whether
// it may read the mailbox, which in a person's one only its own grant gives it.
func (a SendAuthorization) Fits(m Mailbox, s SenderIdentity, active, granted bool) error {
	switch {
	case m.Class == MailboxAgent && a.AgentID != m.AssignedAgentID:
		return Invalid("agent_id", "the mailbox is assigned to another agent")
	case s.ID == "" || s.MailboxID != m.ID:
		return Invalid("sender_identity_id", "the mailbox has no such sender")
	case !active:
		return fmt.Errorf("%w: the agent isn't known to be active", ErrStateConflict)
	case m.Class != MailboxAgent && !granted:
		return Invalid("agent_id", "the agent has no access to the mailbox")
	case !s.Verified || !s.Enabled:
		return fmt.Errorf("%w: the sender can't be used now", ErrStateConflict)
	}
	return nil
}

// SendAuthorizationChange replaces ReplyTo and Recipients. With LIMITED, a limit
// that is nil stays as it is unless its Clear field removes it.
type SendAuthorizationChange struct {
	ExpectedRevision   int64
	ReplyTo            string
	Recipients         SendRecipients
	Limits             SendLimits
	ClearHourly        bool
	ClearDaily         bool
	ClearMaxPerMessage bool
}

// Validate checks and normalizes what the change says by itself.
func (c *SendAuthorizationChange) Validate() error {
	if c.ExpectedRevision < 1 {
		return Invalid("expected_revision", "it is required")
	}
	if err := checkChoice(&c.ReplyTo, &c.Recipients, c.Limits); err != nil {
		return err
	}
	for _, l := range []struct {
		field      string
		clear, set bool
	}{{"clear_hourly_recipient_limit", c.ClearHourly, c.Limits.Hourly != nil}, {"clear_daily_recipient_limit", c.ClearDaily, c.Limits.Daily != nil},
		{"clear_max_recipients_per_message", c.ClearMaxPerMessage, c.Limits.MaxPerMessage != nil}} {
		if l.clear && c.Limits.Mode != SendLimited {
			return Invalid(l.field, "it is only for LIMITED")
		}
		if l.clear && l.set {
			return Invalid(l.field, "the same limit is given")
		}
	}
	return nil
}

// kept is the value of a limit after a change.
func kept[T any](now, given *T, clear bool) *T {
	switch {
	case given != nil:
		return given
	case clear:
		return nil
	}
	return now
}

// Changed returns the authorization after a valid change by a person. The current
// values change nothing.
func (a SendAuthorization) Changed(c SendAuthorizationChange, by Actor, now time.Time) (SendAuthorization, error) {
	if err := a.changeable(c.ExpectedRevision); err != nil {
		return a, err
	}
	next := a
	next.ReplyTo, next.Recipients, next.Limits = c.ReplyTo, c.Recipients, c.Limits
	if c.Limits.Mode == SendLimited {
		was := a.Limits
		next.Limits.Hourly = kept(was.Hourly, c.Limits.Hourly, c.ClearHourly)
		next.Limits.Daily = kept(was.Daily, c.Limits.Daily, c.ClearDaily)
		next.Limits.MaxPerMessage = kept(was.MaxPerMessage, c.Limits.MaxPerMessage, c.ClearMaxPerMessage)
		if next.Limits.none() {
			return a, errNoLimit()
		}
	}
	if a.says(next) {
		return a, nil
	}
	next.AuthorizedBy, next.UpdatedAt = by, now
	next.Revision++
	return next, nil
}

// says reports whether two authorizations allow the same.
func (a SendAuthorization) says(b SendAuthorization) bool {
	l, m := a.Limits, b.Limits
	return a.ReplyTo == b.ReplyTo && a.Recipients.Mode == b.Recipients.Mode &&
		slices.Equal(slices.Sorted(slices.Values(a.Recipients.Allowed)), slices.Sorted(slices.Values(b.Recipients.Allowed))) &&
		l.Mode == m.Mode && equalPtr(l.Hourly, m.Hourly) && equalPtr(l.Daily, m.Daily) && equalPtr(l.MaxPerMessage, m.MaxPerMessage)
}

func (a SendAuthorization) changeable(expected int64) error {
	if err := CheckRevision(expected, a.Revision); err != nil {
		return err
	}
	if a.State != AuthorizationActive {
		return fmt.Errorf("%w: the authorization was revoked", ErrStateConflict)
	}
	return nil
}

// Revoked returns the authorization after its end. Who authorized it stays.
func (a SendAuthorization) Revoked(expected int64, by Actor, now time.Time) (SendAuthorization, error) {
	if err := a.changeable(expected); err != nil {
		return a, err
	}
	a.State, a.RevokedBy, a.RevokedAt, a.UpdatedAt = AuthorizationRevoked, by, now, now
	a.Revision++
	return a, nil
}

// RetryAfter is when a limit that is reached has room again, or zero.
func (a SendAuthorization) RetryAfter(u Usage, now time.Time) time.Time {
	if a.Limits.Mode != SendLimited {
		return time.Time{}
	}
	var l latest
	l.add(u.Hour, a.Limits.Hourly, hourOf(now).Add(time.Hour))
	l.add(u.Day, a.Limits.Daily, dayOf(now).AddDate(0, 0, 1))
	return l.retryAfter()
}

// SendProvenance says under which authorization an agent sent a message. Nobody
// approved the message itself.
type SendProvenance struct {
	AuthorizationID string
	Revision        int64 // the one that the submission is bound to
	AuthorizedBy    Actor // as it was at that revision
}

// permits says whether the authorization is one for this draft of the agent.
func (a SendAuthorization) permits(d Draft, agentID string) bool {
	return a.ID != "" && a.State == AuthorizationActive && a.AgentID == agentID && a.MailboxID == d.MailboxID && a.SenderIdentityID == d.SenderIdentityID
}

// covers says whether the message is one that the choice allows at all.
func (a SendAuthorization) covers(d Draft, rs []Recipient) error {
	outside := func(what string) error { return fmt.Errorf("%w: %s", ErrOutsideAuthorization, what) }
	replies := d.ResolvedReplyTo()
	if len(replies) == 0 {
		replies = []EmailAddress{d.From}
	}
	for _, r := range replies {
		if r.Address != a.ReplyTo {
			return outside("the Reply-To is another one")
		}
	}
	switch a.Recipients.Mode {
	case SendToAny:
	case SendToAllowlist:
		for _, r := range rs {
			if !slices.Contains(a.Recipients.Allowed, r.Address) {
				return outside("a recipient isn't allowed")
			}
		}
	default:
		return outside("it allows nobody")
	}
	l, n := a.Limits, int64(len(rs))
	switch {
	case l.Mode == SendUnlimited:
		return nil
	case l.Mode != SendLimited || l.none():
		return outside("it allows nothing")
	case l.MaxPerMessage != nil && n > int64(*l.MaxPerMessage), over(0, n, l.Hourly), over(0, n, l.Daily):
		return outside("the message has too many recipients")
	}
	return nil
}

// room says whether the limits have room for n more recipients now.
func (a SendAuthorization) room(u Usage, n int64) bool {
	return a.Limits.Mode == SendUnlimited || !over(u.Hour, n, a.Limits.Hourly) && !over(u.Day, n, a.Limits.Daily)
}

// Holds says whether the submission of an agent still has the authorization that
// it is bound to.
func (s Submission) Holds(a SendAuthorization) bool {
	p := s.Authorization
	return p != nil && a.ID == p.AuthorizationID && a.Revision == p.Revision && a.State == AuthorizationActive &&
		a.AgentID == s.SubmittedBy.ID && a.MailboxID == s.MailboxID && a.SenderIdentityID == s.SenderIdentityID
}

// AuthorizedSubmit is what an agent says when it sends its draft.
type AuthorizedSubmit struct {
	Revision              int64
	SnapshotHash          string
	AuthorizationID       string
	AuthorizationRevision int64
	IdempotencyKey        string
}

// Validate checks that it is complete.
func (r AuthorizedSubmit) Validate() error {
	switch {
	case r.Revision < 1:
		return Invalid("expected_revision", "it is required")
	case r.SnapshotHash == "":
		return Invalid("expected_snapshot_hash", "it is required")
	case r.AuthorizationID == "":
		return Invalid("authorization_id", "it is required")
	case r.AuthorizationRevision < 1:
		return Invalid("expected_authorization_revision", "it is required")
	}
	return CheckIdempotencyKey(r.IdempotencyKey)
}

// Authorized is Submission for an agent that sends its own draft without a review.
func (s SubmitState) Authorized(by Actor, r AuthorizedSubmit) (Submission, error) {
	d, a := s.Draft, s.Authorization
	if d.Status != DraftEditing {
		return Submission{}, fmt.Errorf("%w: the draft was submitted, or waits for a person", ErrStateConflict)
	}
	if err := d.CheckSnapshot(r.Revision, r.SnapshotHash); err != nil {
		return Submission{}, err
	}
	rs, err := d.someone()
	if err != nil {
		return Submission{}, err
	}
	if !a.permits(d, by.ID) {
		return Submission{}, ErrAuthorizationRequired
	}
	if a.Revision != r.AuthorizationRevision {
		return Submission{}, ErrAuthorizationConflict
	}
	if err := a.covers(d, rs); err != nil {
		return Submission{}, err
	}
	if !a.room(s.AuthorizationUsage, int64(len(rs))) {
		return Submission{}, ErrQuotaExhausted
	}
	out, err := s.queue(by, r.SnapshotHash, rs)
	out.Authorization = &SendProvenance{AuthorizationID: a.ID, Revision: a.Revision, AuthorizedBy: a.AuthorizedBy}
	return out, err
}
