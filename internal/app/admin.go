// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const verifyTimeout = 30 * time.Second

// AdminStores are the stores that administration needs.
type AdminStores struct {
	Providers    domain.ProviderStore
	Domains      domain.DomainStore
	Senders      domain.SenderStore
	Suppressions domain.SuppressionStore
	Mailboxes    domain.MailboxStore
	Quotas       domain.QuotaStore
	Imports      domain.InboxImportStore
}

// Admin configures connections, domains, senders, suppressions and mailboxes.
type Admin struct {
	stores   AdminStores
	auth     *Authorizer
	adapters domain.ProviderRegistry
	secrets  domain.SecretResolver
	pages    *Pager
	now      func() time.Time
}

// NewAdmin returns an Admin.
func NewAdmin(stores AdminStores, auth *Authorizer, adapters domain.ProviderRegistry, secrets domain.SecretResolver, pages *Pager, now func() time.Time) *Admin {
	return &Admin{stores, auth, adapters, secrets, pages, now}
}

func (a *Admin) manageProviders(ctx context.Context, by domain.Caller) error {
	_, err := a.auth.need(ctx, by, domain.PermProviderManage)
	return err
}

// ---- Provider connections

// Capabilities are what the adapter of a connection can do.
func (a *Admin) Capabilities(c domain.ProviderConnection) []domain.ProviderCapability {
	return a.adapters.Capabilities(c.Adapter)
}

// Connections lists the connections.
func (a *Admin) Connections(ctx context.Context, by domain.Caller, r PageRequest) ([]domain.ProviderConnection, string, error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return nil, "", err
	}
	return page(a.pages, a.pages.bind(by, "providers", r.Size), r, func(c domain.ProviderConnection) string { return c.ID },
		func(p domain.Page) ([]domain.ProviderConnection, error) {
			return a.stores.Providers.Connections(ctx, p)
		})
}

// checkSecret makes sure that a reference names a secret, and keeps nothing of it.
func (a *Admin) checkSecret(ctx context.Context, ref string) error {
	if err := domain.CheckCredentialRef(ref); err != nil {
		return err
	}
	_, err := a.secrets.Resolve(ctx, ref)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.Invalid("credential_ref", "there is no secret with this name")
	}
	return err
}

// CreateConnection adds a connection.
func (a *Admin) CreateConnection(ctx context.Context, by domain.Caller, c domain.ProviderConnection) (domain.ProviderConnection, error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return c, err
	}
	if err := c.Validate(); err != nil {
		return c, err
	}
	if err := a.checkSecret(ctx, c.CredentialRef); err != nil {
		return c, err
	}
	return a.stores.Providers.CreateConnection(ctx, c)
}

// Connection returns a connection.
func (a *Admin) Connection(ctx context.Context, by domain.Caller, id string) (domain.ProviderConnection, error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return domain.ProviderConnection{}, err
	}
	return a.stores.Providers.Connection(ctx, id)
}

// UpdateConnection changes a connection. Another credential takes the proofs of
// every domain direction that uses it.
func (a *Admin) UpdateConnection(ctx context.Context, by domain.Caller, id string, p domain.ConnectionPatch) (domain.ProviderConnection, error) {
	before, err := a.Connection(ctx, by, id)
	if err != nil {
		return before, err
	}
	if _, err := before.Patched(p); err != nil {
		return before, err
	}
	if p.CredentialRef != nil && *p.CredentialRef != before.CredentialRef {
		if err := a.checkSecret(ctx, *p.CredentialRef); err != nil {
			return before, err
		}
	}
	c, err := a.stores.Providers.UpdateConnection(ctx, id, func(c domain.ProviderConnection) (domain.ProviderConnection, error) { return c.Patched(p) })
	if err == nil && c.CredentialRef != before.CredentialRef {
		a.endForeignImport(ctx, c)
	}
	return c, err
}

