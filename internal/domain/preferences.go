// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"context"
	"slices"
	"time"
)

// PrioritySection is a section of the Priority Inbox.
type PrioritySection string

// The sections.
const (
	SectionImportant PrioritySection = "IMPORTANT"
	SectionStarred   PrioritySection = "STARRED"
	SectionRest      PrioritySection = "REST"
)

// UserPreferences are what a person set for their own view. They give no right to
// any mail.
type UserPreferences struct {
	FoldedPrioritySections []PrioritySection // each at most once
	UpdatedAt              time.Time         // zero when they were never saved
}

// FoldedSections checks sections, and leaves out those that are there already.
func FoldedSections(in []PrioritySection) (out []PrioritySection, err error) {
	for _, s := range in {
		switch s {
		case SectionImportant, SectionStarred, SectionRest:
		default:
			return nil, Invalid("folded_priority_sections", "a section is unknown")
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

// PreferencesStore keeps the preferences of each principal.
type PreferencesStore interface {
	// Preferences are empty for a principal that never saved any.
	Preferences(ctx context.Context, principal string) (UserPreferences, error)
	// SavePreferences replaces all of them, and returns them with the time.
	SavePreferences(ctx context.Context, principal string, p UserPreferences) (UserPreferences, error)
}
