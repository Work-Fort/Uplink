// SPDX-License-Identifier: Apache-2.0

// Package httpapi serves Uplink's REST API: snake_case ProtoJSON of
// workfort.uplink.v1 and workfort.policy.v1.
package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	policyContract = "workfort.policy.v1"
	policyBase     = "/v1/policy/shared"
	noStore        = "private, no-store"
	requestTimeout = time.Minute
)

// FilesPath is where Files is served.
const FilesPath = "/v1/files"

// API is what the listeners have in common.
type API struct {
	Health *app.Health
	// Tokens is nil when no bearer token is accepted.
	Tokens domain.TokenVerifier
	Admin  *app.Admin
	Policy *app.Policy
	Mail   *app.Mail
	// Sending is what agents may send without a review.
	Sending *app.SendAuthorizations
	Inbound *app.Inbound
	// Imports has people import whole inboxes.
	Imports *app.InboxImports
	Events  *app.Events
	Storage *app.Storage
	// Preferences has people set their own view.
	Preferences *app.Preferences
	// Webhooks takes the events of providers.
	Webhooks *app.Webhooks
	// Files serves the signed links to files, when Uplink keeps them itself. Nil
	// leaves that to the storage service.
	Files http.Handler
	// Stopping ends the open event streams. Nil never does.
	Stopping <-chan struct{}

	streams sync.WaitGroup
	Version string
	// UI is the built web UI, rooted at its remoteEntry.js.
	UI fs.FS
	// MaxBody is the largest request body.
	MaxBody int64
}

// certificate names a caller by the client certificate.
type certificate = func(*http.Request) (domain.Caller, error)

type server struct {
	*API
	certificate certificate
	mux         *http.ServeMux
}

// Drain waits until the event streams have ended, which Shutdown of a server
// doesn't, or until ctx ends.
func (a *API) Drain(ctx context.Context) {
	ended := make(chan struct{})
	go func() {
		a.streams.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-ctx.Done():
	}
}

// Server returns the server of one listener. cert is nil where clients have no
// certificates.
func (a *API) Server(addr string, cert func(*http.Request) (domain.Caller, error)) *http.Server {
	s := &server{API: a, certificate: cert, mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /v1/health", s.health)
	s.uiRoutes()
	s.adminRoutes()
	s.inboxImportRoutes()
	s.policyRoutes()
	s.mailRoutes()
	s.authorizationRoutes()
	s.eventRoutes()
	s.storageRoutes()
	s.preferencesRoutes()
	s.webhookRoutes()
	origins := http.NewCrossOriginProtection()
	if s.Files != nil {
		s.mux.Handle(FilesPath, s.Files)
		// Apps upload from origins of their own. Only the signature counts here, and
		// nothing that a browser adds by itself.
		origins.AddInsecureBypassPattern(FilesPath)
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { refuse(w, r, domain.ErrNotFound) })
	return &http.Server{
		Addr:              addr,
		Handler:           s.wrap(origins.Handler(s.mux)),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// wrap bounds each request and logs it by its route. The log has no path, query,
// header or body: those can have addresses and tokens.
func (s *server) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, out := time.Now(), &statusWriter{ResponseWriter: w}
		w.Header().Set("Cache-Control", noStore)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		files := s.Files != nil && r.URL.Path == FilesPath // which bounds its own time and sizes
		if r.URL.Path != streamPath && !files {            // the stream bounds its own steps
			ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
			defer cancel()
			r = r.WithContext(ctx)
		}
		if !strings.HasPrefix(r.URL.Path, webhookBase) && !files { // which have limits of their own
			r.Body = http.MaxBytesReader(out, r.Body, s.MaxBody)
		}
		defer func() {
			if v := recover(); v != nil {
				slog.Error("a request panicked", "route", r.Pattern, "stack", string(debug.Stack()))
				if out.status == 0 {
					refuse(out, r, errors.New("panic"))
				}
			}
			slog.Debug("request", "method", r.Method, "route", r.Pattern, "status", out.status, "ms", time.Since(start).Milliseconds())
		}()
		next.ServeHTTP(out, r)
	})
}

// caller signs a caller in. A token that was sent counts before the certificate.
func (s *server) caller(r *http.Request) (domain.Caller, error) {
	values := r.Header.Values("Authorization")
	if len(values) == 0 && s.certificate != nil {
		return s.certificate(r)
	}
	if len(values) != 1 || s.Tokens == nil {
		return domain.Caller{}, domain.ErrUnauthenticated
	}
	scheme, token, _ := strings.Cut(values[0], " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return domain.Caller{}, domain.ErrUnauthenticated
	}
	return s.Tokens.Verify(strings.TrimSpace(token))
}

// answer is what a route returns. Without a message it has no body.
type answer struct {
	status int
	body   proto.Message
}

func ok(m proto.Message) (answer, error) { return answer{http.StatusOK, m}, nil }

// handle adds a route for callers who are signed in.
func (s *server) handle(pattern string, run func(r *http.Request, by domain.Caller) (answer, error)) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		by, err := s.caller(r)
		var a answer
		if err == nil {
			a, err = run(r, by)
		}
		if err != nil {
			refuse(w, r, err)
			return
		}
		if a.body == nil {
			w.WriteHeader(a.status)
			return
		}
		write(w, a.status, "application/json", a.body)
	})
}

