// SPDX-License-Identifier: Apache-2.0

// Package bloblink signs links to objects that Uplink keeps itself, and serves
// them. It gives them what the signed links of S3 have: an upload only takes the
// bytes that it was signed for, and a download is never a page.
package bloblink

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	checksumHeader = "x-amz-checksum-sha256"
	minKeyBytes    = 32
	// transferTimeout is how long one upload or download may take.
	transferTimeout = 15 * time.Minute
)

// Objects are what the links lead to.
type Objects interface {
	Put(ctx context.Context, key string, data []byte) (version string, err error)
	// Read fails with domain.ErrNotFound when there is no such object.
	Read(ctx context.Context, key string) (io.ReadSeekCloser, error)
}

// Links signs links with a key. Every process that serves them needs the same one.
type Links struct {
	base string
	key  []byte
	now  func() time.Time
}

// New returns Links for base, the https URL where Handler is served.
func New(base string, key []byte, now func() time.Time) (*Links, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("signed links need an https:// URL without a user or query")
	}
	if len(key) < minKeyBytes {
		return nil, errors.New("the key of signed links is too short")
	}
	return &Links{base, key, now}, nil
}

func (l *Links) sign(q url.Values) string {
	mac := hmac.New(sha256.New, l.key)
	_, _ = io.WriteString(mac, q.Encode()) // never fails
	return hex.EncodeToString(mac.Sum(nil))
}

func (l *Links) link(q url.Values, expires time.Time) string {
	q.Set("expires", strconv.FormatInt(expires.Unix(), 10))
	q.Set("signature", l.sign(q))
	return l.base + "?" + q.Encode()
}

// SignUpload is that of domain.ObjectStore.
func (l *Links) SignUpload(_ context.Context, key string, f domain.StoredObject, expires time.Time) (domain.SignedUpload, error) {
	sum, err := hex.DecodeString(f.SHA256)
	if err != nil {
		return domain.SignedUpload{}, err
	}
	checksum := base64.StdEncoding.EncodeToString(sum)
	q := url.Values{"method": {http.MethodPut}, "key": {key}, "size": {strconv.FormatInt(f.SizeBytes, 10)}, "type": {f.MediaType}, "checksum": {checksum}}
	return domain.SignedUpload{URL: l.link(q, expires), Headers: map[string]string{"content-type": f.MediaType, checksumHeader: checksum}}, nil
}

// SignDownload is that of domain.ObjectStore.
func (l *Links) SignDownload(_ context.Context, o domain.StoredObject, expires time.Time) (string, error) {
	return l.link(url.Values{"method": {http.MethodGet}, "key": {o.ObjectKey}, "type": {domain.SafeMediaType(o.MediaType)},
		"disposition": {domain.Disposition(o.Filename)}}, expires), nil
}

// signed returns the query of a request whose link is good.
func (l *Links) signed(r *http.Request) (url.Values, bool) {
	q := r.URL.Query()
	given := q.Get("signature")
	q.Del("signature")
	expires, err := strconv.ParseInt(q.Get("expires"), 10, 64)
	return q, err == nil && hmac.Equal([]byte(given), []byte(l.sign(q))) && q.Get("method") == r.Method && l.now().Unix() < expires
}

// Handler serves the links to objects. The signature is all that a client needs.
func (l *Links) Handler(objects Objects) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Cache-Control", "private, no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Method == http.MethodOptions {
			h.Set("Access-Control-Allow-Methods", "GET, PUT")
			h.Set("Access-Control-Allow-Headers", "content-type, "+checksumHeader)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		q, ok := l.signed(r)
		if !ok {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		// Files take longer than the other requests of a server. Not every
		// ResponseWriter has deadlines, and then there is none to extend.
		ctx, cancel := context.WithTimeout(r.Context(), transferTimeout)
		defer cancel()
		until, conn := time.Now().Add(transferTimeout), http.NewResponseController(w)
		_ = conn.SetReadDeadline(until)
		_ = conn.SetWriteDeadline(until)
		if r.Method == http.MethodPut {
			put(ctx, w, r, q, objects)
			return
		}
		f, err := objects.Read(ctx, q.Get("key"))
		if errors.Is(err, domain.ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		} else if err != nil {
			failed(w, "read", err)
			return
		}
		defer f.Close() //nolint:errcheck // only read
		h.Set("Content-Type", q.Get("type"))
		h.Set("Content-Disposition", q.Get("disposition"))
		// The links may have the same origin as the web UI.
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		http.ServeContent(w, r, "", time.Time{}, f)
	})
}

func put(ctx context.Context, w http.ResponseWriter, r *http.Request, q url.Values, objects Objects) {
	if strconv.FormatInt(r.ContentLength, 10) != q.Get("size") || r.Header.Get("Content-Type") != q.Get("type") || r.Header.Get(checksumHeader) != q.Get("checksum") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, r.ContentLength))
	sum := sha256.Sum256(data)
	if err != nil || base64.StdEncoding.EncodeToString(sum[:]) != q.Get("checksum") {
		http.Error(w, "the checksum differs", http.StatusBadRequest)
		return
	}
	if _, err := objects.Put(ctx, q.Get("key"), data); err != nil {
		failed(w, "write", err)
	}
}

func failed(w http.ResponseWriter, what string, err error) {
	slog.Error("a file of a signed link failed", "step", what, "err", err)
	http.Error(w, "storage error", http.StatusInternalServerError)
}