// endForeignImport ends the import of an inbox that the connection doesn't lead to any
// more. The Puller does that too, before it reads, so a failure here changes nothing.
func (a *Admin) endForeignImport(ctx context.Context, c domain.ProviderConnection) {
	b, err := a.stores.Imports.LastInboxImport(ctx, c.ID)
	if err == nil && b.State == domain.ImportActive {
		var source domain.InboxSource
		if _, _, source, err = inboxOf(ctx, a.adapters, a.secrets, c); err == nil && !source.Same(b.Source) {
			err = a.stores.Imports.EndInboxImport(ctx, b, domain.ImportAccountChanged)
		}
	}
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		slog.Warn("whether the import of an inbox still holds is checked again later", "connection_id", c.ID, "err", err)
	}
}

// DeleteConnection removes a connection that no domain uses.
func (a *Admin) DeleteConnection(ctx context.Context, by domain.Caller, id string, expected int64) error {
	if err := a.manageProviders(ctx, by); err != nil {
		return err
	}
	return a.stores.Providers.DeleteConnection(ctx, by.Actor(), id, expected)
}

// Quota is what was sent, and whether sending works.
type Quota struct {
	Usage      domain.Usage
	State      domain.ThrottleState
	RetryAfter time.Time // zero when unknown
}

// ConnectionQuota is what the whole Fort has sent through a connection.
func (a *Admin) ConnectionQuota(ctx context.Context, by domain.Caller, id string) (domain.ProviderConnection, Quota, error) {
	c, err := a.Connection(ctx, by, id)
	if err != nil {
		return c, Quota{}, err
	}
	now := a.now()
	used, err := a.stores.Quotas.ConnectionUsage(ctx, id, now)
	if err != nil {
		return c, Quota{}, err
	}
	state, retry := c.Throttle(used, now)
	return c, Quota{used, state, retry}, nil
}

// ---- Domains

// Domains lists the domains.
func (a *Admin) Domains(ctx context.Context, by domain.Caller, r PageRequest) ([]domain.MailDomain, string, error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return nil, "", err
	}
	return page(a.pages, a.pages.bind(by, "domains", r.Size), r, func(d domain.MailDomain) string { return d.ID },
		func(p domain.Page) ([]domain.MailDomain, error) { return a.stores.Domains.Domains(ctx, p) })
}

// CreateDomain adds a domain, unverified in both directions.
func (a *Admin) CreateDomain(ctx context.Context, by domain.Caller, name, outboundID, inboundID string) (domain.MailDomain, error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return domain.MailDomain{}, err
	}
	d, err := domain.NewMailDomain(name, outboundID, inboundID)
	if err != nil {
		return d, err
	}
	return a.stores.Domains.CreateDomain(ctx, d)
}

// Domain returns a domain.
func (a *Admin) Domain(ctx context.Context, by domain.Caller, id string) (domain.MailDomain, error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return domain.MailDomain{}, err
	}
	return a.stores.Domains.Domain(ctx, id)
}

// UpdateDomain binds the directions of a domain.
func (a *Admin) UpdateDomain(ctx context.Context, by domain.Caller, id string, p domain.DomainPatch) (domain.MailDomain, error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return domain.MailDomain{}, err
	}
	return a.stores.Domains.UpdateDomain(ctx, id, func(d domain.MailDomain) (domain.MailDomain, error) { return d.Patched(p) })
}

// DeleteDomain removes a domain that no address is in.
func (a *Admin) DeleteDomain(ctx context.Context, by domain.Caller, id string, expected int64) error {
	if err := a.manageProviders(ctx, by); err != nil {
		return err
	}
	return a.stores.Domains.DeleteDomain(ctx, id, expected)
}

// VerifyDomain checks one direction of a domain with its own connection.
func (a *Admin) VerifyDomain(ctx context.Context, by domain.Caller, id string, dir domain.Direction, expected int64) (domain.MailDomain, error) {
	d, err := a.Domain(ctx, by, id)
	if err != nil {
		return d, err
	}
	if err := domain.CheckRevision(expected, d.Revision); err != nil {
		return d, err
	}
	bound := *d.Binding(dir)
	if bound.ConnectionID == "" {
		return d, fmt.Errorf("%w: the direction has no connection", domain.ErrStateConflict)
	}
	check, err := a.checkDomain(ctx, bound.ConnectionID, d.Name, dir)
	if err != nil {
		return d, err
	}
	// The check took its time: the store drops it when the binding has changed.
	return a.stores.Domains.UpdateDomain(ctx, id, func(now domain.MailDomain) (domain.MailDomain, error) {
		return now.Checked(dir, bound.ConnectionID, bound.Revision, check, a.now()), nil
	})
}

