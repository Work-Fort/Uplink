// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// baselineTimeout is for reading what an inbox has now, while the person waits.
const baselineTimeout = 30 * time.Second

// InboxImportStores are the stores that imports of an inbox need.
type InboxImportStores struct {
	Providers domain.ProviderStore
	Mailboxes domain.MailboxStore
	Imports   domain.InboxImportStore
}

// InboxImports has people decide that a whole IMAP or POP3 inbox goes to one mailbox.
// The Puller then does it.
type InboxImports struct {
	stores   InboxImportStores
	auth     *Authorizer
	adapters domain.ProviderRegistry
	secrets  domain.SecretResolver
	pages    *Pager
}

// NewInboxImports returns an InboxImports.
func NewInboxImports(stores InboxImportStores, auth *Authorizer, adapters domain.ProviderRegistry, secrets domain.SecretResolver, pages *Pager) *InboxImports {
	return &InboxImports{stores, auth, adapters, secrets, pages}
}

// InboxImportView is a binding as one caller sees it. MailboxName is "" for one who
// can't see the mailbox.
type InboxImportView struct {
	domain.InboxImport
	MailboxName string
}

// InboxImportPreview is what an import would do now. Readers is one page of them.
type InboxImportPreview struct {
	Connection     domain.ProviderConnection
	Mailbox        domain.Mailbox
	Source         domain.InboxSource
	Mode           domain.ImportMode
	Readers        []domain.Reader
	Total          int
	Next           string
	Agents         bool
	Groups         bool // or teams
	Everyone       bool
	PolicyRevision int64
	BundlesVersion string
	Digest         string
	Existing       *InboxImportView
}

// consenter returns the access when the caller is a person who manages connections.
func (s *InboxImports) consenter(ctx context.Context, by domain.Caller) (domain.Access, domain.PolicyRevision, error) {
	access, policy, err := s.auth.Access(ctx)
	if err == nil && !mayConsent(access, by) {
		err = domain.ErrPermissionDenied
	}
	return access, policy, err
}

func mayConsent(access domain.Access, by domain.Caller) bool {
	return by.Kind == domain.KindUser && access.Granted(by, domain.PermProviderManage, nil)
}

// MayConsent fails with ErrPermissionDenied unless the caller is a person who manages
// connections, which comes before what is wrong with their request.
func (s *InboxImports) MayConsent(ctx context.Context, by domain.Caller) error {
	_, _, err := s.consenter(ctx, by)
	return err
}

// mayImportInto: a mailbox that the caller can't see is as if it didn't exist.
func mayImportInto(access domain.Access, by domain.Caller, m *domain.Mailbox) error {
	switch r := access.Rights(by, m); {
	case r.Manage:
		return nil
	case r.Read:
		return domain.ErrPermissionDenied
	}
	return domain.ErrNotFound
}

func (s *InboxImports) view(ctx context.Context, access domain.Access, by domain.Caller, b domain.InboxImport) (InboxImportView, error) {
	v := InboxImportView{InboxImport: b}
	m, err := s.stores.Mailboxes.Mailbox(ctx, b.MailboxID)
	if errors.Is(err, domain.ErrNotFound) {
		return v, nil
	} else if err != nil {
		return v, err
	}
	if r := access.Rights(by, &m); r.Read || r.Manage {
		v.MailboxName = m.Name
	}
	return v, nil
}

