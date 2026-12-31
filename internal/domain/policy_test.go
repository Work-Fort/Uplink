// SPDX-License-Identifier: Apache-2.0

package domain

import "testing"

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
