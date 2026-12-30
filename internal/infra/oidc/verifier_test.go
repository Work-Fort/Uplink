// SPDX-License-Identifier: Apache-2.0

package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/Work-Fort/Uplink/internal/domain"
)

type issuer struct {
	*httptest.Server
	jwks    atomic.Value // string
	fetches atomic.Int32
	hold    chan struct{} // when set, key requests wait for it to close
}

func newIssuer(t *testing.T, keys ...jose.JSONWebKey) *issuer {
	t.Helper()
	i := &issuer{}
	i.publish(t, keys...)
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": i.URL, "jwks_uri": i.URL + "/keys"})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		i.fetches.Add(1)
		if i.hold != nil {
			select {
			case <-i.hold:
			case <-r.Context().Done():
			}
		}
		_, _ = w.Write([]byte(i.jwks.Load().(string)))
	})
	i.Server = httptest.NewServer(mux)
	t.Cleanup(i.Close)
	return i
}

func (i *issuer) publish(t *testing.T, keys ...jose.JSONWebKey) {
	t.Helper()
	list := []any{map[string]string{"kty": "future", "kid": "x"}} // must be skipped
	for _, k := range keys {
		list = append(list, k)
	}
	raw, err := json.Marshal(map[string]any{"keys": list})
	if err != nil {
		t.Fatal(err)
	}
	i.jwks.Store(string(raw))
}