// Import returns the binding of a connection that is ACTIVE, or else its last one, or
// nil. It works for a connection that is off, too.
func (s *InboxImports) Import(ctx context.Context, by domain.Caller, connectionID string) (*InboxImportView, error) {
	access, err := s.auth.need(ctx, by, domain.PermProviderManage)
	if err != nil {
		return nil, err
	}
	if _, err := s.stores.Providers.Connection(ctx, connectionID); err != nil {
		return nil, err
	}
	b, err := s.stores.Imports.LastInboxImport(ctx, connectionID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	v, err := s.view(ctx, access, by, b)
	return &v, err
}

// inboxOf says what the credential of a connection leads to now. It contacts nobody.
func inboxOf(ctx context.Context, adapters domain.ProviderRegistry, secrets domain.SecretResolver, c domain.ProviderConnection) (r domain.InboxReader, secret domain.Secret, source domain.InboxSource, err error) {
	r, ok := adapters[c.Adapter].(domain.InboxReader)
	if !ok || c.Adapter != domain.AdapterIMAPSMTP {
		return r, secret, source, fmt.Errorf("%w: only an IMAP or POP3 connection has an inbox", domain.ErrStateConflict)
	}
	secret, err = secrets.Resolve(ctx, c.CredentialRef)
	if errors.Is(err, domain.ErrNotFound) {
		return r, secret, source, fmt.Errorf("%w: the secret of the connection is missing", domain.ErrStateConflict)
	} else if err != nil {
		return r, secret, source, err
	}
	if source, err = r.Inbox(secret); err != nil { // which has nothing of the secret, but says too much here
		return r, secret, source, fmt.Errorf("%w: the secret of the connection has no valid imap or pop3 section", domain.ErrStateConflict)
	}
	return r, secret, source, nil
}

// facts reads what a consent is about, for a caller who may give it.
func (s *InboxImports) facts(ctx context.Context, access domain.Access, by domain.Caller, connectionID, mailboxID string) (f domain.InboxImportFacts, err error) {
	if f.Mailbox, err = s.stores.Mailboxes.Mailbox(ctx, mailboxID); err != nil {
		return f, err
	}
	if err := mayImportInto(access, by, &f.Mailbox); err != nil {
		return f, err
	}
	if f.Connection, err = s.stores.Providers.Connection(ctx, connectionID); err != nil {
		return f, err
	}
	last, err := s.stores.Imports.LastInboxImport(ctx, connectionID)
	if err == nil {
		f.Last = &last
	} else if !errors.Is(err, domain.ErrNotFound) {
		return f, err
	}
	return f, nil
}

func enabled(c domain.ProviderConnection) error {
	if !c.Enabled {
		return fmt.Errorf("%w: the connection is off", domain.ErrStateConflict)
	}
	return nil
}

// consent is what a person agrees to, with everybody who can read the mailbox now.
func (s *InboxImports) consent(access domain.Access, f domain.InboxImportFacts, source domain.InboxSource, mode domain.ImportMode) (readers []domain.Reader, version, digest string, err error) {
	// Without Hive there are no teams, bundles or agents, and the policy says it all.
	if s.auth.directory != nil && !access.Directory.Complete() {
		return nil, "", "", domain.ErrDirectoryUnavailable
	}
	if access.Directory.Bundles != nil {
		version = access.Directory.Bundles.Version
	}
	readers = access.Readers(&f.Mailbox)
	about := binding{"inbox import consent", f.Connection.ID, strconv.FormatInt(f.Connection.Revision, 10), string(source.Protocol), source.AccountFingerprint, source.Folder,
		f.Mailbox.ID, strconv.FormatInt(f.Mailbox.Revision, 10), string(f.Mailbox.Class), strconv.FormatBool(f.Mailbox.Sensitive), string(mode),
		strconv.FormatInt(f.PolicyRevision, 10), version, strconv.FormatInt(f.LastRevision(), 10), strconv.Itoa(len(readers))}
	for _, r := range readers {
		about = append(about, r.Principal)
	}
	return readers, version, hex.EncodeToString(s.pages.mac(about, nil)), nil
}

// Preview says what an import would do, and changes nothing.
func (s *InboxImports) Preview(ctx context.Context, by domain.Caller, connectionID, mailboxID string, mode domain.ImportMode, r PageRequest) (p InboxImportPreview, err error) {
	access, policy, err := s.consenter(ctx, by)
	if err != nil {
		return p, err
	}
	if err := domain.CheckImportTarget(mailboxID, mode); err != nil {
		return p, err
	}
	if _, err := r.size(); err != nil {
		return p, ofReaders(err)
	}
	f, err := s.facts(ctx, access, by, connectionID, mailboxID)
	if err != nil {
		return p, err
	}
	if err := enabled(f.Connection); err != nil {
		return p, err
	}
	_, _, source, err := inboxOf(ctx, s.adapters, s.secrets, f.Connection)
	if err != nil {
		return p, err
	}
	f.PolicyRevision = policy.Revision
	readers, version, digest, err := s.consent(access, f, source, mode)
	if err != nil {
		return p, err
	}
	p = InboxImportPreview{Connection: f.Connection, Mailbox: f.Mailbox, Source: source, Mode: mode, Total: len(readers), PolicyRevision: policy.Revision, BundlesVersion: version, Digest: digest}
	for _, reader := range readers {
		switch reader.Kind {
		case domain.ReaderAgent:
			p.Agents = true
		case domain.ReaderGroup, domain.ReaderTeam:
			p.Groups = true
		case domain.ReaderEveryone:
			p.Everyone = true
		}
	}
	// The digest has all that a page depends on, so a token ends with any change of it.
	p.Readers, p.Next, err = page(s.pages, s.pages.bind(by, "inbox-import-readers", r.Size, digest), r, func(r domain.Reader) string { return r.Principal },
		func(at domain.Page) (out []domain.Reader, _ error) {
			for _, reader := range readers { // in this order
				if reader.Principal > at.After && len(out) < at.Limit {
					out = append(out, reader)
				}
			}
			return out, nil
		})
	if err != nil {
		return p, ofReaders(err)
	}
	if active := f.Active(); active != nil {
		v, err := s.view(ctx, access, by, *active)
		if err != nil {
			return p, err
		}
		p.Existing = &v
	}
	return p, nil
}

// ofReaders names a field of a page as the preview has it.
func ofReaders(err error) error {
	var field *domain.FieldError
	if errors.As(err, &field) {
		return domain.Invalid("readers_"+field.Field, "%s", field.Reason)
	}
	return err
}

// Set starts an import, when all that the person says they saw is still so.
func (s *InboxImports) Set(ctx context.Context, by domain.Caller, connectionID string, r domain.SetInboxImport) (v InboxImportView, err error) {
	access, policy, err := s.consenter(ctx, by)
	if err != nil {
		return v, err
	}
	if err := r.Validate(); err != nil {
		return v, err
	}
	f, err := s.facts(ctx, access, by, connectionID, r.MailboxID)
	if err != nil {
		return v, err
	}
	if err := enabled(f.Connection); err != nil {
		return v, err
	}
	reader, secret, source, err := inboxOf(ctx, s.adapters, s.secrets, f.Connection)
	if err != nil {
		return v, err
	}
	f.PolicyRevision = policy.Revision
	if _, _, err := s.agreed(access, f, source, r); err != nil {
		return v, err
	}
	read := f.Connection.Revision
	var baseline *domain.InboxPosition
	if r.Mode == domain.ImportNewOnly {
		if baseline, err = readBaseline(ctx, reader, domain.Account{ConnectionID: connectionID, Credential: secret}, source); err != nil {
			return v, err
		}
		// That took its time.
		_, _, now, err := inboxOf(ctx, s.adapters, s.secrets, f.Connection)
		if err != nil {
			return v, err
		}
		if !now.Same(source) {
			return v, domain.ErrConsentConflict
		}
	}
	b, err := s.stores.Imports.SetInboxImport(ctx, connectionID, r.MailboxID, baseline, func(f domain.InboxImportFacts) (b domain.InboxImport, err error) {
		// The policy is the one of access, or the consent is for another one.
		now := domain.Access{Policy: access.Policy, Directory: s.auth.now()}
		if !mayConsent(now, by) {
			return b, domain.ErrPermissionDenied
		}
		if err := mayImportInto(now, by, &f.Mailbox); err != nil {
			return b, err
		}
		if err := enabled(f.Connection); err != nil {
			return b, err
		}
		version, digest, err := s.agreed(now, f, source, r)
		if err == nil && f.Connection.Revision != read {
			err = domain.ErrRevisionConflict // the source and the baseline are of another one
		}
		if err == nil && f.PolicyRevision != policy.Revision {
			err = domain.ErrConsentConflict
		}
		return domain.InboxImport{Mode: r.Mode, Source: source, ConsentDigest: digest, PolicyRevision: f.PolicyRevision, BundlesVersion: version, AuthorizedBy: by.Actor()}, err
	})
	if err != nil {
		return v, err
	}
	slog.Info("a person started the import of a whole inbox", "connection_id", connectionID, "mailbox_id", b.MailboxID, "binding_id", b.ID, "mode", string(b.Mode))
	return s.view(ctx, access, by, b)
}

// agreed checks what the person says they saw against what is so now, and returns the
// digest of the latter.
func (s *InboxImports) agreed(access domain.Access, f domain.InboxImportFacts, source domain.InboxSource, r domain.SetInboxImport) (version, digest string, err error) {
	_, version, digest, err = s.consent(access, f, source, r.Mode)
	if err != nil {
		return "", "", err
	}
	if err := r.Current(f); err != nil {
		return "", "", err
	}
	if r.ExpectedFingerprint != "" && r.ExpectedFingerprint != source.AccountFingerprint || r.ExpectedDigest != "" && r.ExpectedDigest != digest {
		return "", "", domain.ErrConsentConflict
	}
	return version, digest, nil
}

// readBaseline reads where the inbox ends now. It takes no mail.
func readBaseline(ctx context.Context, reader domain.InboxReader, account domain.Account, source domain.InboxSource) (*domain.InboxPosition, error) {
	ctx, cancel := context.WithTimeout(ctx, baselineTimeout)
	defer cancel()
	r, err := reader.Pull(ctx, account, func(domain.PullScope) (string, bool, error) { return "", false, nil })
	if err == nil && !source.Reads(r.Scope) {
		err = errors.New("the adapter read another inbox")
	}
	if err != nil {
		slog.Warn("an inbox could not be read, so its import doesn't start", "connection_id", account.ConnectionID, "err", err)
		return nil, domain.ErrProviderUnavailable
	}
	return &domain.InboxPosition{Scope: r.Scope, Checkpoint: r.Checkpoint}, nil
}

// Revoke ends the import of a connection, which can be off.
func (s *InboxImports) Revoke(ctx context.Context, by domain.Caller, connectionID string, expected int64) (v InboxImportView, err error) {
	access, _, err := s.consenter(ctx, by)
	if err != nil {
		return v, err
	}
	if expected < 1 {
		return v, domain.Invalid("expected_revision", "it is required")
	}
	if _, err := s.stores.Providers.Connection(ctx, connectionID); err != nil {
		return v, err
	}
	b, err := s.stores.Imports.LastInboxImport(ctx, connectionID)
	if err != nil {
		return v, err
	}
	m, err := s.stores.Mailboxes.Mailbox(ctx, b.MailboxID)
	if errors.Is(err, domain.ErrNotFound) {
		m = domain.Mailbox{ID: b.MailboxID, Class: b.MailboxClass}
	} else if err != nil {
		return v, err
	}
	if !access.Rights(by, &m).Manage {
		return v, domain.ErrPermissionDenied
	}
	// No other binding of the connection ever has the revision of this one.
	if err := domain.CheckRevision(expected, b.Revision); err != nil {
		return v, err
	}
	if b, err = s.stores.Imports.RevokeInboxImport(ctx, connectionID, expected, by.Actor()); err != nil {
		return v, err
	}
	slog.Info("a person ended the import of an inbox", "connection_id", connectionID, "binding_id", b.ID)
	return s.view(ctx, access, by, b)
}
