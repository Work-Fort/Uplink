// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"net/http"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	prefixAdapter     = "PROVIDER_ADAPTER_KIND_"
	prefixCapability  = "PROVIDER_CAPABILITY_"
	prefixStatus      = "DOMAIN_VERIFICATION_STATUS_"
	prefixDirection   = "MAIL_DIRECTION_"
	prefixSuppression = "SUPPRESSION_REASON_"
	prefixClass       = "MAILBOX_CLASS_"
	prefixThrottle    = "THROTTLE_STATE_"
)

func (s *server) adminRoutes() {
	a := s.Admin

	// Provider connections.
	s.handle("GET /v1/providers", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListProviderConnectionsRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := a.Connections(r.Context(), by, app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListProviderConnectionsResponse{NextPageToken: next}
		for _, c := range found {
			out.Connections = append(out.Connections, s.connection(c))
		}
		return ok(out)
	})
	s.handle("POST /v1/providers", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.CreateProviderConnectionRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		c, err := a.CreateConnection(r.Context(), by, domain.ProviderConnection{Name: m.Name, Adapter: enumName[domain.AdapterKind](m.AdapterKind, prefixAdapter),
			CredentialRef: m.CredentialRef, Enabled: m.Enabled, DailyCap: m.FortDailyRecipientCap, MonthlyCap: m.FortMonthlyRecipientCap})
		return answer{http.StatusCreated, s.connection(c)}, err
	})
	s.handle("GET /v1/providers/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		c, err := a.Connection(r.Context(), by, r.PathValue("id"))
		return answer{http.StatusOK, s.connection(c)}, err
	})
	s.handle("PATCH /v1/providers/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.UpdateProviderConnectionRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		c, err := a.UpdateConnection(r.Context(), by, r.PathValue("id"), domain.ConnectionPatch{ExpectedRevision: m.ExpectedRevision, Name: m.Name,
			CredentialRef: m.CredentialRef, Enabled: m.Enabled, DailyCap: capPatch(m.FortDailyRecipientCap), MonthlyCap: capPatch(m.FortMonthlyRecipientCap)})
		return answer{http.StatusOK, s.connection(c)}, err
	})
	s.handle("DELETE /v1/providers/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.DeleteProviderConnectionRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		return answer{status: http.StatusNoContent}, a.DeleteConnection(r.Context(), by, r.PathValue("id"), q.ExpectedRevision)
	})
	s.handle("GET /v1/providers/{id}/quota", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		c, q, err := a.ConnectionQuota(r.Context(), by, r.PathValue("id"))
		return answer{http.StatusOK, &uplinkv1.ProviderQuotaStatus{ConnectionId: c.ID, FortDailyUsed: &q.Usage.Day, FortMonthlyUsed: &q.Usage.Month,
			FortDailyCap: c.DailyCap, FortMonthlyCap: c.MonthlyCap, ThrottleState: throttle(q.State), RetryAfter: stamp(q.RetryAfter)}}, err
	})

	// Domains.
	s.handle("GET /v1/domains", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListDomainsRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := a.Domains(r.Context(), by, app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListDomainsResponse{NextPageToken: next}
		for _, d := range found {
			out.Domains = append(out.Domains, toDomain(d))
		}
		return ok(out)
	})
	s.handle("POST /v1/domains", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.CreateDomainRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		d, err := a.CreateDomain(r.Context(), by, m.Domain, m.OutboundConnectionId, m.InboundConnectionId)
		return answer{http.StatusCreated, toDomain(d)}, err
	})
	s.handle("GET /v1/domains/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		d, err := a.Domain(r.Context(), by, r.PathValue("id"))
		return answer{http.StatusOK, toDomain(d)}, err
	})
	s.handle("PATCH /v1/domains/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.UpdateDomainRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		d, err := a.UpdateDomain(r.Context(), by, r.PathValue("id"), domain.DomainPatch{ExpectedRevision: m.ExpectedRevision,
			OutboundID: m.OutboundConnectionId, InboundID: m.InboundConnectionId})
		return answer{http.StatusOK, toDomain(d)}, err
	})
	s.handle("DELETE /v1/domains/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.DeleteDomainRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		return answer{status: http.StatusNoContent}, a.DeleteDomain(r.Context(), by, r.PathValue("id"), q.ExpectedRevision)
	})
	s.handle("POST /v1/domains/{id}/verify", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.VerifyDomainRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		d, err := a.VerifyDomain(r.Context(), by, r.PathValue("id"), enumName[domain.Direction](m.Direction, prefixDirection), m.ExpectedRevision)
		return answer{http.StatusOK, toDomain(d)}, err
	})

	// Sender identities.
	s.handle("GET /v1/sender-identities", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListSenderIdentitiesRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := a.Senders(r.Context(), by, q.MailboxId, app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListSenderIdentitiesResponse{NextPageToken: next}
		for _, i := range found {
			out.SenderIdentities = append(out.SenderIdentities, toSender(i))
		}
		return ok(out)
	})
	s.handle("POST /v1/sender-identities", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.CreateSenderIdentityRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		i, err := a.CreateSender(r.Context(), by, domain.SenderIdentity{DomainID: m.DomainId, Address: m.Address, DisplayName: m.DisplayName,
			ReplyToAddress: m.ReplyToAddress, MailboxID: m.MailboxId, Enabled: m.Enabled})
		return answer{http.StatusCreated, toSender(i)}, err
	})
	s.handle("PATCH /v1/sender-identities/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.UpdateSenderIdentityRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		i, err := a.UpdateSender(r.Context(), by, r.PathValue("id"), domain.SenderPatch{ExpectedRevision: m.ExpectedRevision, DisplayName: m.DisplayName,
			ReplyToAddress: m.ReplyToAddress, Enabled: m.Enabled})
		return answer{http.StatusOK, toSender(i)}, err
	})
	s.handle("DELETE /v1/sender-identities/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.DeleteSenderIdentityRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		return answer{status: http.StatusNoContent}, a.DeleteSender(r.Context(), by, r.PathValue("id"), q.ExpectedRevision)
	})

	// Suppressions.
	s.handle("GET /v1/suppressions", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListSuppressionsRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := a.Suppressions(r.Context(), by, q.Address, app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListSuppressionsResponse{NextPageToken: next}
		for _, e := range found {
			out.Suppressions = append(out.Suppressions, toSuppression(e))
		}
		return ok(out)
	})
	s.handle("POST /v1/suppressions", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.CreateSuppressionRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		e := domain.Suppression{}
		if m.ExpiresAt != nil {
			e.ExpiresAt = m.ExpiresAt.AsTime()
		}
		e, err := a.CreateSuppression(r.Context(), by, m.Address, e.ExpiresAt)
		return answer{http.StatusCreated, toSuppression(e)}, err
	})
	s.handle("DELETE /v1/suppressions/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		return answer{status: http.StatusNoContent}, a.DeleteSuppression(r.Context(), by, r.PathValue("id"))
	})

	// Mailboxes.
	s.handle("GET /v1/mailboxes", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListMailboxesRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := a.Mailboxes(r.Context(), by, app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListMailboxesResponse{NextPageToken: next}
		for _, m := range found {
			out.Mailboxes = append(out.Mailboxes, toMailbox(m))
		}
		return ok(out)
	})
	s.handle("POST /v1/mailboxes", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.CreateMailboxRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		v, err := a.CreateMailbox(r.Context(), by, domain.Mailbox{Name: m.Name, Addresses: m.Addresses, Class: enumName[domain.MailboxClass](m.MailboxClass, prefixClass),
			Sensitive: m.Sensitive, AssignedAgentID: m.AssignedAgentId, Limits: limits(m.OutboundLimits)})
		return answer{http.StatusCreated, toMailbox(v)}, err
	})
	s.handle("GET /v1/mailboxes/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		v, err := a.Mailbox(r.Context(), by, r.PathValue("id"))
		return answer{http.StatusOK, toMailbox(v)}, err
	})
	s.handle("PATCH /v1/mailboxes/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.UpdateMailboxRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		v, err := a.UpdateMailbox(r.Context(), by, r.PathValue("id"), mailboxPatch(&m))
		return answer{http.StatusOK, toMailbox(v)}, err
	})
	s.handle("GET /v1/mailboxes/{id}/quota", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		m, q, err := a.MailboxQuota(r.Context(), by, r.PathValue("id"))
		return answer{http.StatusOK, &uplinkv1.MailboxQuotaStatus{MailboxId: m.ID, DailyUsed: &q.Usage.Day, HourlyUsed: &q.Usage.Hour,
			DailyCap: m.Limits.DailyCap, HourlyCap: m.Limits.HourlyCap, ThrottleState: throttle(q.State), RetryAfter: stamp(q.RetryAfter)}}, err
	})
}

