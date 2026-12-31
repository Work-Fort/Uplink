// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"slices"
	"strings"
)

// Correspondence is what a mailbox knows of the sender and the thread of a message.
type Correspondence struct {
	// SenderImportant is what a person decided about the sender, or nil.
	SenderImportant *bool
	WroteToSender   bool
	WroteInThread   bool
}

// Important says whether a message that arrives is important in the mailbox with these
// addresses. A decision about its sender goes before all signals. It only sorts: who a
// message says that it is from is a claim.
func (m InboundMessage) Important(addresses []string, known Correspondence) bool {
	if known.SenderImportant != nil {
		return *known.SenderImportant
	}
	if m.Automated || unattended(m.Content.From.Address) {
		return false
	}
	return known.WroteToSender || known.WroteInThread || slices.ContainsFunc(m.Content.To, func(to EmailAddress) bool {
		return slices.ContainsFunc(addresses, func(own string) bool { return strings.EqualFold(own, to.Address) })
	})
}

// unattended tells an address that says itself that nobody reads what is sent to it,
// such as no-reply@ and noreply+news@.
func unattended(address string) bool {
	local, _, _ := strings.Cut(strings.ToLower(address), "@")
	local, _, _ = strings.Cut(local, "+")
	local = strings.NewReplacer("-", "", "_", "", ".", "").Replace(local)
	return local == "noreply" || local == "donotreply"
}
