// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"google.golang.org/protobuf/proto"
)

// remove calls a path of IDs that answers with nothing.
func (c *Client) remove(ctx context.Context, method string, q, in proto.Message, segments ...string) error {
	if err := named(segments...); err != nil {
		return err
	}
	at := path(segments...)
	if q != nil {
		at += query(q)
	}
	return c.call(ctx, method, at, in, nil)
}

// Quarantined lists mail that could not be routed.
func (c *Client) Quarantined(ctx context.Context, q *uplinkv1.ListQuarantinedItemsRequest) (*uplinkv1.ListQuarantinedItemsResponse, error) {
	return ask[uplinkv1.ListQuarantinedItemsResponse](ctx, c, "GET", q, nil, "quarantine")
}

// QuarantinedMessage returns an item with its content.
func (c *Client) QuarantinedMessage(ctx context.Context, item string) (*uplinkv1.QuarantinedMessage, error) {
	return ask[uplinkv1.QuarantinedMessage](ctx, c, "GET", nil, nil, "quarantine", item)
}

// Reprocess tries again to route an item, or releases it to the mailbox of the request.
func (c *Client) Reprocess(ctx context.Context, item string, in *uplinkv1.ReprocessQuarantinedRequest) (*uplinkv1.ReprocessQuarantinedResponse, error) {
	return ask[uplinkv1.ReprocessQuarantinedResponse](ctx, c, "POST", nil, in, "quarantine", item, "reprocess")
}

// Discard deletes an item.
func (c *Client) Discard(ctx context.Context, item string, revision int64) error {
	return c.remove(ctx, "POST", nil, &uplinkv1.DiscardQuarantinedRequest{ExpectedRevision: revision}, "quarantine", item, "discard")
}

// Providers lists the connections to mail providers.
func (c *Client) Providers(ctx context.Context, q *uplinkv1.ListProviderConnectionsRequest) (*uplinkv1.ListProviderConnectionsResponse, error) {
	return ask[uplinkv1.ListProviderConnectionsResponse](ctx, c, "GET", q, nil, "providers")
}

// Provider returns one connection.
func (c *Client) Provider(ctx context.Context, id string) (*uplinkv1.ProviderConnection, error) {
	return ask[uplinkv1.ProviderConnection](ctx, c, "GET", nil, nil, "providers", id)
}

// ProviderQuota returns what the Fort has sent over a connection, and its caps.
func (c *Client) ProviderQuota(ctx context.Context, id string) (*uplinkv1.ProviderQuotaStatus, error) {
	return ask[uplinkv1.ProviderQuotaStatus](ctx, c, "GET", nil, nil, "providers", id, "quota")
}

// CreateProvider makes a connection.
func (c *Client) CreateProvider(ctx context.Context, in *uplinkv1.CreateProviderConnectionRequest) (*uplinkv1.ProviderConnection, error) {
	return ask[uplinkv1.ProviderConnection](ctx, c, "POST", nil, in, "providers")
}

// UpdateProvider changes the fields that are set.
func (c *Client) UpdateProvider(ctx context.Context, id string, in *uplinkv1.UpdateProviderConnectionRequest) (*uplinkv1.ProviderConnection, error) {
	return ask[uplinkv1.ProviderConnection](ctx, c, "PATCH", nil, in, "providers", id)
}

// DeleteProvider deletes a connection.
func (c *Client) DeleteProvider(ctx context.Context, id string, revision int64) error {
	return c.remove(ctx, "DELETE", &uplinkv1.DeleteProviderConnectionRequest{ExpectedRevision: revision}, nil, "providers", id)
}

// InboxImport returns the import of a connection, if it ever had one.
func (c *Client) InboxImport(ctx context.Context, connection string) (*uplinkv1.GetInboxImportResponse, error) {
	return ask[uplinkv1.GetInboxImportResponse](ctx, c, "GET", nil, nil, "providers", connection, "inbox-import")
}

// PreviewInboxImport says what an import would do, and changes nothing.
func (c *Client) PreviewInboxImport(ctx context.Context, connection string, in *uplinkv1.PreviewInboxImportRequest) (*uplinkv1.PreviewInboxImportResponse, error) {
	return ask[uplinkv1.PreviewInboxImportResponse](ctx, c, "POST", nil, in, "providers", connection, "inbox-import", "preview")
}

// SetInboxImport starts an import that a person agreed to.
func (c *Client) SetInboxImport(ctx context.Context, connection string, in *uplinkv1.SetInboxImportRequest) (*uplinkv1.InboxImportBinding, error) {
	return ask[uplinkv1.InboxImportBinding](ctx, c, "PUT", nil, in, "providers", connection, "inbox-import")
}

// RevokeInboxImport ends an import.
func (c *Client) RevokeInboxImport(ctx context.Context, connection string, revision int64) (*uplinkv1.InboxImportBinding, error) {
	return ask[uplinkv1.InboxImportBinding](ctx, c, "POST", nil, &uplinkv1.RevokeInboxImportRequest{ExpectedRevision: revision}, "providers", connection, "inbox-import", "revoke")
}

// Domains lists the mail domains.
func (c *Client) Domains(ctx context.Context, q *uplinkv1.ListDomainsRequest) (*uplinkv1.ListDomainsResponse, error) {
	return ask[uplinkv1.ListDomainsResponse](ctx, c, "GET", q, nil, "domains")
}

// Domain returns one domain.
func (c *Client) Domain(ctx context.Context, id string) (*uplinkv1.Domain, error) {
	return ask[uplinkv1.Domain](ctx, c, "GET", nil, nil, "domains", id)
}

// CreateDomain adds a domain.
func (c *Client) CreateDomain(ctx context.Context, in *uplinkv1.CreateDomainRequest) (*uplinkv1.Domain, error) {
	return ask[uplinkv1.Domain](ctx, c, "POST", nil, in, "domains")
}