func write(w http.ResponseWriter, status int, kind string, m proto.Message) {
	body, err := wire.Marshal(m)
	if err != nil {
		slog.Error("encode an answer", "type", m.ProtoReflect().Descriptor().FullName(), "err", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", kind)
	w.WriteHeader(status)
	_, _ = w.Write(body) // the caller may be gone
}

// refusals are the errors that callers are told, in the codes of admin.proto.
var refusals = []struct {
	err    error
	status int
	code   string
}{
	{domain.ErrUnauthenticated, http.StatusUnauthorized, "unauthenticated"},
	{domain.ErrKeysPending, http.StatusServiceUnavailable, "unavailable"},
	{domain.ErrInvalid, http.StatusBadRequest, "invalid_request"},
	{domain.ErrSensitiveDowngrade, http.StatusForbidden, "sensitive_downgrade"},
	{domain.ErrPermissionDenied, http.StatusForbidden, "permission_denied"},
	{domain.ErrAuthorizationRequired, http.StatusForbidden, "authorization_required"},
	{domain.ErrOutsideAuthorization, http.StatusForbidden, "outside_authorization"},
	{domain.ErrNotFound, http.StatusNotFound, "not_found"},
	{domain.ErrRevisionConflict, http.StatusConflict, "revision_conflict"},
	{domain.ErrSnapshotConflict, http.StatusConflict, "snapshot_conflict"},
	{domain.ErrConsentConflict, http.StatusConflict, "consent_conflict"},
	{domain.ErrAuthorizationConflict, http.StatusConflict, "authorization_conflict"},
	{domain.ErrStateConflict, http.StatusConflict, "state_conflict"},
	{domain.ErrIdempotencyConflict, http.StatusConflict, "idempotency_conflict"},
	{domain.ErrAddressInUse, http.StatusConflict, "address_in_use"},
	{domain.ErrCursorExpired, http.StatusGone, "cursor_expired"},
	{domain.ErrQuotaExhausted, http.StatusTooManyRequests, "quota_exhausted"},
	{domain.ErrDirectoryUnavailable, http.StatusServiceUnavailable, "directory_unavailable"},
	{domain.ErrProviderUnavailable, http.StatusServiceUnavailable, "provider_unavailable"},
	{domain.ErrUnavailable, http.StatusServiceUnavailable, "unavailable"},
}

// refuse answers with a Problem. What went wrong inside is logged and not told.
func refuse(w http.ResponseWriter, r *http.Request, err error) {
	p := &commonv1.Problem{Status: http.StatusInternalServerError, Code: "internal", Detail: "internal error"}
	for _, known := range refusals {
		if errors.Is(err, known.err) {
			p.Status, p.Code, p.Detail = int32(known.status), known.code, err.Error() //nolint:gosec // an HTTP status
			break
		}
	}
	var field *domain.FieldError
	switch {
	case p.Code == "unauthenticated":
		// Why a token was refused helps only who forges one.
		p.Detail = domain.ErrUnauthenticated.Error()
		w.Header().Set("WWW-Authenticate", "Bearer")
	case errors.As(err, &field):
		p.Errors = []*commonv1.ProblemError{{Message: field.Reason, Location: field.Field}}
	case p.Code == "internal" && r.Context().Err() != nil:
		p.Status, p.Code, p.Detail = http.StatusServiceUnavailable, "unavailable", domain.ErrUnavailable.Error()
	case p.Code == "internal":
		slog.Error("a request failed", "method", r.Method, "route", r.Pattern, "err", err)
	}
	if p.Status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	p.Title = http.StatusText(int(p.Status))
	write(w, int(p.Status), "application/problem+json", p)
}

func (s *server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.Health.Check(r.Context()); err != nil {
		refuse(w, r, domain.ErrUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// uiRoutes serves the manifest and the web UI. They hold no data, so they need
// no sign-in.
func (s *server) uiRoutes() {
	hash := uiHash(s.UI)
	s.mux.HandleFunc("GET /ui/health", func(w http.ResponseWriter, r *http.Request) {
		code, status := http.StatusOK, "ok"
		if s.Health.Check(r.Context()) != nil {
			code, status = http.StatusServiceUnavailable, "unhealthy"
		}
		write(w, code, "application/json", &commonv1.ServiceManifest{
			Name: domain.ServiceName, Label: "Email", Route: "/uplink", Display: "nav", Icon: "mail",
			Version: &s.Version, Status: &status, UiHash: &hash, WsPaths: []string{streamPath},
			Capabilities: []string{policyContract}, CapabilityBasePaths: map[string]string{policyContract: policyBase},
		})
	})
	files := http.StripPrefix("/ui/", http.FileServerFS(s.UI))
	s.mux.HandleFunc("GET /ui/{path...}", func(w http.ResponseWriter, r *http.Request) {
		path := r.PathValue("path")
		if info, err := fs.Stat(s.UI, path); err != nil || info.IsDir() {
			refuse(w, r, domain.ErrNotFound)
			return
		}
		// The names of assets change with their content.
		w.Header().Set("Cache-Control", "no-cache")
		if strings.HasPrefix(path, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
}

// uiHash is a short hash of every file, by which Scope notices a new build.
func uiHash(files fs.FS) string {
	sum := sha256.New()
	err := fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := fs.ReadFile(files, path)
		one := sha256.Sum256(content)
		_, _ = sum.Write(append([]byte(path+"\x00"), one[:]...)) // never fails
		return err
	})
	if err != nil {
		slog.Error("the web UI can't be read", "err", err)
	}
	return hex.EncodeToString(sum.Sum(nil))[:16]
}
