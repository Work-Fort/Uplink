// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
)

// InboxProtocol is how an inbox is read.
type InboxProtocol string

// The protocols of the contract.
const (
	InboxIMAP InboxProtocol = "IMAP"
	InboxPOP3 InboxProtocol = "POP3"
)

// ImportMode says what happens to mail that is in the inbox already.
type ImportMode string

// The modes.
const (
	ImportNewOnly         ImportMode = "NEW_ONLY"
	ImportIncludeExisting ImportMode = "INCLUDE_EXISTING"
)

// ImportState is whether a binding imports mail. REVOKED is final.
type ImportState string

// The states.
const (
	ImportActive  ImportState = "ACTIVE"
	ImportRevoked ImportState = "REVOKED"
)

// ImportEnd says why a binding ended.
type ImportEnd string

// The reasons.
const (
	ImportUserRevoked       ImportEnd = "USER_REVOKED"
	ImportAccountChanged    ImportEnd = "ACCOUNT_CHANGED"
	ImportRemapped          ImportEnd = "REMAPPED"
	ImportConnectionDeleted ImportEnd = "CONNECTION_DELETED"
	ImportMailboxDeleted    ImportEnd = "MAILBOX_DELETED"
)

// InboxSource is the account and the folder that a credential leads to, with nothing
// secret.
type InboxSource struct {
	Protocol InboxProtocol
	Host     string
	Port     int
	Username string
	Folder   string // "" for POP3
	// AccountFingerprint is a hash of all but the folder.
	AccountFingerprint string
}

// Same reports whether both are the same folder of the same account.
func (s InboxSource) Same(o InboxSource) bool {
	return s.Protocol == o.Protocol && s.AccountFingerprint == o.AccountFingerprint && s.Folder == o.Folder
}

// Reads reports whether a position is one of this folder and account.
func (s InboxSource) Reads(p PullScope) bool {
	return strings.EqualFold(string(s.Protocol), p.Protocol) && s.AccountFingerprint == p.AccountFingerprint && s.Folder == p.Folder
}

// InboxReader is a CheckpointPuller whose whole inbox can be imported.
type InboxReader interface {
	CheckpointPuller
	// Inbox says what the credential leads to, and contacts nobody. It fails with
	// ErrUnsupported when that has no inbox.
	Inbox(credential Secret) (InboxSource, error)
}

