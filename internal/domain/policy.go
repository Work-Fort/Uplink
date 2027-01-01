// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Policy is Uplink's policy document in its structured form.
type Policy struct {
	Groups      []Group
	Assignments []BundleAssignment
	Rules       []Rule
	Tests       []AssertionTest
}

// Group is a named set of principals.
type Group struct {
	Name    string
	Members []string
}

// Grant is one permission, narrowed by Scope unless that is empty.
type Grant struct {
	Permission string
	Scope      map[string]string
}

// Bundle is a set of grants that Hive shares with every service.
type Bundle struct {
	Name       string
	Grants     []Grant
	Privileged bool
}

// BundleAssignment gives a bundle to principals.
type BundleAssignment struct {
	ID          string
	Bundle      string
	Principals  []string
	Scope       map[string]string
	Description string
}

// Rule gives grants to principals.
type Rule struct {
	ID          string
	Principals  []string
	Grants      []Grant
	Description string
}

// AssertionTest says what a principal must and must not be able to do.
type AssertionTest struct {
	Name      string
	Principal string
	Resource  map[string]string
	Allow     []string
	Deny      []string
}

// PolicyRevision is one saved version of the policy. It never changes.
type PolicyRevision struct {
	Revision       int64
	SHA256         string
	CreatedBy      string
	Note           string
	CreatedAt      time.Time
	RolledBackFrom *int64
	// HuJSON is the document as it was saved.
	HuJSON string
}

// PolicyStore keeps the revisions of the policy.
type PolicyStore interface {
	// CurrentPolicy returns the newest revision.
	CurrentPolicy(ctx context.Context) (PolicyRevision, error)
	PolicyRevision(ctx context.Context, revision int64) (PolicyRevision, error)
	// PolicyRevisions returns the ones before a revision (0: all), newest first.
	PolicyRevisions(ctx context.Context, before int64, limit int) ([]PolicyRevision, error)
	// SavePolicy adds a revision. When base is set and not the current one, it
	// fails with ErrRevisionConflict.
	SavePolicy(ctx context.Context, base *int64, next PolicyRevision) (PolicyRevision, error)
}

// PolicyCodec reads and writes policy documents.
type PolicyCodec interface {
	// Decode fails with a *DocumentError when the document can't be read.
	Decode(hujson string) (Policy, error)
	// Encode puts p into the document before it, and keeps that one's other keys
	// and the comments that it can. It returns how many it can't.
	Encode(before string, p Policy) (hujson string, dropped int, err error)
}

// DocumentError is a document that can't be read. Line and Column are 0 when unknown.
type DocumentError struct {
	Reason       string
	Line, Column int
}

func (e *DocumentError) Error() string { return e.Reason }

// GrantSource is where an allowing grant came from.
type GrantSource struct {
	Kind             string // "rule" or "bundle"
	Rule             string
	Bundle           string
	BundleAssignment string
	MatchedPrincipal string
	Grant            Grant
	AssignmentScope  map[string]string
}

// The reasons for a denial.
const (
	DeniedNoGrant     = "no_grant"
	DeniedStale       = "bundles_stale"
	DeniedTeamUnknown = "team_membership_unknown"
)

// Access answers who may do what, from one policy and one directory. Every
// check in Uplink goes through it.
type Access struct {
	Policy    Policy
	Directory Directory
}

// Target is what a permission is wanted for.
type Target struct {
	// Mailbox is nil for a permission that is needed without a scope.
	Mailbox *Mailbox
	// Anywhere asks for any mailbox instead of one. Agent mailboxes are looked up
	// among Mailboxes.
	Anywhere  bool
	Mailboxes func(id string) *Mailbox
}

// Granted reports whether the caller has the permission itself. Reading and
// writing mail needs more: see Rights.
func (a Access) Granted(c Caller, permission string, m *Mailbox) bool {
	sources, _ := a.Sources(c, permission, Target{Mailbox: m})
	return len(sources) > 0
}

