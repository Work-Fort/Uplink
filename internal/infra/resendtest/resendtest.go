// SPDX-License-Identifier: Apache-2.0

// Package resendtest is a small Resend: its sending, receiving and domains APIs,
// and the signatures of its webhooks. Only tests import it.
package resendtest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type object = map[string]any

// Sent is a message that was taken.
type Sent struct {
	ID, Key, Account string
	Body             object
}

// Server is one Resend, with any number of accounts.
type Server struct {
	*httptest.Server
	Now func() time.Time

	mu       sync.Mutex
	sent     []Sent
	received map[string]object
	raw      map[string][]byte
	domains  []object
	refuse   func(w http.ResponseWriter, r *http.Request) bool
	calls    []string
}

// New starts a server.
func New() *Server {
	s := &Server{Now: time.Now, received: map[string]object{}, raw: map[string][]byte{}}
	s.Server = httptest.NewTLSServer(s)
	return s
}

// For starts a server that ends with the test.
func For(t *testing.T) *Server {
	s := New()
	t.Cleanup(s.Close)
	return s
}

// Refuse sets what looks at each API call first. It returns true when it answered.
func (s *Server) Refuse(f func(w http.ResponseWriter, r *http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = f
}

// Sent lists the messages that were taken, each once.
func (s *Server) Sent() []Sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

// Calls lists the API calls as "METHOD /path".
func (s *Server) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Receive adds inbound mail. shown are the fields that Resend shows of it.
func (s *Server) Receive(id string, raw []byte, shown object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := object{"id": id, "object": "email", "raw": object{"download_url": s.URL + "/raw/" + id + "?Signature=synthetic"}}
	maps.Copy(m, shown)
	s.received[id], s.raw[id] = m, raw
}

// AddDomain adds a domain to every account, or replaces the one with its ID.
func (s *Server) AddDomain(d object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at := slices.IndexFunc(s.domains, func(old object) bool { return old["id"] == d["id"] }); at >= 0 {
		s.domains[at] = d
		return
	}
	s.domains = append(s.domains, d)
}

// Error answers as Resend refuses.
func Error(w http.ResponseWriter, status int, name string) {
	answer(w, status, object{"statusCode": status, "name": name, "message": "synthetic refusal of kim@example.org"})
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the client may be gone
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := strings.CutPrefix(r.URL.Path, "/raw/"); ok {
		if r.Header.Get("Authorization") != "" {
			Error(w, http.StatusBadRequest, "the_key_was_sent_along")
			return
		}
		_, _ = w.Write(s.raw[id])
		return
	}
	s.calls = append(s.calls, r.Method+" "+r.URL.Path)
	account, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || account == "" {
		Error(w, http.StatusUnauthorized, "missing_api_key")
		return
	}
	if s.refuse != nil && s.refuse(w, r) {
		return
	}
	id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	switch path := r.Method + " " + r.URL.Path; {
	case path == "POST /emails":
		s.send(w, r, account)
	case path == "GET /emails/receiving":
		list := []object{}
		for _, m := range s.received {
			list = append(list, m)
		}
		answer(w, http.StatusOK, object{"object": "list", "data": list})
	case strings.HasPrefix(path, "GET /emails/receiving/"):
		if m := s.received[id]; m != nil {
			answer(w, http.StatusOK, m)
			return
		}
		Error(w, http.StatusNotFound, "not_found")
	case strings.HasPrefix(path, "GET /emails/"):
		for _, m := range s.sent {
			if m.ID == id && m.Account == account {
				answer(w, http.StatusOK, object{"id": id, "tags": m.Body["tags"], "created_at": "2026-04-03 22:13:42.674981+00", "last_event": "delivered"})
				return
			}
		}
		Error(w, http.StatusNotFound, "not_found")
	case path == "GET /domains":
		s.page(w, r)
	case strings.HasPrefix(path, "GET /domains/"):
		for _, d := range s.domains {
			if d["id"] == id {
				answer(w, http.StatusOK, d)
				return
			}
		}
		Error(w, http.StatusNotFound, "not_found")
	case strings.HasPrefix(path, "POST /domains/"):
		answer(w, http.StatusOK, object{"object": "domain"})
	default:
		Error(w, http.StatusNotFound, "not_found")
	}
}

// page lists one domain at a time, so that readers have to go on.
func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	at := slices.IndexFunc(s.domains, func(d object) bool { return d["id"] == r.URL.Query().Get("after") }) + 1
	list := s.domains[min(at, len(s.domains)):min(at+1, len(s.domains))]
	answer(w, http.StatusOK, object{"object": "list", "has_more": at+1 < len(s.domains), "data": list})
}

func (s *Server) send(w http.ResponseWriter, r *http.Request, account string) {
	raw, err := io.ReadAll(r.Body)
	var body object
	if err != nil || json.Unmarshal(raw, &body) != nil {
		Error(w, http.StatusBadRequest, "validation_error")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	for _, m := range s.sent {
		if m.Key != key || m.Account != account {
			continue
		}
		if fmt.Sprint(m.Body) != fmt.Sprint(body) {
			Error(w, http.StatusConflict, "invalid_idempotent_request")
			return
		}
		answer(w, http.StatusOK, object{"id": m.ID})
		return
	}
	id := "re-msg-" + strconv.Itoa(len(s.sent)+1)
	s.sent = append(s.sent, Sent{id, key, account, body})
	answer(w, http.StatusOK, object{"id": id})
}

// Secret is a signing secret made from a seed.
func Secret(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return "whsec_" + base64.StdEncoding.EncodeToString(sum[:])
}

// Sign returns the headers that Svix sends with an event.
func Sign(secret, id string, at time.Time, body []byte) http.Header {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		panic(err) // a secret that isn't one
	}
	stamp := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	_, _ = fmt.Fprintf(mac, "%s.%s.%s", id, stamp, body)
	h := http.Header{}
	h.Set("svix-id", id)
	h.Set("svix-timestamp", stamp)
	// One of another version, and one of an old secret, as Svix sends them.
	h.Set("svix-signature", "v1a,c3ludGhldGlj v1,c3ludGhldGlj v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	return h
}

// Event is the body of a webhook.
func Event(kind, emailID string, data object) []byte {
	d := object{"email_id": emailID, "created_at": "2026-02-22T23:41:11.894Z", "subject": "Secret subject"}
	maps.Copy(d, data)
	raw, err := json.Marshal(object{"type": kind, "created_at": "2026-02-22T23:41:12.126Z", "data": d})
	if err != nil {
		panic(err) // only plain values get here
	}
	return raw
}
