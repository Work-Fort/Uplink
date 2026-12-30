// SPDX-License-Identifier: Apache-2.0

// Package app has Uplink's use cases. It knows adapters only by the ports of the
// domain.
package app

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// Authorizer gives the access that holds now. Every use case asks it anew, so a
// revoked right is gone with the next call.
type Authorizer struct {
	policies  domain.PolicyStore
	codec     domain.PolicyCodec
	directory domain.DirectoryReader

	mu       sync.Mutex
	revision int64 // of parsed
	parsed   domain.Policy
}

// NewAuthorizer returns an Authorizer. Without a directory there are no teams,
// bundles or active agents.
func NewAuthorizer(policies domain.PolicyStore, codec domain.PolicyCodec, directory domain.DirectoryReader) *Authorizer {
	return &Authorizer{policies: policies, codec: codec, directory: directory}
}

func (a *Authorizer) now() domain.Directory {
	if a.directory == nil {
		return domain.Directory{}
	}
	return a.directory.Directory()
}

// Access returns the access by the current policy, and its revision.
func (a *Authorizer) Access(ctx context.Context) (domain.Access, domain.PolicyRevision, error) {
	current, err := a.policies.CurrentPolicy(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.Access{Directory: a.now()}, current, nil // nobody may do anything yet
	} else if err != nil {
		return domain.Access{}, current, fmt.Errorf("read the policy: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revision != current.Revision {
		parsed, err := a.codec.Decode(current.HuJSON)
		if err != nil {
			return domain.Access{}, current, fmt.Errorf("the saved policy: %w", err)
		}
		a.parsed, a.revision = parsed, current.Revision
	}
	return domain.Access{Policy: a.parsed, Directory: a.now()}, current, nil
}

// Rights returns what the caller may do in the mailbox now. stale means that a
// right may be missing only because Hive's directory isn't fresh.
func (a *Authorizer) Rights(ctx context.Context, by domain.Caller, m *domain.Mailbox) (r domain.Rights, stale bool, err error) {
	access, _, err := a.Access(ctx)
	if err != nil {
		return r, false, err
	}
	fresh := access.Directory.TeamsFresh()
	if by.Kind == domain.KindAgent { // whose rights need no team, but that it is active
		fresh = access.Directory.PrincipalsFresh()
	}
	return access.Rights(by, m), a.directory != nil && !fresh, nil
}

// AgentActive says whether a fresh directory has the agent as active.
func (a *Authorizer) AgentActive(agentID string) bool { return a.now().Active(agentID) }

// need fails with ErrPermissionDenied unless the caller has an unscoped permission.
func (a *Authorizer) need(ctx context.Context, by domain.Caller, permission string) (domain.Access, error) {
	access, _, err := a.Access(ctx)
	if err == nil && !access.Granted(by, permission, nil) {
		err = domain.ErrPermissionDenied
	}
	return access, err
}

// Health says whether the service can work.
type Health struct{ db domain.Pinger }

// NewHealth returns a Health.
func NewHealth(db domain.Pinger) *Health { return &Health{db} }

// Check returns nil when the database answers.
func (h *Health) Check(ctx context.Context) error { return h.db.Ping(ctx) }
