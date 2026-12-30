// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"slices"
	"time"
)

// MailboxClass says whose mailbox it is.
type MailboxClass string

// The classes. No agent opens a mailbox of any other.
const (
	MailboxHuman MailboxClass = "HUMAN"
	MailboxAgent MailboxClass = "AGENT"
)

// OutboundLimits bound what a mailbox may send. A nil cap is none, 0 stops sending.
type OutboundLimits struct {
	DailyCap          *int64
	HourlyCap         *int64
	MaxPerMessage     *int32
	AllowedRecipients []string
	AllowedDomains    []string
}

const maxListed = 1000

func (l *OutboundLimits) normalize() (err error) {
	const at = "outbound_limits."
	if err := firstError(checkCap(at+"daily_recipient_cap", l.DailyCap), checkCap(at+"hourly_recipient_cap", l.HourlyCap),
		checkCap(at+"max_recipients_per_message", l.MaxPerMessage)); err != nil {
		return err
	}
	if l.AllowedRecipients, err = normalizeAddresses(at+"allowed_recipients", l.AllowedRecipients); err != nil {
		return err
	}
	l.AllowedDomains, err = normalizeList(at+"allowed_recipient_domains", l.AllowedDomains, NormalizeDomain)
	return err
}

func (l OutboundLimits) equal(o OutboundLimits) bool {
	return equalPtr(l.DailyCap, o.DailyCap) && equalPtr(l.HourlyCap, o.HourlyCap) && equalPtr(l.MaxPerMessage, o.MaxPerMessage) &&
		slices.Equal(l.AllowedRecipients, o.AllowedRecipients) && slices.Equal(l.AllowedDomains, o.AllowedDomains)
}

func normalizeAddresses(field string, in []string) ([]string, error) {
	return normalizeList(field, in, func(f, s string) (string, error) {
		a, _, err := NormalizeAddress(f, s)
		return a, err
	})
}

func normalizeList(field string, in []string, normal func(field, s string) (string, error)) ([]string, error) {
	if len(in) > maxListed {
		return nil, Invalid(field, "it has more than %d entries", maxListed)
	}
	var out []string
	for _, s := range in {
		n, err := normal(field, s)
		if err != nil {
			return nil, err
		}
		if slices.Contains(out, n) {
			return nil, Invalid(field, "an entry is there twice")
		}
		out = append(out, n)
	}
	return out, nil
}

