// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"net/http"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const prefixSection = "PRIORITY_INBOX_SECTION_"

func (s *server) preferencesRoutes() {
	s.handle("GET /v1/preferences", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		p, err := s.Preferences.Get(r.Context(), by)
		return answer{http.StatusOK, toPreferences(p)}, err
	})
	s.handle("PUT /v1/preferences", func(r *http.Request, by domain.Caller) (answer, error) {
		var m uplinkv1.UpdateUserPreferencesRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		var folded []domain.PrioritySection
		for _, one := range m.FoldedPrioritySections {
			folded = append(folded, enumName[domain.PrioritySection](one, prefixSection))
		}
		p, err := s.Preferences.Update(r.Context(), by, folded)
		return answer{http.StatusOK, toPreferences(p)}, err
	})
}

func toPreferences(p domain.UserPreferences) *uplinkv1.UserPreferences {
	out := &uplinkv1.UserPreferences{UpdatedAt: stamp(p.UpdatedAt)}
	for _, one := range p.FoldedPrioritySections {
		out.FoldedPrioritySections = append(out.FoldedPrioritySections, enum[uplinkv1.PriorityInboxSection](uplinkv1.PriorityInboxSection_value, prefixSection, string(one)))
	}
	return out
}