func (a *Admin) checkDomain(ctx context.Context, connectionID, name string, dir domain.Direction) (domain.DomainCheck, error) {
	unsupported := domain.DomainCheck{Status: domain.StatusUnsupported}
	c, err := a.stores.Providers.Connection(ctx, connectionID)
	if err != nil {
		return unsupported, err
	}
	verifier, ok := a.adapters[c.Adapter].(domain.DomainVerifier)
	if !ok {
		return unsupported, nil
	}
	secret, err := a.secrets.Resolve(ctx, c.CredentialRef)
	if errors.Is(err, domain.ErrNotFound) {
		return unsupported, fmt.Errorf("%w: the secret of the connection is missing", domain.ErrStateConflict)
	} else if err != nil {
		return unsupported, err
	}
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	check, err := verifier.VerifyDomain(ctx, domain.Account{ConnectionID: c.ID, Credential: secret}, name, dir)
	switch {
	case errors.Is(err, domain.ErrUnsupported):
		return unsupported, nil
	case err != nil:
		// The cause can quote the provider's answer, so it is neither told nor logged.
		slog.Warn("a provider could not check a domain", "connection_id", c.ID, "direction", string(dir))
		return unsupported, fmt.Errorf("%w: the provider did not answer the check", domain.ErrUnavailable)
	}
	switch check.Status {
	case domain.StatusVerified, domain.StatusPending, domain.StatusFailed, domain.StatusUnsupported:
	default:
		check.Status = domain.StatusFailed
	}
	return check, nil
}

// ---- Sender identities

// Senders lists sender identities: all of them for an administrator, and
// otherwise the usable ones of a mailbox that the caller may write from, or whose
// agent they may let send.
func (a *Admin) Senders(ctx context.Context, by domain.Caller, mailboxID string, r PageRequest) ([]domain.SenderIdentity, string, error) {
	access, _, err := a.auth.Access(ctx)
	if err != nil {
		return nil, "", err
	}
	admin := access.Granted(by, domain.PermProviderManage, nil)
	if !admin {
		if mailboxID == "" {
			return nil, "", domain.ErrPermissionDenied
		}
		m, err := a.stores.Mailboxes.Mailbox(ctx, mailboxID)
		if err != nil {
			return nil, "", err
		}
		if !access.Rights(by, &m).Lookup {
			return nil, "", domain.ErrNotFound
		}
	}
	b := a.pages.bind(by, "sender-identities", r.Size, mailboxID, strconv.FormatBool(admin))
	return page(a.pages, b, r, func(s domain.SenderIdentity) string { return s.ID }, func(p domain.Page) ([]domain.SenderIdentity, error) {
		return a.stores.Senders.Senders(ctx, domain.SenderFilter{MailboxID: mailboxID, UsableOnly: !admin}, p)
	})
}

// CreateSender adds a sender identity.
func (a *Admin) CreateSender(ctx context.Context, by domain.Caller, s domain.SenderIdentity) (domain.SenderIdentity, error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return s, err
	}
	if err := s.Validate(); err != nil {
		return s, err
	}
	return a.stores.Senders.CreateSender(ctx, s)
}

// UpdateSender changes a sender identity, and what drafts with it would send.
func (a *Admin) UpdateSender(ctx context.Context, by domain.Caller, id string, p domain.SenderPatch) (domain.SenderIdentity, error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return domain.SenderIdentity{}, err
	}
	return a.stores.Senders.UpdateSender(ctx, id, func(s domain.SenderIdentity) (domain.SenderIdentity, bool, error) { return s.Patched(p) })
}