// UpdateDomain changes the connections that are set.
func (c *Client) UpdateDomain(ctx context.Context, id string, in *uplinkv1.UpdateDomainRequest) (*uplinkv1.Domain, error) {
	return ask[uplinkv1.Domain](ctx, c, "PATCH", nil, in, "domains", id)
}

// VerifyDomain checks one direction of a domain now.
func (c *Client) VerifyDomain(ctx context.Context, id string, in *uplinkv1.VerifyDomainRequest) (*uplinkv1.Domain, error) {
	return ask[uplinkv1.Domain](ctx, c, "POST", nil, in, "domains", id, "verify")
}

// DeleteDomain deletes a domain.
func (c *Client) DeleteDomain(ctx context.Context, id string, revision int64) error {
	return c.remove(ctx, "DELETE", &uplinkv1.DeleteDomainRequest{ExpectedRevision: revision}, nil, "domains", id)
}

// CreateSender makes a sender identity.
func (c *Client) CreateSender(ctx context.Context, in *uplinkv1.CreateSenderIdentityRequest) (*uplinkv1.SenderIdentity, error) {
	return ask[uplinkv1.SenderIdentity](ctx, c, "POST", nil, in, "sender-identities")
}

// UpdateSender changes the fields that are set.
func (c *Client) UpdateSender(ctx context.Context, id string, in *uplinkv1.UpdateSenderIdentityRequest) (*uplinkv1.SenderIdentity, error) {
	return ask[uplinkv1.SenderIdentity](ctx, c, "PATCH", nil, in, "sender-identities", id)
}

// DeleteSender deletes a sender identity.
func (c *Client) DeleteSender(ctx context.Context, id string, revision int64) error {
	return c.remove(ctx, "DELETE", &uplinkv1.DeleteSenderIdentityRequest{ExpectedRevision: revision}, nil, "sender-identities", id)
}

// Suppressions lists the addresses that get no mail.
func (c *Client) Suppressions(ctx context.Context, q *uplinkv1.ListSuppressionsRequest) (*uplinkv1.ListSuppressionsResponse, error) {
	return ask[uplinkv1.ListSuppressionsResponse](ctx, c, "GET", q, nil, "suppressions")
}

// CreateSuppression stops mail to an address.
func (c *Client) CreateSuppression(ctx context.Context, in *uplinkv1.CreateSuppressionRequest) (*uplinkv1.SuppressionEntry, error) {
	return ask[uplinkv1.SuppressionEntry](ctx, c, "POST", nil, in, "suppressions")
}

// DeleteSuppression allows mail to an address again.
func (c *Client) DeleteSuppression(ctx context.Context, id string) error {
	return c.remove(ctx, "DELETE", nil, nil, "suppressions", id)
}

// SendAuthorizations lists what the agent of a mailbox may send by itself.
func (c *Client) SendAuthorizations(ctx context.Context, mailbox string, q *uplinkv1.ListAgentSendAuthorizationsRequest) (*uplinkv1.ListAgentSendAuthorizationsResponse, error) {
	return ask[uplinkv1.ListAgentSendAuthorizationsResponse](ctx, c, "GET", q, nil, "mailboxes", mailbox, "send-authorizations")
}

// SendAuthorization returns one authorization.
func (c *Client) SendAuthorization(ctx context.Context, mailbox, id string) (*uplinkv1.AgentSendAuthorization, error) {
	return ask[uplinkv1.AgentSendAuthorization](ctx, c, "GET", nil, nil, "mailboxes", mailbox, "send-authorizations", id)
}

// SendAuthorizationUsage returns what was sent under an authorization.
func (c *Client) SendAuthorizationUsage(ctx context.Context, mailbox, id string) (*uplinkv1.AgentSendAuthorizationUsage, error) {
	return ask[uplinkv1.AgentSendAuthorizationUsage](ctx, c, "GET", nil, nil, "mailboxes", mailbox, "send-authorizations", id, "usage")
}

// CreateSendAuthorization lets the agent of a mailbox send.
func (c *Client) CreateSendAuthorization(ctx context.Context, mailbox string, in *uplinkv1.CreateAgentSendAuthorizationRequest) (*uplinkv1.AgentSendAuthorization, error) {
	return ask[uplinkv1.AgentSendAuthorization](ctx, c, "POST", nil, in, "mailboxes", mailbox, "send-authorizations")
}

// UpdateSendAuthorization replaces what an authorization allows.
func (c *Client) UpdateSendAuthorization(ctx context.Context, mailbox, id string, in *uplinkv1.UpdateAgentSendAuthorizationRequest) (*uplinkv1.AgentSendAuthorization, error) {
	return ask[uplinkv1.AgentSendAuthorization](ctx, c, "PUT", nil, in, "mailboxes", mailbox, "send-authorizations", id)
}

// RevokeSendAuthorization ends an authorization.
func (c *Client) RevokeSendAuthorization(ctx context.Context, mailbox, id string, revision int64) (*uplinkv1.AgentSendAuthorization, error) {
	return ask[uplinkv1.AgentSendAuthorization](ctx, c, "POST", nil, &uplinkv1.RevokeAgentSendAuthorizationRequest{ExpectedRevision: revision}, "mailboxes", mailbox, "send-authorizations", id, "revoke")
}

// SubmitAuthorized sends a draft of the calling agent under an authorization.
func (c *Client) SubmitAuthorized(ctx context.Context, mailbox, draft string, in *uplinkv1.SubmitAuthorizedDraftRequest) (*uplinkv1.Submission, error) {
	return ask[uplinkv1.Submission](ctx, c, "POST", nil, in, "mailboxes", mailbox, "drafts", draft, "submit-authorized")
}
