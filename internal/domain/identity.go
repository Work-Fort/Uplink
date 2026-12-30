// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"slices"
	"time"
)

// Kind is the kind of a caller.
type Kind string

// The kinds. A caller of any other kind has no rights.
const (
	KindUser  Kind = "user"
	KindAgent Kind = "agent"
)

// Caller is who makes a request: a user's OIDC subject with its issuer, or an
// agent's ID. A display name is never part of it.
type Caller struct {
	Kind   Kind
	ID     string
	Issuer string // only of a user
}

// Principal is how policy rules name the caller, so that a user and an agent
// with the same ID differ.
func (c Caller) Principal() string { return string(c.Kind) + ":" + c.ID }

// Actor is who did something. It is a record and grants nothing.
type Actor struct {
	Kind   Kind
	ID     string
	Issuer string
}

// Actor returns the record of the caller.
func (c Caller) Actor() Actor { return Actor(c) }

// TokenVerifier signs in the bearer of an OIDC token.
type TokenVerifier interface {
	Verify(token string) (Caller, error)
}

// Member is one principal of Hive's directory.
type Member struct {
	Kind Kind
	ID   string
}

// Directory is what Hive last said, and which parts of it are still fresh.
// Nothing changes it after it was made.
type Directory struct {
	// Principals are whether each may act: true only for an agent that Hive
	// explicitly calls ACTIVE. Nil when stale.
	Principals map[Member]bool
	// Teams are the members of each team, by slug. Nil when stale.
	Teams map[string][]Member
	// Bundles are kept when stale, for ordinary grants. Nil before the first answer.
	Bundles *Bundles
	// BundlesFresh is false past the max_age of Bundles.
	BundlesFresh bool
}

// PrincipalsFresh reports whether Principals can be relied on.
func (d Directory) PrincipalsFresh() bool { return d.Principals != nil }

// TeamsFresh reports whether Teams can be relied on.
func (d Directory) TeamsFresh() bool { return d.Teams != nil }

// Active reports whether a fresh directory has the agent as ACTIVE.
func (d Directory) Active(agentID string) bool { return d.Principals[Member{KindAgent, agentID}] }

// HasAgent reports whether a fresh directory lists the agent, active or not.
func (d Directory) HasAgent(agentID string) bool {
	_, ok := d.Principals[Member{KindAgent, agentID}]
	return ok
}

// InTeam reports whether a fresh directory has m in the team.
func (d Directory) InTeam(m Member, slug string) bool { return slices.Contains(d.Teams[slug], m) }

// Bundles are Hive's shared bundles and its central assignments of them.
type Bundles struct {
	Version     string
	MaxAge      time.Duration
	Bundles     []Bundle
	Assignments []BundleAssignment
}

// DirectoryReader returns the directory as it is now.
type DirectoryReader interface {
	Directory() Directory
}