// Mailbox is a mailbox and its configuration.
type Mailbox struct {
	ID              string
	Name            string
	Addresses       []string
	Class           MailboxClass
	Sensitive       bool
	AssignedAgentID string
	Limits          OutboundLimits
	Revision        int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Validate checks and normalizes a new mailbox.
func (m *Mailbox) Validate() (err error) {
	switch {
	case m.Class != MailboxHuman && m.Class != MailboxAgent:
		return Invalid("mailbox_class", "it is required")
	case m.Class == MailboxAgent && m.Sensitive:
		return Invalid("sensitive", "an agent's mailbox can't be sensitive")
	case m.Class == MailboxAgent && m.AssignedAgentID == "":
		return Invalid("assigned_agent_id", "an agent's mailbox needs it")
	case m.Class == MailboxHuman && m.AssignedAgentID != "":
		return Invalid("assigned_agent_id", "only an agent's mailbox has one")
	}
	if err := checkName("name", m.Name); err != nil {
		return err
	}
	if m.Addresses, err = normalizeAddresses("addresses", m.Addresses); err != nil {
		return err
	}
	return m.Limits.normalize()
}

// MailboxPatch changes what is not nil.
type MailboxPatch struct {
	ExpectedRevision int64
	Name             *string
	Addresses        *[]string
	Sensitive        *bool
	Limits           *OutboundLimits
}

// Patched returns the mailbox after p, by a caller who may manage it. The store
// refuses addresses that are active elsewhere.
func (m Mailbox) Patched(p MailboxPatch, policyAdmin bool) (Mailbox, error) {
	if err := CheckRevision(p.ExpectedRevision, m.Revision); err != nil {
		return m, err
	}
	next := m
	if p.Name != nil {
		if err := checkName("name", *p.Name); err != nil {
			return m, err
		}
		next.Name = *p.Name
	}
	if p.Sensitive != nil && *p.Sensitive != m.Sensitive {
		switch {
		case m.Sensitive:
			return m, ErrSensitiveDowngrade
		case m.Class != MailboxHuman:
			return m, Invalid("sensitive", "an agent's mailbox can't be sensitive")
		case !policyAdmin:
			return m, ErrPermissionDenied
		}
		next.Sensitive = true
	}
	if p.Addresses != nil {
		if m.Sensitive && !policyAdmin {
			return m, ErrPermissionDenied
		}
		list, err := normalizeAddresses("addresses", *p.Addresses)
		if err != nil {
			return m, err
		}
		next.Addresses = list
	}
	if p.Limits != nil {
		next.Limits = *p.Limits
		if err := next.Limits.normalize(); err != nil {
			return m, err
		}
	}
	if next.Name != m.Name || next.Sensitive != m.Sensitive || !slices.Equal(next.Addresses, m.Addresses) || !next.Limits.equal(m.Limits) {
		next.Revision++
	}
	return next, nil
}

// ThrottleState says whether sending works now.
type ThrottleState string

// The states.
const (
	ThrottleOK               ThrottleState = "OK"
	ThrottleProvider         ThrottleState = "PROVIDER_THROTTLED"
	ThrottleMailboxExhausted ThrottleState = "MAILBOX_QUOTA_EXHAUSTED"
	ThrottleFortExhausted    ThrottleState = "FORT_QUOTA_EXHAUSTED"
)

// Usage is how many recipients were sent to, reserved ones included, in the
// current hour, day and month (UTC).
type Usage struct{ Hour, Day, Month int64 }

// The starts of the windows that a time is in.
func hourOf(t time.Time) time.Time { return t.UTC().Truncate(time.Hour) }
func dayOf(t time.Time) time.Time  { return t.UTC().Truncate(24 * time.Hour) }
func monthOf(t time.Time) time.Time {
	y, m, _ := t.UTC().Date()
	return time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
}

// Windows returns the starts of the hour, day and month that t is in.
func Windows(t time.Time) (hour, day, month time.Time) { return hourOf(t), dayOf(t), monthOf(t) }

// latest is when the last of the reached caps ends. A cap of 0 never does.
type latest struct {
	reached, forever bool
	at               time.Time
}

func (l *latest) add(used int64, limit *int64, ends time.Time) {
	if limit == nil || used < *limit {
		return
	}
	l.reached = true
	l.forever = l.forever || *limit == 0
	if ends.After(l.at) {
		l.at = ends
	}
}

func (l latest) retryAfter() time.Time {
	if l.forever {
		return time.Time{}
	}
	return l.at
}

// Throttle says whether the connection can send. A zero time is unknown.
func (c ProviderConnection) Throttle(u Usage, now time.Time) (ThrottleState, time.Time) {
	var l latest
	l.add(u.Day, c.DailyCap, dayOf(now).AddDate(0, 0, 1))
	l.add(u.Month, c.MonthlyCap, monthOf(now).AddDate(0, 1, 0))
	switch {
	case l.reached:
		return ThrottleFortExhausted, l.retryAfter()
	case c.ThrottledUntil.After(now):
		return ThrottleProvider, c.ThrottledUntil
	}
	return ThrottleOK, time.Time{}
}

// Throttle says whether the mailbox itself is over a cap of its own.
func (m Mailbox) Throttle(u Usage, now time.Time) (ThrottleState, time.Time) {
	var l latest
	l.add(u.Hour, m.Limits.HourlyCap, hourOf(now).Add(time.Hour))
	l.add(u.Day, m.Limits.DailyCap, dayOf(now).AddDate(0, 0, 1))
	if l.reached {
		return ThrottleMailboxExhausted, l.retryAfter()
	}
	return ThrottleOK, time.Time{}
}
