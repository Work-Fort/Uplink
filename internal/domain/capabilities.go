// SPDX-License-Identifier: Apache-2.0

package domain

// The permissions of Uplink.
const (
	PermPolicyRead          = "uplink:policy:read"
	PermPolicyAdmin         = "uplink:policy:admin"
	PermProviderManage      = "uplink:provider:manage"
	PermMailboxManage       = "uplink:mailbox:manage"
	PermMailboxRead         = "uplink:mailbox:read"
	PermMailboxReadSens     = "uplink:mailbox:read_sensitive"
	PermMailboxDraft        = "uplink:mailbox:draft"
	PermMailboxSend         = "uplink:mailbox:send"
	PermMailboxApproveSend  = "uplink:mailbox:approve_send"
	PermMailboxAuthorize    = "uplink:mailbox:authorize_send"
	PermQuarantineManage    = "uplink:quarantine:manage"
	PermStorageReadTotals   = "uplink:storage:read_totals"
	PermStoragePrune        = "uplink:storage:prune"
	PermStorageReadReclaim  = "uplink:storage:read_reclaim_impact"
	ScopeMailbox            = "mailbox"
	ServiceName             = "uplink"
	anyPermission           = "*"
	principalEveryone       = "*"
	groupPrefix, teamPrefix = "group:", "team:"
)

// Capability is one permission that Uplink checks.
type Capability struct {
	Name string
	// Category, Label and Description are shown to people. The team's Lead wrote
	// them; don't change them here on your own.
	Category    string
	Label       string
	Description string
	// Privileged: only a policy admin changes who has it.
	Privileged bool
	// ExplicitOnly: only a rule that names it grants it.
	ExplicitOnly bool
	// ByMailbox: the scope key "mailbox" narrows it.
	ByMailbox bool
}

// Capabilities are all of them, in the order that they are listed.
var Capabilities = []Capability{
	{Name: PermPolicyRead, Category: "Access", Label: "View access rules",
		Description: "View Uplink permissions and who has access."},
	{Name: PermPolicyAdmin, Category: "Access", Label: "Manage access rules",
		Description: "Change Uplink access rules and manage privileged mailbox grants.", Privileged: true},
	{Name: PermProviderManage, Category: "Mail setup", Label: "Manage mail providers",
		Description: "Configure provider connections, domains, sender addresses, suppressions, and Fort quotas.", Privileged: true},
	{Name: PermMailboxManage, Category: "Mailboxes", Label: "Manage mailboxes",
		Description: "Create and configure mailboxes and sending limits without reading mail.", Privileged: true, ByMailbox: true},
	{Name: PermMailboxRead, Category: "Mailboxes", Label: "Read mail",
		Description: "Read messages, search mail, and download attachments in this mailbox.", ByMailbox: true},
	{Name: PermMailboxReadSens, Category: "Mailboxes", Label: "Read sensitive mail",
		Description: "Read messages, drafts, and attachments in a sensitive human mailbox.", Privileged: true, ExplicitOnly: true, ByMailbox: true},
	{Name: PermMailboxDraft, Category: "Mailboxes", Label: "Write drafts",
		Description: "Create, edit, and attach files to drafts in this mailbox.", ByMailbox: true},
	{Name: PermMailboxSend, Category: "Mailboxes", Label: "Send mail",
		Description: "Confirm and send drafts from this mailbox.", Privileged: true, ExplicitOnly: true, ByMailbox: true},
	{Name: PermMailboxApproveSend, Category: "Mailboxes", Label: "Approve agent mail",
		Description: "Review and approve agent-written drafts before sending.", Privileged: true, ExplicitOnly: true, ByMailbox: true},
	{Name: PermMailboxAuthorize, Category: "Mailboxes", Label: "Manage agent sending",
		Description: "Decide whether an agent can send mail from this mailbox without per-message approval.", Privileged: true, ExplicitOnly: true, ByMailbox: true},
	{Name: PermQuarantineManage, Category: "Quarantine", Label: "Manage quarantine",
		Description: "Review quarantine metadata and reprocess or discard unrouted mail.", Privileged: true, ExplicitOnly: true},
	{Name: PermStorageReadTotals, Category: "Storage", Label: "View Fort storage totals",
		Description: "View total Uplink storage used across the Fort.", Privileged: true},
	{Name: PermStoragePrune, Category: "Storage", Label: "Clean up mail storage",
		Description: "Remove retained messages and attachments to free storage.", Privileged: true, ByMailbox: true},
	{Name: PermStorageReadReclaim, Category: "Storage", Label: "View shared storage estimates",
		Description: "See estimated space freed when shared attachments are cleaned up.", Privileged: true},
}

// The scope key "mailbox", as people see it.
const (
	ScopeMailboxLabel       = "Mailbox"
	ScopeMailboxDescription = "Limit this permission to one mailbox by its ID."
)

// CapabilityNamed returns the capability with that exact name.
func CapabilityNamed(name string) (Capability, bool) {
	for _, c := range Capabilities {
		if c.Name == name {
			return c, true
		}
	}
	return Capability{}, false
}