// Sources returns every grant that gives the caller the permission or, without
// any, why not.
func (a Access) Sources(c Caller, permission string, on Target) ([]GrantSource, string) {
	want, ok := CapabilityNamed(permission)
	if !ok || c.ID == "" {
		return nil, DeniedNoGrant
	}
	switch c.Kind {
	case KindAgent:
		return a.agentSources(c, want, on)
	case KindUser:
		return a.userSources(c, want, on)
	}
	return nil, DeniedNoGrant
}

// openTo says whether a direct grant can give the agent the permission in this
// mailbox. In a person's mailbox that is what its owner chose for the agent;
// approving and authorizing are never an agent's.
func (m *Mailbox) openTo(agentID string, want Capability) bool {
	switch m.Class {
	case MailboxAgent:
		return m.AssignedAgentID == agentID && (want.Name == PermMailboxRead || want.Name == PermMailboxDraft)
	case MailboxHuman:
		return slices.Contains([]string{PermMailboxRead, PermMailboxReadSens, PermMailboxDraft, PermMailboxSend}, want.Name)
	}
	return false
}

// agentSources: an agent has only what a rule that names it gives it for exactly
// one mailbox, while a fresh directory says that it is active. Teams, groups,
// bundles and wildcards give it nothing.
func (a Access) agentSources(c Caller, want Capability, on Target) (out []GrantSource, _ string) {
	if !a.Directory.Active(c.ID) {
		return nil, DeniedNoGrant
	}
	for i, r := range a.Policy.Rules {
		if !slices.Contains(r.Principals, c.Principal()) {
			continue
		}
		for _, g := range r.Grants {
			m := on.Mailbox
			if on.Anywhere && on.Mailboxes != nil {
				m = on.Mailboxes(g.Scope[ScopeMailbox])
			}
			if g.names(want) && g.exactly(m) && m.openTo(c.ID, want) {
				out = append(out, ruleSource(i, r, g, c.Principal()))
			}
		}
	}
	return out, DeniedNoGrant
}

