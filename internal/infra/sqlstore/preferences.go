// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// Preferences implements domain.PreferencesStore.
func (s *Store) Preferences(ctx context.Context, principal string) (p domain.UserPreferences, err error) {
	var folded string
	var updated int64
	err = s.reader().row(ctx, `SELECT folded_priority_sections, updated_at FROM user_preferences WHERE principal = ?`, principal).Scan(&folded, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	p.UpdatedAt = at(updated)
	p.FoldedPrioritySections, err = fromJSON[domain.PrioritySection](folded)
	return p, err
}

// SavePreferences implements domain.PreferencesStore.
func (s *Store) SavePreferences(ctx context.Context, principal string, p domain.UserPreferences) (domain.UserPreferences, error) {
	p.UpdatedAt = now()
	err := s.tx(ctx, func(q querier) error {
		return q.exec(ctx, `INSERT INTO user_preferences (principal, folded_priority_sections, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (principal) DO UPDATE SET folded_priority_sections = excluded.folded_priority_sections, updated_at = excluded.updated_at`,
			principal, toJSON(p.FoldedPrioritySections), ms(p.UpdatedAt))
	})
	return p, err
}
