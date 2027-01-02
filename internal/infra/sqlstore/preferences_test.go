// SPDX-License-Identifier: Apache-2.0

package sqlstore_test

import (
	"testing"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/sqlstore"
)

func TestPreferences(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		save := func(principal string, folded ...domain.PrioritySection) domain.UserPreferences {
			f.Helper()
			p := must(f.SavePreferences(ctx, principal, domain.UserPreferences{FoldedPrioritySections: folded}))(f)
			if p.UpdatedAt.IsZero() {
				f.Error("there is no time")
			}
			f.equal(p.FoldedPrioritySections, folded)
			return p
		}
		f.equal(must(f.Preferences(ctx, "user:ann"))(f), domain.UserPreferences{})

		save("user:ann", domain.SectionStarred)
		ann := save("user:ann", domain.SectionRest, domain.SectionImportant) // in this order
		f.equal(must(f.Preferences(ctx, "user:ann"))(f), ann)
		f.equal(must(f.Preferences(ctx, "user:bo"))(f), domain.UserPreferences{})
		bo := save("user:bo")
		f.equal(must(f.Preferences(ctx, "user:bo"))(f), bo)

		// They are there for the next process too.
		again := must(sqlstore.Open(ctx, f.db))(f)
		f.equal(must(again.Preferences(ctx, "user:ann"))(f), ann)
		f.fails(again.Close(), nil)
	})
}
