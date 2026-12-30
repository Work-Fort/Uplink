// SPDX-License-Identifier: Apache-2.0

// Package oidc verifies bearer JWTs against an OpenID Connect issuer's keys.
package oidc

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	refreshEvery  = 15 * time.Minute
	retryEvery    = 30 * time.Second // after a failure, and between unknown key IDs
	fetchTimeout  = 10 * time.Second
	leeway        = time.Minute
	maxBody       = 1 << 20
	minRSAKeyBits = 2048
)

var algorithms = []jose.SignatureAlgorithm{jose.RS256, jose.ES256}

// Config describes the issuer.
type Config struct {
	Issuer     string // exact iss claim
	JWKSURL    string // found by discovery when empty
	Audiences  []string
	CACertFile string // more authorities for the issuer's HTTPS
	// CheckURL refuses URLs that keys must not come from: discovery and
	// redirects can name any.
	CheckURL func(string) error
}

// Verifier checks tokens against cached keys. Run fetches the keys, and Verify
// never waits for that, so an issuer that is slow or away can't hold up a
// request.
type Verifier struct {
	cfg    Config
	client *http.Client
	kick   chan struct{}

	mu          sync.Mutex
	keys        []jose.JSONWebKey
	loaded      bool // a key set was fetched, though it may hold no usable key
	pending     bool // a fetch was asked for or is running
	lastAttempt time.Time
	lastSuccess time.Time
}

var _ domain.TokenVerifier = (*Verifier)(nil)

// New returns a Verifier without keys. Run must be called for it to get any.
func New(cfg Config) (*Verifier, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.CACertFile != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		pem, err := os.ReadFile(cfg.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("read the issuer's CA: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates in %s", cfg.CACertFile)
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	v := &Verifier{cfg: cfg, kick: make(chan struct{}, 1), pending: true}
	v.client = &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return cfg.CheckURL(req.URL.String())
		},
	}
	return v, nil
}

// Run fetches the keys now, then regularly and when a token names an unknown
// one, until ctx ends. A failed fetch leaves the keys as they are.
func (v *Verifier) Run(ctx context.Context) {
	for {
		wait := refreshEvery
		if err := v.refresh(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("oidc: could not fetch the issuer's keys", "issuer", v.cfg.Issuer, "err", err)
			wait = retryEvery
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-v.kick:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// LastRefresh returns when the keys were last fetched; zero when never.
func (v *Verifier) LastRefresh() time.Time {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.lastSuccess
}

func (v *Verifier) refresh(ctx context.Context) error {
	v.mu.Lock()
	v.pending, v.lastAttempt = true, time.Now()
	v.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	keys, err := v.fetchKeys(ctx)

	v.mu.Lock()
	defer v.mu.Unlock()
	v.pending = false
	if err != nil {
		return err
	}
	v.keys, v.loaded, v.lastSuccess = keys, true, time.Now()
	return nil
}

func (v *Verifier) fetchKeys(ctx context.Context) ([]jose.JSONWebKey, error) {
	jwksURL := v.cfg.JWKSURL
	if jwksURL == "" {
		var doc struct {
			Issuer  string `json:"issuer"`
			JWKSURI string `json:"jwks_uri"`
		}
		if err := v.getJSON(ctx, strings.TrimSuffix(v.cfg.Issuer, "/")+"/.well-known/openid-configuration", &doc); err != nil {
			return nil, fmt.Errorf("discovery: %w", err)
		}
		if doc.Issuer != v.cfg.Issuer {
			return nil, fmt.Errorf("discovery: the issuer calls itself %q", doc.Issuer)
		}
		jwksURL = doc.JWKSURI
	}
	// Keys are decoded one by one: one of an unknown type must not lose the rest.
	var set struct {
		Keys *[]json.RawMessage `json:"keys"`
	}
	if err := v.getJSON(ctx, jwksURL, &set); err != nil {
		return nil, fmt.Errorf("jwks: %w", err)
	}
	if set.Keys == nil {
		return nil, errors.New("jwks: no keys member")
	}
	var keys []jose.JSONWebKey
	for _, raw := range *set.Keys {
		var k jose.JSONWebKey
		if json.Unmarshal(raw, &k) == nil && (k.Use == "" || k.Use == "sig") && algorithmOf(k) != "" {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

func (v *Verifier) getJSON(ctx context.Context, url string, dst any) error {
	if err := v.cfg.CheckURL(url); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := v.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close() //nolint:errcheck // only read from
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, res.Status)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, dst)
}

// algorithmOf returns the accepted algorithm that k verifies, or "".
func algorithmOf(k jose.JSONWebKey) jose.SignatureAlgorithm {
	var alg jose.SignatureAlgorithm
	switch key := k.Key.(type) {
	case *rsa.PublicKey:
		if key.N.BitLen() >= minRSAKeyBits {
			alg = jose.RS256
		}
	case *ecdsa.PublicKey:
		if key.Curve == elliptic.P256() {
			alg = jose.ES256
		}
	}
	if k.Algorithm != "" && k.Algorithm != string(alg) {
		return ""
	}
	return alg
}

// Verify implements domain.TokenVerifier.
func (v *Verifier) Verify(token string) (domain.Caller, error) {
	tok, err := jwt.ParseSigned(token, algorithms)
	if err != nil {
		return domain.Caller{}, invalid(err)
	}
	keys, err := v.keysFor(tok.Headers[0])
	if err != nil {
		return domain.Caller{}, err
	}
	var claims jwt.Claims
	err = errors.New("no key fits the token")
	for _, k := range keys {
		if err = tok.Claims(k.Key, &claims); err == nil {
			break
		}
	}
	if err != nil {
		return domain.Caller{}, invalid(err)
	}
	if claims.Expiry == nil || claims.Subject == "" {
		return domain.Caller{}, invalid(errors.New("the token needs exp and sub"))
	}
	if err := claims.ValidateWithLeeway(jwt.Expected{
		Issuer: v.cfg.Issuer, AnyAudience: v.cfg.Audiences, Time: time.Now(),
	}, leeway); err != nil {
		return domain.Caller{}, invalid(err)
	}
	return domain.Caller{Kind: domain.KindUser, ID: claims.Subject, Issuer: claims.Issuer}, nil
}

func invalid(err error) error { return fmt.Errorf("%w: %w", domain.ErrUnauthenticated, err) }

// keysFor returns the cached keys a token with this header may be signed with.
// When there are none it asks Run for a fetch, and doesn't wait for it.
func (v *Verifier) keysFor(h jose.Header) ([]jose.JSONWebKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	var fit []jose.JSONWebKey
	for _, k := range v.keys {
		if (h.KeyID == "" || k.KeyID == h.KeyID) && string(algorithmOf(k)) == h.Algorithm {
			fit = append(fit, k)
		}
	}
	if len(fit) > 0 {
		return fit, nil
	}
	if !v.pending && time.Since(v.lastAttempt) >= retryEvery {
		v.pending = true
		select {
		case v.kick <- struct{}{}:
		default: // one is waiting already
		}
	}
	if v.pending || !v.loaded {
		return nil, domain.ErrKeysPending
	}
	return nil, invalid(errors.New("unknown signing key"))
}
