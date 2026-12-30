// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"io"
	"net/http"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// maxWebhook bounds a call of a provider. It has metadata only.
const maxWebhook = 512 << 10

// webhookRoutes are for providers, who don't sign in: the signature counts. Both
// routes do the same.
func (s *server) webhookRoutes() {
	take := func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhook))
		if err != nil {
			refuse(w, r, domain.Invalid("body", "it can't be read, or is too large"))
			return
		}
		if err := s.Webhooks.Accept(r.Context(), r.PathValue("connection_id"), r.Header, body); err != nil {
			refuse(w, r, err)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
	s.mux.HandleFunc("POST /v1/webhooks/inbound/{connection_id}", take)
	s.mux.HandleFunc("POST /v1/webhooks/delivery/{connection_id}", take)
}