// InboxImport is a person's decision that a whole inbox goes to one mailbox. A
// connection has at most one that is ACTIVE.
type InboxImport struct {
	ID           string
	ConnectionID string
	MailboxID    string
	MailboxClass MailboxClass
	State        ImportState
	Mode         ImportMode
	Source       InboxSource
	// Revision goes up over all bindings of the connection.
	Revision       int64
	ConsentDigest  string
	PolicyRevision int64
	BundlesVersion string
	AuthorizedBy   Actor
	AuthorizedAt   time.Time
	RevokedBy      Actor // empty when nobody did it
	RevokedAt      time.Time
	Reason         ImportEnd // "" while ACTIVE
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// InboxPosition is how far an inbox was read.
type InboxPosition struct {
	Scope      PullScope
	Checkpoint string
}

// InboxImportFacts are what the database has when a binding is about to be made.
type InboxImportFacts struct {
	Connection     ProviderConnection
	Mailbox        Mailbox
	Last           *InboxImport // ACTIVE or REVOKED; nil when there never was one
	PolicyRevision int64
}

// LastRevision is the revision of the last binding, or 0.
func (f InboxImportFacts) LastRevision() int64 {
	if f.Last == nil {
		return 0
	}
	return f.Last.Revision
}

// Active returns the binding that imports now, or nil.
func (f InboxImportFacts) Active() *InboxImport {
	if f.Last == nil || f.Last.State != ImportActive {
		return nil
	}
	return f.Last
}

// InboxImportStore keeps the decisions, and a record of each change of them.
type InboxImportStore interface {
	// LastInboxImport returns the ACTIVE binding of a connection, or else its last
	// one. It fails with ErrNotFound when there never was one.
	LastInboxImport(ctx context.Context, connectionID string) (InboxImport, error)
	// SetInboxImport makes the binding that next returns ACTIVE, ends the one before
	// it (REMAPPED) and stores where reading starts: all or nothing. Without a
	// baseline it starts with the oldest mail.
	SetInboxImport(ctx context.Context, connectionID, mailboxID string, baseline *InboxPosition, next func(InboxImportFacts) (InboxImport, error)) (InboxImport, error)
	// RevokeInboxImport ends the binding with this revision for a person. It fails
	// with ErrRevisionConflict when that isn't the last one, and with ErrStateConflict
	// when it has ended.
	RevokeInboxImport(ctx context.Context, connectionID string, expectedRevision int64, by Actor) (InboxImport, error)
	// EndInboxImport ends a binding that no longer holds, and does nothing when it
	// has ended or changed since.
	EndInboxImport(ctx context.Context, b InboxImport, why ImportEnd) error
}

// ImportProvenance says which import brought a delivery in.
type ImportProvenance struct {
	BindingID    string
	ConnectionID string
	Protocol     InboxProtocol
	AccountLabel string
	Folder       string
}

// SetInboxImport is a person's choice of a mailbox and a mode. The rest is what they
// saw in a preview, if they looked at one: what is left out isn't checked.
type SetInboxImport struct {
	MailboxID                  string
	Mode                       ImportMode
	ExpectedConnectionRevision int64
	ExpectedMailboxRevision    int64
	ExpectedBindingRevision    *int64
	ExpectedFingerprint        string
	ExpectedDigest             string
}

var hash256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// CheckImportTarget checks the mailbox and the mode of a request.
func CheckImportTarget(mailboxID string, mode ImportMode) error {
	if mailboxID == "" {
		return Invalid("mailbox_id", "it is required")
	}
	if mode != ImportNewOnly && mode != ImportIncludeExisting {
		return Invalid("import_mode", "it is required")
	}
	return nil
}

// Validate checks what the request says by itself.
func (r SetInboxImport) Validate() error {
	if err := CheckImportTarget(r.MailboxID, r.Mode); err != nil {
		return err
	}
	switch {
	case r.ExpectedConnectionRevision < 0:
		return Invalid("expected_connection_revision", "it must be at least 1, or left out")
	case r.ExpectedMailboxRevision < 0:
		return Invalid("expected_mailbox_revision", "it must be at least 1, or left out")
	case r.ExpectedBindingRevision != nil && *r.ExpectedBindingRevision < 1:
		return Invalid("expected_binding_revision", "it must be at least 1, or left out")
	case r.ExpectedFingerprint != "" && !hash256.MatchString(r.ExpectedFingerprint):
		return Invalid("expected_account_fingerprint", "it must be the one of the preview, or left out")
	case r.ExpectedDigest != "" && !hash256.MatchString(r.ExpectedDigest):
		return Invalid("expected_consent_digest", "it must be the one of the preview, or left out")
	}
	return nil
}

// wholePreview reports whether the request has all that a preview always says. Without
// a binding in it, it then says that there was none.
func (r SetInboxImport) wholePreview() bool {
	return r.ExpectedConnectionRevision != 0 && r.ExpectedMailboxRevision != 0 && r.ExpectedFingerprint != "" && r.ExpectedDigest != ""
}

// Current checks the revisions that the person saw.
func (r SetInboxImport) Current(f InboxImportFacts) error {
	active, binding := f.Active(), r.ExpectedBindingRevision
	switch {
	case r.ExpectedConnectionRevision != 0 && r.ExpectedConnectionRevision != f.Connection.Revision,
		r.ExpectedMailboxRevision != 0 && r.ExpectedMailboxRevision != f.Mailbox.Revision,
		binding != nil && (active == nil || active.Revision != *binding),
		binding == nil && active != nil && r.wholePreview():
		return ErrRevisionConflict
	}
	return nil
}

// ---- Who can read a mailbox

// ReaderKind is what a reader is.
type ReaderKind string

// The kinds.
const (
	ReaderUser     ReaderKind = "USER"
	ReaderAgent    ReaderKind = "AGENT"
	ReaderGroup    ReaderKind = "GROUP"
	ReaderTeam     ReaderKind = "TEAM"
	ReaderEveryone ReaderKind = "EVERYONE"
)

// Reader is someone who can read a mailbox, as policy rules name them.
type Reader struct {
	Principal string
	Kind      ReaderKind
}

// Complete reports whether all of the directory and the bundles is known now.
func (d Directory) Complete() bool {
	return d.PrincipalsFresh() && d.TeamsFresh() && d.Bundles != nil && d.BundlesFresh
}

// Readers returns everybody who can read the mailbox now: each person and agent, and
// beside them the groups, the teams and "*" that give the right. Each is there once,
// in the order of their bytes. Whether that is all depends on Directory.Complete.
func (a Access) Readers(m *Mailbox) (out []Reader) {
	names := a.Candidates()
	for member := range a.Directory.Principals {
		names = append(names, string(member.Kind)+":"+member.ID)
	}
	entries := func(principals []string) {
		for _, p := range principals {
			if strings.HasPrefix(p, groupPrefix) || strings.HasPrefix(p, teamPrefix) || p == principalEveryone {
				names = append(names, p)
			}
		}
	}
	for _, r := range a.Policy.Rules {
		entries(r.Principals)
	}
	for _, s := range a.Policy.Assignments {
		entries(s.Principals)
	}
	if a.Directory.Bundles != nil {
		for _, s := range a.Directory.Bundles.Assignments {
			entries(s.Principals)
		}
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if c, one := ParsePrincipal(name); one {
			if a.Rights(c, m).Read {
				kind := ReaderUser
				if c.Kind == KindAgent {
					kind = ReaderAgent
				}
				out = append(out, Reader{name, kind})
			}
			continue
		}
		kind := ReaderGroup
		switch {
		case name == principalEveryone:
			kind = ReaderEveryone
		case strings.HasPrefix(name, teamPrefix):
			kind = ReaderTeam
		case !strings.HasPrefix(name, groupPrefix):
			continue // names nobody
		}
		// A sensitive mailbox is never read through such an entry.
		if !m.Sensitive && len(a.EntrySources(name, PermMailboxRead, Target{Mailbox: m})) > 0 {
			out = append(out, Reader{name, kind})
		}
	}
	return out
}
