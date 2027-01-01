// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"slices"
	"testing"
)

// An agent that may send but not draft doesn't see the senders. A person with the same
// rights does: the contract of GET /v1/sender-identities says so.
func TestAgentWithOnlySendCannotLookUpSenders(t *testing.T) {
	box := Mailbox{ID: "mbx_1", Class: MailboxHuman}
	agent := Caller{Kind: KindAgent, ID: "agt_1"}
	user := Caller{Kind: KindUser, ID: "sub_ann"}
	for _, c := range []struct {
		by          Caller
		permissions []string
		want        Rights
	}{
		{agent, []string{PermMailboxSend}, Rights{}},
		{agent, []string{PermMailboxRead}, Rights{Read: true}},
		{agent, []string{PermMailboxRead, PermMailboxSend}, Rights{Read: true}},
		{agent, []string{PermMailboxRead, PermMailboxDraft}, Rights{Read: true, SeeDraft: true, Draft: true, Lookup: true}},
		{agent, []string{PermMailboxRead, PermMailboxDraft, PermMailboxSend}, Rights{Read: true, SeeDraft: true, Draft: true, Send: true, Lookup: true}},
		{user, []string{PermMailboxRead, PermMailboxSend}, Rights{Read: true, Lookup: true}},
		{user, []string{PermMailboxRead, PermMailboxApproveSend, PermMailboxSend}, Rights{Read: true, SeeDraft: true, Send: true, Approve: true, Lookup: true}},
		{user, []string{PermMailboxRead, PermMailboxAuthorize}, Rights{Read: true, Lookup: true, Authorize: true}},
	} {
		var grants []Grant
		for _, p := range c.permissions {
			grants = append(grants, Grant{Permission: p, Scope: map[string]string{ScopeMailbox: box.ID}})
		}
		access := Access{Policy: Policy{Rules: []Rule{{Principals: []string{c.by.Principal()}, Grants: grants}}},
			Directory: Directory{Principals: map[Member]bool{{KindAgent, agent.ID}: true}}}
		if got := access.Rights(c.by, &box); got != c.want {
			t.Errorf("%s with %q has %+v, want %+v", c.by.Principal(), c.permissions, got, c.want)
		}
	}
}

func TestPolicyAdminImpliesAllNonExplicitCapabilities(t *testing.T) {
	const futureManage, futureRead = "uplink:future:manage", "uplink:future:read"
	before := Capabilities
	t.Cleanup(func() { Capabilities = before })
	// What a later version could add, which no policy names.
	Capabilities = append(slices.Clone(before), Capability{Name: futureManage, Privileged: true}, Capability{Name: futureRead})

	user := Caller{Kind: KindUser, ID: "sub_ann"}
	agent := Caller{Kind: KindAgent, ID: "agt_1"}
	box := &Mailbox{ID: "mbx_1", Class: MailboxHuman}
	targets := map[string]Target{"no mailbox": {}, "a mailbox": {Mailbox: box},
		"anywhere": {Anywhere: true, Mailboxes: func(string) *Mailbox { return box }}}

	byRule := func(c Caller, g Grant) Access {
		return Access{Policy: Policy{Rules: []Rule{{Principals: []string{c.Principal()}, Grants: []Grant{g}}}},
			Directory: Directory{Principals: map[Member]bool{{KindAgent, agent.ID}: true}}}
	}
	// byBundle assigns it in Hive, or in Uplink's own policy.
	byBundle := func(g Grant, assigned map[string]string, fresh, local bool) Access {
		as := []BundleAssignment{{ID: "a", Bundle: "admins", Principals: []string{user.Principal()}, Scope: assigned}}
		b := &Bundles{Bundles: []Bundle{{Name: "admins", Grants: []Grant{g}}}}
		a := Access{Directory: Directory{Bundles: b, BundlesFresh: fresh}}
		if local {
			a.Policy.Assignments = as
		} else {
			b.Assignments = as
		}
		return a
	}
	// every checks all capabilities for all targets.
	every := func(name string, a Access, c Caller, want func(Capability) bool, why string) {
		t.Helper()
		for at, on := range targets {
			for _, k := range Capabilities {
				sources, reason := a.Sources(c, k.Name, on)
				if got := len(sources) > 0; got != want(k) {
					t.Errorf("%s: %s for %s is %v, want %v", name, k.Name, at, got, want(k))
				} else if !got && !k.ExplicitOnly && reason != why {
					t.Errorf("%s: %s for %s is denied by %q, want %q", name, k.Name, at, reason, why)
				}
			}
		}
	}
	ordinary := func(k Capability) bool { return !k.ExplicitOnly }
	nothing := func(Capability) bool { return false }
	scope := map[string]string{ScopeMailbox: box.ID}

	every("*", byRule(user, Grant{Permission: anyPermission}), user, ordinary, "")
	every("* in a bundle", byBundle(Grant{Permission: anyPermission}, nil, true, false), user, nothing, DeniedNoGrant)
	for _, name := range []string{PermPolicyAdmin, "*:policy:admin"} {
		g, scoped := Grant{Permission: name}, Grant{Permission: name, Scope: scope}
		every(name+" in a rule", byRule(user, g), user, ordinary, "")
		every(name+" in a rule with a scope", byRule(user, scoped), user, nothing, DeniedNoGrant)
		every(name+" for an agent", byRule(agent, g), agent, nothing, DeniedNoGrant)
		for _, local := range []bool{false, true} {
			every(name+" in a fresh bundle", byBundle(g, nil, true, local), user, ordinary, "")
			every(name+" in a stale bundle", byBundle(g, nil, false, local), user, nothing, DeniedStale)
			every(name+" in a bundle with a scope", byBundle(scoped, nil, true, local), user, nothing, DeniedNoGrant)
			every(name+" in a bundle assigned with a scope", byBundle(g, scope, true, local), user, nothing, DeniedNoGrant)
		}
	}
	// A stale bundle still gives an ordinary permission that it names.
	if got, _ := byBundle(Grant{Permission: PermMailboxRead}, nil, false, false).Sources(user, PermMailboxRead, Target{Mailbox: box}); len(got) != 1 {
		t.Errorf("uplink:mailbox:read in a stale bundle gives %v", got)
	}
}