func (i *issuer) verifier(t *testing.T) *Verifier {
	t.Helper()
	v, err := New(Config{Issuer: i.URL, Audiences: []string{"depot"}, CheckURL: func(string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type signer struct {
	key crypto.Signer
	alg jose.SignatureAlgorithm
	kid string
}

func newRSA(t *testing.T, kid string, bits int) signer {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	return signer{k, jose.RS256, kid}
}

func newEC(t *testing.T, kid string) signer {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signer{k, jose.ES256, kid}
}

func (s signer) jwk() jose.JSONWebKey {
	return jose.JSONWebKey{Key: s.key.Public(), KeyID: s.kid, Use: "sig", Algorithm: string(s.alg)}
}

func (s signer) sign(t *testing.T, claims any) string {
	t.Helper()
	js, err := jose.NewSigner(jose.SigningKey{Algorithm: s.alg, Key: jose.JSONWebKey{Key: s.key, KeyID: s.kid}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(js).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func claims(iss string, change func(map[string]any)) map[string]any {
	c := map[string]any{"iss": iss, "sub": "kim", "aud": "depot", "exp": time.Now().Add(time.Hour).Unix()}
	if change != nil {
		change(c)
	}
	return c
}

func TestVerify(t *testing.T) {
	rs, es, weak := newRSA(t, "rs", 2048), newEC(t, "es"), newRSA(t, "weak", 1024)
	i := newIssuer(t, rs.jwk(), es.jwk(), weak.jwk())
	v := i.verifier(t)
	if err := v.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	set := func(k string, val any) func(map[string]any) { return func(c map[string]any) { c[k] = val } }
	drop := func(k string) func(map[string]any) { return func(c map[string]any) { delete(c, k) } }
	ago := func(d time.Duration) int64 { return time.Now().Add(-d).Unix() }
	hs := func() string {
		js, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: make([]byte, 32)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := jwt.Signed(js).Claims(claims(i.URL, nil)).Serialize()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	for name, tc := range map[string]struct {
		token string
		ok    bool
	}{
		"RS256":             {rs.sign(t, claims(i.URL, nil)), true},
		"ES256":             {es.sign(t, claims(i.URL, nil)), true},
		"no kid":            {signer{es.key, es.alg, ""}.sign(t, claims(i.URL, nil)), true},
		"audience list":     {rs.sign(t, claims(i.URL, set("aud", []string{"x", "depot"}))), true},
		"expired in leeway": {rs.sign(t, claims(i.URL, set("exp", ago(30*time.Second)))), true},
		"expired":           {rs.sign(t, claims(i.URL, set("exp", ago(2*time.Minute)))), false},
		"not yet valid":     {rs.sign(t, claims(i.URL, set("nbf", ago(-2*time.Minute)))), false},
		"no exp":            {rs.sign(t, claims(i.URL, drop("exp"))), false},
		"no sub":            {rs.sign(t, claims(i.URL, drop("sub"))), false},
		"no aud":            {rs.sign(t, claims(i.URL, drop("aud"))), false},
		"other audience":    {rs.sign(t, claims(i.URL, set("aud", "x"))), false},
		"other issuer":      {rs.sign(t, claims(i.URL+"/", nil)), false},
		"forged":            {newRSA(t, "rs", 2048).sign(t, claims(i.URL, nil)), false},
		"kid of other type": {signer{es.key, es.alg, "rs"}.sign(t, claims(i.URL, nil)), false},
		"weak key":          {weak.sign(t, claims(i.URL, nil)), false},
		"HS256":             {hs(), false},
		"unsigned":          {"eyJhbGciOiJub25lIn0.e30.", false},
		"garbage":           {"x", false},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := v.Verify(tc.token)
			if tc.ok && (err != nil || p.Principal() != "user:kim") {
				t.Errorf("got %v, %v", p, err)
			}
			if !tc.ok && !errors.Is(err, domain.ErrUnauthenticated) {
				t.Errorf("got %v, %v", p, err)
			}
		})
	}
}

func TestVerifyDoesNotWaitForTheIssuer(t *testing.T) {
	key := newEC(t, "a")
	i := newIssuer(t, key.jwk())
	i.hold = make(chan struct{})
	v := i.verifier(t)
	run(t, v)
	token := key.sign(t, claims(i.URL, nil))

	eventually(t, func() bool { return i.fetches.Load() == 1 }) // the issuer now hangs
	start := time.Now()
	if _, err := v.Verify(token); !errors.Is(err, domain.ErrKeysPending) {
		t.Errorf("got %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %v", d)
	}
	close(i.hold)
	eventually(t, func() bool { _, err := v.Verify(token); return err == nil })
}

func TestUnknownKeyIsFetchedInTheBackground(t *testing.T) {
	old, rotated := newEC(t, "old"), newEC(t, "new")
	i := newIssuer(t, old.jwk())
	v := i.verifier(t)
	run(t, v)
	eventually(t, func() bool { return !v.LastRefresh().IsZero() })

	i.publish(t, rotated.jwk())
	token := rotated.sign(t, claims(i.URL, nil))
	if _, err := v.Verify(token); !errors.Is(err, domain.ErrUnauthenticated) {
		t.Errorf("just after a fetch: %v", err)
	}
	if n := i.fetches.Load(); n != 1 {
		t.Errorf("%d fetches", n)
	}
	v.mu.Lock()
	v.lastAttempt = time.Now().Add(-retryEvery)
	v.mu.Unlock()
	if _, err := v.Verify(token); !errors.Is(err, domain.ErrKeysPending) {
		t.Errorf("when a fetch is due: %v", err)
	}
	eventually(t, func() bool { _, err := v.Verify(token); return err == nil })
	if _, err := v.Verify(old.sign(t, claims(i.URL, nil))); !errors.Is(err, domain.ErrUnauthenticated) {
		t.Errorf("withdrawn key: %v", err)
	}
}

func TestFailedFetchKeepsKeys(t *testing.T) {
	key := newEC(t, "a")
	i := newIssuer(t, key.jwk())
	v := i.verifier(t)
	if err := v.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"{}", "not json"} {
		i.jwks.Store(body)
		if v.refresh(t.Context()) == nil {
			t.Errorf("%q was accepted", body)
		}
	}
	if _, err := v.Verify(key.sign(t, claims(i.URL, nil))); err != nil {
		t.Error(err)
	}
}

func TestDiscoveredURLIsChecked(t *testing.T) {
	i := newIssuer(t, newEC(t, "a").jwk())
	v := i.verifier(t)
	v.cfg.CheckURL = func(u string) error {
		if u == i.URL+"/keys" {
			return errors.New("refused")
		}
		return nil
	}
	if v.refresh(t.Context()) == nil || i.fetches.Load() != 0 {
		t.Error("the keys were fetched")
	}
}

func run(t *testing.T, v *Verifier) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); v.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}