// capPatch: left out keeps the cap, {} takes it away.
func capPatch(p *uplinkv1.RecipientCapPatch) **int64 {
	if p == nil {
		return nil
	}
	return &p.Recipients
}

func mailboxPatch(m *uplinkv1.UpdateMailboxRequest) domain.MailboxPatch {
	p := domain.MailboxPatch{ExpectedRevision: m.ExpectedRevision, Name: m.Name, Sensitive: m.Sensitive}
	if m.Addresses != nil {
		p.Addresses = &m.Addresses.Values
	}
	if m.OutboundLimits != nil {
		l := limits(m.OutboundLimits)
		p.Limits = &l
	}
	return p
}

func limits(l *uplinkv1.OutboundLimits) domain.OutboundLimits {
	if l == nil {
		return domain.OutboundLimits{}
	}
	return domain.OutboundLimits{DailyCap: l.DailyRecipientCap, HourlyCap: l.HourlyRecipientCap, MaxPerMessage: l.MaxRecipientsPerMessage,
		AllowedRecipients: l.AllowedRecipients, AllowedDomains: l.AllowedRecipientDomains}
}

func throttle(s domain.ThrottleState) uplinkv1.ThrottleState {
	return enum[uplinkv1.ThrottleState](uplinkv1.ThrottleState_value, prefixThrottle, string(s))
}

