// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"net/http"
)

// webhookBase is where the routes for providers are.
const webhookBase = "/v1/webhooks/"

// webhookRoutes are for providers, who don't sign in: the signature counts. Both
// routes do the same.
func (s *server) webhookRoutes() {
	// How large a call may be depends on the adapter, so Accept bounds it.
	take := func(w http.ResponseWriter, r *http.Request) {
		if err := s.Webhooks.Accept(r.Context(), r.PathValue("connection_id"), r.Header, r.Body); err != nil {
			refuse(w, r, err)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
	s.mux.HandleFunc("POST "+webhookBase+"inbound/{connection_id}", take)
	s.mux.HandleFunc("POST "+webhookBase+"delivery/{connection_id}", take)
}
