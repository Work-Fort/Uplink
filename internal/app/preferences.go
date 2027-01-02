// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// Preferences has people set their own view of Uplink. That needs no permission of
// the policy, and nobody gets at those of somebody else.
type Preferences struct{ store domain.PreferencesStore }

// NewPreferences returns a Preferences.
func NewPreferences(store domain.PreferencesStore) *Preferences { return &Preferences{store} }

// Get returns the caller's preferences.
func (p *Preferences) Get(ctx context.Context, by domain.Caller) (domain.UserPreferences, error) {
	if by.Kind != domain.KindUser {
		return domain.UserPreferences{}, domain.ErrPermissionDenied
	}
	return p.store.Preferences(ctx, by.Principal())
}

// Update replaces the caller's preferences.
func (p *Preferences) Update(ctx context.Context, by domain.Caller, folded []domain.PrioritySection) (domain.UserPreferences, error) {
	if by.Kind != domain.KindUser {
		return domain.UserPreferences{}, domain.ErrPermissionDenied
	}
	folded, err := domain.FoldedSections(folded)
	if err != nil {
		return domain.UserPreferences{}, err
	}
	return p.store.SavePreferences(ctx, by.Principal(), domain.UserPreferences{FoldedPrioritySections: folded})
}