func (s *server) connection(c domain.ProviderConnection) *uplinkv1.ProviderConnection {
	out := &uplinkv1.ProviderConnection{Id: c.ID, Name: c.Name, AdapterKind: enum[uplinkv1.ProviderAdapterKind](uplinkv1.ProviderAdapterKind_value, prefixAdapter, string(c.Adapter)),
		CredentialRef: c.CredentialRef, Enabled: proto.Bool(c.Enabled), FortDailyRecipientCap: c.DailyCap, FortMonthlyRecipientCap: c.MonthlyCap,
		Revision: c.Revision, CreatedAt: stamp(c.CreatedAt), UpdatedAt: stamp(c.UpdatedAt)}
	for _, can := range s.Admin.Capabilities(c) {
		out.Capabilities = append(out.Capabilities, enum[uplinkv1.ProviderCapability](uplinkv1.ProviderCapability_value, prefixCapability, string(can)))
	}
	return out
}

func status(s domain.VerificationStatus) uplinkv1.DomainVerificationStatus {
	return enum[uplinkv1.DomainVerificationStatus](uplinkv1.DomainVerificationStatus_value, prefixStatus, string(s))
}

func toRecords(b domain.Binding) (out []*uplinkv1.DnsRecord) {
	for _, r := range b.Records {
		out = append(out, &uplinkv1.DnsRecord{Type: r.Type, Name: r.Name, Value: r.Value, Priority: r.Priority, Status: status(r.Status)})
	}
	return out
}

func toProof(b domain.Binding) *uplinkv1.DomainBindingProof {
	if b.Proof == nil {
		return nil
	}
	return &uplinkv1.DomainBindingProof{Domain: b.Proof.Domain, ConnectionId: b.Proof.ConnectionID, BindingRevision: b.Proof.BindingRevision, ProvenAt: stamp(b.Proof.ProvenAt)}
}

func toDomain(d domain.MailDomain) *uplinkv1.Domain {
	return &uplinkv1.Domain{Id: d.ID, Domain: d.Name, OutboundConnectionId: d.Outbound.ConnectionID, InboundConnectionId: d.Inbound.ConnectionID,
		OutboundVerification: &uplinkv1.OutboundDomainVerification{Status: status(d.Outbound.Status), RequiredDnsRecords: toRecords(d.Outbound),
			LastCheckedAt: stamp(d.Outbound.LastCheckedAt), BindingRevision: d.Outbound.Revision, Proof: toProof(d.Outbound)},
		InboundVerification: &uplinkv1.InboundDomainVerification{Status: status(d.Inbound.Status), RequiredDnsRecords: toRecords(d.Inbound),
			LastCheckedAt: stamp(d.Inbound.LastCheckedAt), BindingRevision: d.Inbound.Revision, Proof: toProof(d.Inbound), EnvelopeRoutingVerified: d.Inbound.EnvelopeProven},
		Revision: d.Revision, CreatedAt: stamp(d.CreatedAt), UpdatedAt: stamp(d.UpdatedAt)}
}

func toSender(i domain.SenderIdentity) *uplinkv1.SenderIdentity {
	return &uplinkv1.SenderIdentity{Id: i.ID, DomainId: i.DomainID, Address: i.Address, DisplayName: i.DisplayName, ReplyToAddress: i.ReplyToAddress,
		MailboxId: i.MailboxID, Verified: i.Verified, Enabled: proto.Bool(i.Enabled), Revision: i.Revision}
}

func toSuppression(e domain.Suppression) *uplinkv1.SuppressionEntry {
	return &uplinkv1.SuppressionEntry{Id: e.ID, Address: e.Address, Reason: enum[uplinkv1.SuppressionReason](uplinkv1.SuppressionReason_value, prefixSuppression, string(e.Reason)),
		CreatedAt: stamp(e.CreatedAt), ExpiresAt: stamp(e.ExpiresAt)}
}

func toMailbox(v app.MailboxView) *uplinkv1.Mailbox {
	l := v.Limits
	return &uplinkv1.Mailbox{Id: v.ID, Name: v.Name, Addresses: v.Addresses, MailboxClass: enum[uplinkv1.MailboxClass](uplinkv1.MailboxClass_value, prefixClass, string(v.Class)),
		Sensitive: v.Sensitive, AssignedAgentId: v.AssignedAgentID, UnreadCount: v.Unread, Revision: v.Revision, CreatedAt: stamp(v.CreatedAt), UpdatedAt: stamp(v.UpdatedAt),
		OutboundLimits: &uplinkv1.OutboundLimits{DailyRecipientCap: l.DailyCap, HourlyRecipientCap: l.HourlyCap, MaxRecipientsPerMessage: l.MaxPerMessage,
			AllowedRecipients: l.AllowedRecipients, AllowedRecipientDomains: l.AllowedDomains}}
}
