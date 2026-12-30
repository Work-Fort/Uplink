// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"net/http"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	prefixSendTo        = "AGENT_SEND_RECIPIENT_MODE_"
	prefixSendLimit     = "AGENT_SEND_LIMIT_MODE_"
	prefixAuthorization = "AGENT_SEND_AUTHORIZATION_STATE_"
)

func (s *server) authorizationRoutes() {
	const all = "/v1/mailboxes/{id}/send-authorizations"
	const one = all + "/{authorization}"
	a := s.Sending
	s.handle("GET "+all, func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListAgentSendAuthorizationsRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := a.List(r.Context(), by, r.PathValue("id"), optional[domain.AuthorizationState](q.State, prefixAuthorization),
			app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListAgentSendAuthorizationsResponse{NextPageToken: next}
		for _, f := range found {
			out.Authorizations = append(out.Authorizations, toAuthorization(f))
		}
		return ok(out)
	})
	s.handle("POST "+all, func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.CreateAgentSendAuthorizationRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		made, err := a.Create(r.Context(), by, newAuthorization(r.PathValue("id"), &in))
		return answer{http.StatusCreated, toAuthorization(made)}, err
	})
	s.handle("GET "+one, func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		found, err := a.Get(r.Context(), by, r.PathValue("id"), r.PathValue("authorization"))
		return answer{http.StatusOK, toAuthorization(found)}, err
	})
	s.handle("PUT "+one, func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.UpdateAgentSendAuthorizationRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		changed, err := a.Update(r.Context(), by, r.PathValue("id"), r.PathValue("authorization"), authorizationChange(&in))
		return answer{http.StatusOK, toAuthorization(changed)}, err
	})
	s.handle("POST "+one+"/revoke", func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.RevokeAgentSendAuthorizationRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		ended, err := a.Revoke(r.Context(), by, r.PathValue("id"), r.PathValue("authorization"), in.ExpectedRevision)
		return answer{http.StatusOK, toAuthorization(ended)}, err
	})
	s.handle("GET "+one+"/usage", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		id := r.PathValue("authorization")
		used, retry, err := a.Usage(r.Context(), by, r.PathValue("id"), id)
		return answer{http.StatusOK, &uplinkv1.AgentSendAuthorizationUsage{AuthorizationId: id, HourlyUsed: &used.Hour, DailyUsed: &used.Day, RetryAfter: stamp(retry)}}, err
	})
}

// sendRecipients and sendLimits leave a mode that isn't there empty, which is
// refused.
func sendRecipients(p *uplinkv1.AgentSendRecipientPolicy) (out domain.SendRecipients) {
	if m := p.GetMode(); m != 0 {
		out.Mode = enumName[domain.SendRecipientMode](m, prefixSendTo)
	}
	out.Allowed = p.GetAllowedAddresses()
	return out
}

func sendLimits(p *uplinkv1.AgentSendLimitPolicy) (out domain.SendLimits) {
	if p == nil {
		return out
	}
	if p.Mode != 0 {
		out.Mode = enumName[domain.SendLimitMode](p.Mode, prefixSendLimit)
	}
	out.Hourly, out.Daily, out.MaxPerMessage = p.HourlyRecipientLimit, p.DailyRecipientLimit, p.MaxRecipientsPerMessage
	return out
}

func newAuthorization(mailboxID string, m *uplinkv1.CreateAgentSendAuthorizationRequest) domain.SendAuthorization {
	return domain.SendAuthorization{MailboxID: mailboxID, AgentID: m.AgentId, SenderIdentityID: m.SenderIdentityId, ReplyTo: m.ReplyToAddress,
		Recipients: sendRecipients(m.Recipients), Limits: sendLimits(m.Limits)}
}

func authorizationChange(m *uplinkv1.UpdateAgentSendAuthorizationRequest) domain.SendAuthorizationChange {
	return domain.SendAuthorizationChange{ExpectedRevision: m.ExpectedRevision, ReplyTo: m.ReplyToAddress, Recipients: sendRecipients(m.Recipients), Limits: sendLimits(m.Limits),
		ClearHourly: m.ClearHourlyRecipientLimit, ClearDaily: m.ClearDailyRecipientLimit, ClearMaxPerMessage: m.ClearMaxRecipientsPerMessage}
}

func authorizedSubmit(m *uplinkv1.SubmitAuthorizedDraftRequest) domain.AuthorizedSubmit {
	return domain.AuthorizedSubmit{Revision: m.ExpectedRevision, SnapshotHash: m.ExpectedSnapshotHash, AuthorizationID: m.AuthorizationId,
		AuthorizationRevision: m.ExpectedAuthorizationRevision, IdempotencyKey: m.IdempotencyKey}
}

func toAuthorization(a domain.SendAuthorization) *uplinkv1.AgentSendAuthorization {
	out := &uplinkv1.AgentSendAuthorization{Id: a.ID, MailboxId: a.MailboxID, AgentId: a.AgentID, SenderIdentityId: a.SenderIdentityID, ReplyToAddress: a.ReplyTo,
		Recipients: &uplinkv1.AgentSendRecipientPolicy{Mode: enum[uplinkv1.AgentSendRecipientMode](uplinkv1.AgentSendRecipientMode_value, prefixSendTo, string(a.Recipients.Mode)), AllowedAddresses: a.Recipients.Allowed},
		Limits: &uplinkv1.AgentSendLimitPolicy{Mode: enum[uplinkv1.AgentSendLimitMode](uplinkv1.AgentSendLimitMode_value, prefixSendLimit, string(a.Limits.Mode)),
			HourlyRecipientLimit: a.Limits.Hourly, DailyRecipientLimit: a.Limits.Daily, MaxRecipientsPerMessage: a.Limits.MaxPerMessage},
		State: enum[uplinkv1.AgentSendAuthorizationState](uplinkv1.AgentSendAuthorizationState_value, prefixAuthorization, string(a.State)), Revision: a.Revision,
		AuthorizedBy: toActor(a.AuthorizedBy), CreatedAt: stamp(a.CreatedAt), UpdatedAt: stamp(a.UpdatedAt), RevokedAt: stamp(a.RevokedAt)}
	if a.State == domain.AuthorizationRevoked {
		out.RevokedBy = toActor(a.RevokedBy)
	}
	return out
}