// DeleteSender removes a sender identity.
func (a *Admin) DeleteSender(ctx context.Context, by domain.Caller, id string, expected int64) error {
	if err := a.manageProviders(ctx, by); err != nil {
		return err
	}
	return a.stores.Senders.DeleteSender(ctx, id, expected)
}

// ---- Suppressions

// Suppressions lists the suppressed addresses, or finds one.
func (a *Admin) Suppressions(ctx context.Context, by domain.Caller, address string, r PageRequest) (_ []domain.Suppression, _ string, err error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return nil, "", err
	}
	if address != "" {
		if address, _, err = domain.NormalizeAddress("address", address); err != nil {
			return nil, "", err
		}
	}
	return page(a.pages, a.pages.bind(by, "suppressions", r.Size, address), r, func(s domain.Suppression) string { return s.ID },
		func(p domain.Page) ([]domain.Suppression, error) {
			return a.stores.Suppressions.Suppressions(ctx, address, p)
		})
}

// CreateSuppression suppresses an address by hand. A zero time is for good.
func (a *Admin) CreateSuppression(ctx context.Context, by domain.Caller, address string, expires time.Time) (s domain.Suppression, err error) {
	if err := a.manageProviders(ctx, by); err != nil {
		return s, err
	}
	if s.Address, _, err = domain.NormalizeAddress("address", address); err != nil {
		return s, err
	}
	if !expires.IsZero() && !expires.After(a.now()) {
		return s, domain.Invalid("expires_at", "it must be in the future")
	}
	s.Reason, s.ExpiresAt = domain.SuppressedManual, expires
	return a.stores.Suppressions.CreateSuppression(ctx, s)
}

// DeleteSuppression lets mail to an address go again.
func (a *Admin) DeleteSuppression(ctx context.Context, by domain.Caller, id string) error {
	if err := a.manageProviders(ctx, by); err != nil {
		return err
	}
	return a.stores.Suppressions.DeleteSuppression(ctx, id)
}

// ---- Mailboxes

// MailboxView is a mailbox as one caller sees it. Unread is nil for a caller who
// may not read it.
type MailboxView struct {
	domain.Mailbox
	Unread *int64
}

func (a *Admin) view(ctx context.Context, m domain.Mailbox, r domain.Rights) (MailboxView, error) {
	v := MailboxView{Mailbox: m}
	if !r.Read {
		return v, nil
	}
	n, err := a.stores.Mailboxes.UnreadCount(ctx, m.ID)
	v.Unread = &n
	return v, err
}

// visible returns a mailbox that the caller may read or manage. Any other one is
// ErrNotFound, as if it didn't exist.
func (a *Admin) visible(ctx context.Context, by domain.Caller, id string) (domain.Mailbox, domain.Rights, domain.Access, error) {
	access, _, err := a.auth.Access(ctx)
	if err != nil {
		return domain.Mailbox{}, domain.Rights{}, access, err
	}
	m, err := a.stores.Mailboxes.Mailbox(ctx, id)
	if err != nil {
		return m, domain.Rights{}, access, err
	}
	r := access.Rights(by, &m)
	if !r.Read && !r.Manage {
		return domain.Mailbox{}, r, access, domain.ErrNotFound
	}
	return m, r, access, nil
}

// Mailboxes lists the mailboxes that the caller may read or manage. The others
// are left out before the pages are made.
func (a *Admin) Mailboxes(ctx context.Context, by domain.Caller, r PageRequest) ([]MailboxView, string, error) {
	access, _, err := a.auth.Access(ctx)
	if err != nil {
		return nil, "", err
	}
	found, next, err := page(a.pages, a.pages.bind(by, "mailboxes", r.Size), r, func(m domain.Mailbox) string { return m.ID },
		func(p domain.Page) (out []domain.Mailbox, _ error) {
			for {
				batch, err := a.stores.Mailboxes.Mailboxes(ctx, domain.Page{After: p.After, Limit: maxPage})
				if err != nil {
					return nil, err
				}
				for _, m := range batch {
					if rights := access.Rights(by, &m); rights.Read || rights.Manage {
						if out = append(out, m); len(out) == p.Limit {
							return out, nil
						}
					}
				}
				if len(batch) < maxPage {
					return out, nil
				}
				p.After = batch[len(batch)-1].ID
			}
		})
	out := make([]MailboxView, 0, len(found))
	for _, m := range found {
		v, err := a.view(ctx, m, access.Rights(by, &m))
		if err != nil {
			return nil, "", err
		}
		out = append(out, v)
	}
	return out, next, err
}

