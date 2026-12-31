// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCredentialRefRefusesSecrets(t *testing.T) {
	for _, ref := range []string{"mail-resend", "RESEND_API_KEY", "uplink.main", "550e8400-e29b-41d4-a716-446655440000"} {
		if err := CheckCredentialRef(ref); err != nil {
			t.Errorf("%q: %v", ref, err)
		}
	}
	for _, ref := range []string{
		"", " ", "a b", "../etc/passwd", "a/b", ".hidden", "re_Ab12Cd34_EfGh56", "sk-live-1", "AKIAIOSFODNN7EXAMPLE",
		"SG.abc.def", "whsec_abcd", "0123456789abcdef0123456789abcdef", "Bearer", strings.Repeat("a-", 100), "a\nb",
	} {
		err := CheckCredentialRef(ref)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%q was taken: %v", ref, err)
		} else if len(ref) > 3 && strings.Contains(err.Error(), ref) {
			t.Errorf("%q is in its refusal", ref)
		}
	}
}

func TestAddresses(t *testing.T) {
	if a, d, err := NormalizeAddress("address", "Team.One+x@Mail.Example.COM"); err != nil || a != "team.one+x@mail.example.com" || d != "mail.example.com" {
		t.Errorf("%q, %q, %v", a, d, err)
	}
	for _, a := range []string{"", "team", "@example.com", "team@", "team@example", "te am@example.com", "a@b@example.com", "a..b@example.com",
		"team@exämple.com", "team@example.com\r\nBcc: x@example.org", "<team@example.com>", strings.Repeat("a", 65) + "@example.com"} {
		if _, _, err := NormalizeAddress("address", a); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", a, err)
		}
	}
	s := SenderIdentity{DomainID: "d", MailboxID: "m", Address: "a@example.com", DisplayName: "A\r\nBcc: x@example.org"}
	if err := s.Validate(); !errors.Is(err, ErrInvalid) {
		t.Errorf("a name with a line break: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

func TestThrottle(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 20, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		connection ProviderConnection
		used       Usage
		state      ThrottleState
		retry      time.Time
	}{
		"no caps":       {ProviderConnection{}, Usage{Day: 9, Month: 9}, ThrottleOK, time.Time{}},
		"below":         {ProviderConnection{DailyCap: ptr[int64](10)}, Usage{Day: 9}, ThrottleOK, time.Time{}},
		"day":           {ProviderConnection{DailyCap: ptr[int64](9)}, Usage{Day: 9}, ThrottleFortExhausted, time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)},
		"day and month": {ProviderConnection{DailyCap: ptr[int64](9), MonthlyCap: ptr[int64](9)}, Usage{Day: 9, Month: 9}, ThrottleFortExhausted, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		"cap of 0":      {ProviderConnection{DailyCap: ptr[int64](0)}, Usage{}, ThrottleFortExhausted, time.Time{}},
		"provider":      {ProviderConnection{ThrottledUntil: now.Add(time.Minute)}, Usage{}, ThrottleProvider, now.Add(time.Minute)},
		"provider over": {ProviderConnection{ThrottledUntil: now}, Usage{}, ThrottleOK, time.Time{}},
	} {
		if state, retry := c.connection.Throttle(c.used, now); state != c.state || !retry.Equal(c.retry) {
			t.Errorf("%s: %s until %s", name, state, retry)
		}
	}
	m := Mailbox{Limits: OutboundLimits{HourlyCap: ptr[int64](2)}}
	if state, retry := m.Throttle(Usage{Hour: 2, Day: 2}, now); state != ThrottleMailboxExhausted || !retry.Equal(now.Truncate(time.Hour).Add(time.Hour)) {
		t.Errorf("mailbox: %s until %s", state, retry)
	}
}

func TestInboundNeedsEnvelopeEvidence(t *testing.T) {
	d, err := NewMailDomain("example.com", "con_out", "con_in")
	if err != nil {
		t.Fatal(err)
	}
	now, good := time.Now(), DomainCheck{Status: StatusVerified}
	d = d.Checked(Inbound, "con_in", 1, good, now)
	if d.Inbound.Status != StatusPending || d.Inbound.Proof != nil || d.Proven(Inbound) {
		t.Errorf("DNS records alone verified it: %+v", d.Inbound)
	}
	if d.EnvelopeObserved("con_other", 1).Inbound.EnvelopeProven || d.EnvelopeObserved("con_in", 2).Inbound.EnvelopeProven {
		t.Error("evidence for another binding counted")
	}
	d = d.EnvelopeObserved("con_in", 1).Checked(Inbound, "con_in", 1, good, now)
	if !d.Proven(Inbound) || d.Proven(Outbound) {
		t.Errorf("inbound %v, outbound %v", d.Proven(Inbound), d.Proven(Outbound))
	}
	d = d.CredentialChanged("con_in")
	if d.Proven(Inbound) || d.Inbound.EnvelopeProven || d.Inbound.Revision != 2 || d.Outbound.Revision != 1 {
		t.Errorf("after another credential: %+v", d)
	}
	if late := d.Checked(Inbound, "con_in", 1, good, now); late.Revision != d.Revision || late.Inbound.Status != StatusUnverified {
		t.Error("a late result counted")
	}
	if c := d.Checked(Outbound, "con_out", 1, DomainCheck{Status: StatusUnsupported}, now); c.Proven(Outbound) {
		t.Error("unsupported counts as verified")
	}
}

type onlySubmits struct{ Submitter }

func TestCapabilitiesComeFromTheAdapter(t *testing.T) {
	r := ProviderRegistry{AdapterResend: onlySubmits{}}
	if got := r.Capabilities(AdapterResend); len(got) != 1 || got[0] != CapabilitySubmit {
		t.Errorf("%v", got)
	}
	if got := r.Capabilities(AdapterMailgun); got != nil {
		t.Errorf("a missing adapter can %v", got)
	}
}

func TestEveryCapabilityIsDescribed(t *testing.T) {
	if len(Capabilities) != 14 {
		t.Errorf("%d capabilities", len(Capabilities))
	}
	for _, c := range Capabilities {
		if c.Label == "" || c.Description == "" || c.Category == "" || c.ExplicitOnly && !c.Privileged {
			t.Errorf("%+v", c)
		}
	}
}

func TestSnippet(t *testing.T) {
	for text, want := range map[string]string{
		"":                                      "",
		" \r\n\t ":                              "",
		"Hello,\r\n\r\n  see\tyou\u00a0soon.\n": "Hello, see you soon.",
		strings.Repeat("é", 161):                strings.Repeat("é", 160),
		strings.Repeat("a", 159) + " bcd":       strings.Repeat("a", 159),
	} {
		if got := Snippet(text); got != want {
			t.Errorf("%q gives %q, want %q", text, got, want)
		}
	}
}