func (a Access) userSources(c Caller, want Capability, on Target) (out []GrantSource, why string) {
	why = DeniedNoGrant
	for i, r := range a.Policy.Rules {
		by, unknown := a.match(c, r.Principals)
		if want.ExplicitOnly && want.ByMailbox { // needs a direct grant
			by, unknown = "", false
			if slices.Contains(r.Principals, c.Principal()) {
				by = c.Principal()
			}
		}
		if by == "" && !unknown {
			continue
		}
		for _, g := range r.Grants {
			if !g.gives(want, on) {
				continue
			}
			if by == "" {
				why = DeniedTeamUnknown
				continue
			}
			out = append(out, ruleSource(i, r, g, by))
		}
	}
	bundles := a.Directory.Bundles
	if want.ExplicitOnly || bundles == nil {
		return out, why
	}
	from := func(as []BundleAssignment, id func(int, BundleAssignment) string) {
		for i, s := range as {
			by, unknown := a.match(c, s.Principals)
			if by == "" && !unknown {
				continue
			}
			for _, b := range bundles.Bundles {
				if b.Name != s.Bundle {
					continue
				}
				for _, g := range b.Grants {
					switch {
					case !g.givesInBundle(want, s.Scope, on):
					case by == "":
						why = DeniedTeamUnknown
					case (want.Privileged || g.isPolicyAdmin()) && !a.Directory.BundlesFresh:
						why = DeniedStale
					default:
						out = append(out, GrantSource{Kind: "bundle", Bundle: b.Name, BundleAssignment: id(i, s),
							MatchedPrincipal: by, Grant: g, AssignmentScope: s.Scope})
					}
				}
			}
		}
	}
	from(a.Policy.Assignments, func(i int, s BundleAssignment) string {
		return cmpOr(s.ID, "bundle_assignments["+strconv.Itoa(i)+"]")
	})
	from(bundles.Assignments, func(_ int, s BundleAssignment) string { return "hive:" + s.ID })
	return out, why
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func ruleSource(i int, r Rule, g Grant, by string) GrantSource {
	return GrantSource{Kind: "rule", Rule: cmpOr(r.ID, "rules["+strconv.Itoa(i)+"]"), MatchedPrincipal: by, Grant: g}
}

// match returns the entry that names a user, also through a group or a team.
// unknown means that only a team could, whose members aren't known now.
func (a Access) match(c Caller, principals []string) (by string, unknown bool) {
	self := c.Principal()
	for _, p := range principals {
		if p == self || p == principalEveryone {
			return p, false
		}
		if name, ok := strings.CutPrefix(p, groupPrefix); ok && slices.Contains(a.Policy.members(name), self) {
			return p, false
		}
		if team, ok := strings.CutPrefix(p, teamPrefix); ok {
			if a.Directory.InTeam(Member{c.Kind, c.ID}, team) {
				return p, false
			}
			unknown = unknown || !a.Directory.TeamsFresh()
		}
	}
	return "", unknown
}

func (p Policy) members(group string) (out []string) {
	for _, g := range p.Groups {
		if g.Name == group {
			out = append(out, g.Members...)
		}
	}
	return out
}

// names reports whether the grant names the permission itself.
func (g Grant) names(want Capability) bool { return g.Permission == want.Name }

// matches also takes wildcards, as far as they reach the permission.
func (g Grant) matches(want Capability) bool {
	if want.ExplicitOnly {
		return g.names(want)
	}
	have, need := strings.Split(g.Permission, ":"), strings.Split(want.Name, ":")
	return len(have) == 3 && have[2] == need[2] && (have[0] == need[0] || have[0] == "*") &&
		(have[1] == need[1] || have[1] == "*" && !want.Privileged)
}

// isPolicyAdmin reports whether the grant makes someone a policy admin. Without a
// scope that gives every permission that isn't ExplicitOnly, also ones that a later
// version adds.
func (g Grant) isPolicyAdmin() bool {
	return g.Permission == PermPolicyAdmin || g.Permission == "*:policy:admin"
}

// exactly reports whether the scope is this one mailbox and nothing else.
func (g Grant) exactly(m *Mailbox) bool {
	return m != nil && m.ID != "" && len(g.Scope) == 1 && g.Scope[ScopeMailbox] == m.ID
}

// gives is for a grant in one of Uplink's own rules, to a user.
func (g Grant) gives(want Capability, on Target) bool {
	switch {
	case g.Permission == anyPermission:
		return !want.ExplicitOnly && len(g.Scope) == 0
	case g.isPolicyAdmin() && len(g.Scope) == 0:
		return !want.ExplicitOnly
	case !g.matches(want):
		return false
	case want.ExplicitOnly && want.ByMailbox:
		if on.Anywhere {
			return len(g.Scope) == 1 && !isPattern(g.Scope[ScopeMailbox])
		}
		return g.exactly(on.Mailbox)
	case want.Privileged && len(g.Scope) > 0 && !g.names(want):
		return false
	}
	return inScope(want, g.Scope, on)
}

// givesInBundle is for a grant in a bundle: a privileged one counts only
// without any scope.
func (g Grant) givesInBundle(want Capability, assigned map[string]string, on Target) bool {
	if g.isPolicyAdmin() && len(g.Scope)+len(assigned) == 0 {
		return !want.ExplicitOnly
	}
	if g.Permission == anyPermission || !g.matches(want) || want.Privileged && len(g.Scope)+len(assigned) > 0 {
		return false
	}
	if a, b := g.Scope[ScopeMailbox], assigned[ScopeMailbox]; on.Anywhere && a != "" && b != "" && a != b {
		return false
	}
	return inScope(want, g.Scope, on) && inScope(want, assigned, on)
}

// inScope: every key must be known to the permission and match. Values are exact,
// so "*" is no mailbox.
func inScope(want Capability, scope map[string]string, on Target) bool {
	for key, value := range scope {
		if key != ScopeMailbox || !want.ByMailbox || isPattern(value) {
			return false
		}
		if !on.Anywhere && (on.Mailbox == nil || on.Mailbox.ID != value) {
			return false
		}
	}
	return true
}

// isPattern reports whether a scope value isn't one mailbox ID.
func isPattern(value string) bool {
	return value == "" || strings.ContainsAny(value, "*?[]{}, \t\r\n\\")
}

// Candidates lists the principals that any grant could reach: users, agents,
// "*", and teams whose members aren't known.
func (a Access) Candidates() []string {
	var out []string
	add := func(principals []string) {
		for _, p := range principals {
			if name, ok := strings.CutPrefix(p, groupPrefix); ok {
				out = append(out, a.Policy.members(name)...)
			} else if team, ok := strings.CutPrefix(p, teamPrefix); ok {
				if !a.Directory.TeamsFresh() {
					out = append(out, p)
				}
				for _, m := range a.Directory.Teams[team] {
					out = append(out, string(m.Kind)+":"+m.ID)
				}
			} else {
				out = append(out, p)
			}
		}
	}
	for _, r := range a.Policy.Rules {
		add(r.Principals)
	}
	for _, s := range a.Policy.Assignments {
		add(s.Principals)
	}
	if a.Directory.Bundles != nil {
		for _, s := range a.Directory.Bundles.Assignments {
			add(s.Principals)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// EntrySources is Sources for an entry of Candidates that names no one person:
// "*" or a team.
func (a Access) EntrySources(entry, permission string, on Target) []GrantSource {
	want, ok := CapabilityNamed(permission)
	if !ok || want.ExplicitOnly && want.ByMailbox { // never through such an entry
		return nil
	}
	// Someone whom only this entry can name.
	only := Access{Policy: Policy{}, Directory: a.Directory}
	keep := func(ps []string) []string {
		if slices.Contains(ps, entry) {
			return []string{principalEveryone}
		}
		return nil
	}
	for _, r := range a.Policy.Rules {
		r.Principals = keep(r.Principals)
		only.Policy.Rules = append(only.Policy.Rules, r)
	}
	for _, s := range a.Policy.Assignments {
		s.Principals = keep(s.Principals)
		only.Policy.Assignments = append(only.Policy.Assignments, s)
	}
	if b := a.Directory.Bundles; b != nil {
		central := *b
		central.Assignments = nil
		for _, s := range b.Assignments {
			s.Principals = keep(s.Principals)
			central.Assignments = append(central.Assignments, s)
		}
		only.Directory.Bundles = &central
	}
	sources, _ := only.Sources(Caller{Kind: KindUser, ID: "-"}, permission, on)
	for i := range sources {
		sources[i].MatchedPrincipal = entry
	}
	return sources
}

// ParsePrincipal reads "user:<sub>" or "agent:<id>".
func ParsePrincipal(s string) (Caller, bool) {
	kind, id, _ := strings.Cut(s, ":")
	c := Caller{Kind: Kind(kind), ID: id}
	return c, (c.Kind == KindUser || c.Kind == KindAgent) && id != "" && id == strings.TrimSpace(id) && !strings.ContainsAny(id, "*")
}

// Rights are what a caller may do with the content of a mailbox. Every route,
// event and dispatch that touches mail asks here.
type Rights struct {
	Read     bool // deliveries, search, links and submissions
	SeeDraft bool
	Draft    bool // change drafts
	Send     bool // a draft that a user created
	Approve  bool // send any other draft
	Manage   bool // configuration, which never gives content
	Lookup   bool // the usable sender identities
	// Authorize: decide what an agent may send from the mailbox without a review.
	Authorize bool
}

// Rights works them out.
func (a Access) Rights(c Caller, m *Mailbox) Rights {
	read := PermMailboxRead
	if m.Sensitive {
		read = PermMailboxReadSens
	}
	r := Rights{Read: a.Granted(c, read, m), Manage: a.Granted(c, PermMailboxManage, m)}
	if !r.Read {
		return r
	}
	draft, send, approve := a.Granted(c, PermMailboxDraft, m), a.Granted(c, PermMailboxSend, m), a.Granted(c, PermMailboxApproveSend, m)
	r.Draft = draft
	r.SeeDraft = draft || approve
	r.Send = r.SeeDraft && send
	r.Approve = approve && send
	r.Authorize = c.Kind == KindUser && a.Granted(c, PermMailboxAuthorize, m)
	// The send right is enough for a person. An agent needs what it needs to draft.
	// Who decides what an agent may send has to choose the sender.
	r.Lookup = draft || send && c.Kind != KindAgent || r.Authorize && (m.Class == MailboxHuman || m.Class == MailboxAgent)
	return r
}