// CreateMailbox adds a mailbox.
func (a *Admin) CreateMailbox(ctx context.Context, by domain.Caller, m domain.Mailbox) (MailboxView, error) {
	access, err := a.auth.need(ctx, by, domain.PermMailboxManage)
	if err != nil {
		return MailboxView{}, err
	}
	if err := m.Validate(); err != nil {
		return MailboxView{}, err
	}
	if m.Class == domain.MailboxAgent {
		if !access.Directory.PrincipalsFresh() {
			return MailboxView{}, fmt.Errorf("%w: the directory of agents", domain.ErrUnavailable)
		}
		if !access.Directory.HasAgent(m.AssignedAgentID) {
			return MailboxView{}, domain.Invalid("assigned_agent_id", "the directory has no such agent")
		}
	}
	if m, err = a.stores.Mailboxes.CreateMailbox(ctx, m); err != nil {
		return MailboxView{}, err
	}
	return a.view(ctx, m, access.Rights(by, &m))
}

// Mailbox returns a mailbox.
func (a *Admin) Mailbox(ctx context.Context, by domain.Caller, id string) (MailboxView, error) {
	m, r, _, err := a.visible(ctx, by, id)
	if err != nil {
		return MailboxView{}, err
	}
	return a.view(ctx, m, r)
}

// UpdateMailbox changes the configuration of a mailbox.
func (a *Admin) UpdateMailbox(ctx context.Context, by domain.Caller, id string, p domain.MailboxPatch) (MailboxView, error) {
	_, r, access, err := a.visible(ctx, by, id)
	if err != nil {
		return MailboxView{}, err
	}
	if !r.Manage {
		return MailboxView{}, domain.ErrPermissionDenied
	}
	policyAdmin := access.Granted(by, domain.PermPolicyAdmin, nil)
	m, err := a.stores.Mailboxes.UpdateMailbox(ctx, id, func(m domain.Mailbox) (domain.Mailbox, error) { return m.Patched(p, policyAdmin) })
	if err != nil {
		return MailboxView{}, err
	}
	// It can be sensitive now, which takes the right to read from most.
	return a.view(ctx, m, access.Rights(by, &m))
}

// MailboxQuota is what one mailbox has sent. It has no numbers of the Fort.
func (a *Admin) MailboxQuota(ctx context.Context, by domain.Caller, id string) (domain.Mailbox, Quota, error) {
	m, _, _, err := a.visible(ctx, by, id)
	if err != nil {
		return m, Quota{}, err
	}
	now := a.now()
	used, err := a.stores.Quotas.MailboxUsage(ctx, id, now)
	if err != nil {
		return m, Quota{}, err
	}
	q := Quota{Usage: used}
	if q.State, q.RetryAfter = m.Throttle(used, now); q.State != domain.ThrottleOK {
		return m, q, nil
	}
	// Throttled by its connections only when none of them can send.
	connections, err := a.stores.Quotas.SendingConnections(ctx, id)
	if err != nil {
		return m, Quota{}, err
	}
	for i, c := range connections {
		used, err := a.stores.Quotas.ConnectionUsage(ctx, c.ID, now)
		if err != nil {
			return m, Quota{}, err
		}
		state, retry := c.Throttle(used, now)
		if state == domain.ThrottleOK {
			q.State, q.RetryAfter = state, time.Time{}
			return m, q, nil
		}
		if i == 0 || !retry.IsZero() && (q.RetryAfter.IsZero() || retry.Before(q.RetryAfter)) {
			q.State, q.RetryAfter = state, retry
		}
	}
	return m, q, nil
}
