// SPDX-License-Identifier: Apache-2.0

// Package blobfs keeps objects in a directory, for tests and for programs that
// embed Uplink. Its Handler plays the part of the storage service: Uplink's own
// API never serves it.
package blobfs

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const checksumHeader = "x-amz-checksum-sha256"

// Store implements domain.ObjectStore.
type Store struct {
	root *os.Root
	base string
	key  []byte
	now  func() time.Time
}

var _ domain.ObjectStore = (*Store)(nil)

// New returns a store in dir. base is the https URL where Handler is served.
func New(dir, base string, now func() time.Time) (*Store, error) {
	if !strings.HasPrefix(base, "https://") {
		return nil, errors.New("signed links must be https")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails
	return &Store{root, strings.TrimSuffix(base, "/"), key, now}, nil
}

// Close closes the directory.
func (s *Store) Close() error { return s.root.Close() }

func (s *Store) sign(q url.Values) string {
	mac := hmac.New(sha256.New, s.key)
	_, _ = io.WriteString(mac, q.Encode()) // never fails
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Store) link(q url.Values, expires time.Time) string {
	q.Set("expires", strconv.FormatInt(expires.Unix(), 10))
	q.Set("signature", s.sign(q))
	return s.base + "/?" + q.Encode()
}

// SignUpload implements domain.ObjectStore.
func (s *Store) SignUpload(_ context.Context, key string, f domain.StoredObject, expires time.Time) (domain.SignedUpload, error) {
	sum, err := hex.DecodeString(f.SHA256)
	if err != nil {
		return domain.SignedUpload{}, err
	}
	checksum := base64.StdEncoding.EncodeToString(sum)
	q := url.Values{"method": {http.MethodPut}, "key": {key}, "size": {strconv.FormatInt(f.SizeBytes, 10)}, "type": {f.MediaType}, "checksum": {checksum}}
	return domain.SignedUpload{URL: s.link(q, expires), Headers: map[string]string{"content-type": f.MediaType, checksumHeader: checksum}}, nil
}

// SignDownload implements domain.ObjectStore.
func (s *Store) SignDownload(_ context.Context, o domain.StoredObject, expires time.Time) (string, error) {
	return s.link(url.Values{"method": {http.MethodGet}, "key": {o.ObjectKey}, "type": {domain.SafeMediaType(o.MediaType)},
		"disposition": {domain.Disposition(o.Filename)}}, expires), nil
}

// Handler serves the signed links.
func (s *Store) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		if r.Method == http.MethodOptions {
			h.Set("Access-Control-Allow-Methods", "GET, PUT")
			h.Set("Access-Control-Allow-Headers", "content-type, "+checksumHeader)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		q := r.URL.Query()
		given := q.Get("signature")
		q.Del("signature")
		expires, err := strconv.ParseInt(q.Get("expires"), 10, 64)
		if err != nil || !hmac.Equal([]byte(given), []byte(s.sign(q))) || q.Get("method") != r.Method || s.now().Unix() >= expires {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPut {
			if strconv.FormatInt(r.ContentLength, 10) != q.Get("size") || r.Header.Get("Content-Type") != q.Get("type") || r.Header.Get(checksumHeader) != q.Get("checksum") {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			data, err := io.ReadAll(r.Body)
			sum := sha256.Sum256(data)
			if err != nil || base64.StdEncoding.EncodeToString(sum[:]) != q.Get("checksum") {
				http.Error(w, "the checksum differs", http.StatusBadRequest)
				return
			}
			if _, err := s.Put(r.Context(), q.Get("key"), data); err != nil {
				http.Error(w, "storage error", http.StatusInternalServerError)
			}
			return
		}
		f, err := s.Open(r.Context(), q.Get("key"), "")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close() //nolint:errcheck // only read
		h.Set("Content-Type", q.Get("type"))
		h.Set("Content-Disposition", q.Get("disposition"))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-store")
		_, _ = io.Copy(w, f) // the client may be gone
	})
}

// Put implements domain.ObjectStore. A reader never sees a part of an object.
func (s *Store) Put(_ context.Context, key string, data []byte) (string, error) {
	return "", s.write(key, strings.NewReader(string(data)))
}

func (s *Store) write(key string, from io.Reader) error {
	if err := s.root.MkdirAll(path.Dir(key), 0o700); err != nil {
		return err
	}
	part := key + ".part-" + rand.Text()
	f, err := s.root.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, from)
	if err = errors.Join(err, f.Close()); err == nil {
		err = s.root.Rename(part, key)
	}
	if err != nil {
		return errors.Join(err, s.root.Remove(part))
	}
	return nil
}

// Pin implements domain.ObjectStore.
func (s *Store) Pin(ctx context.Context, from, to string, size int64, want string) (string, error) {
	f, err := s.Open(ctx, from, "")
	if errors.Is(err, domain.ErrNotFound) {
		return "", fmt.Errorf("%w: nothing was uploaded", domain.ErrStateConflict)
	} else if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // only read
	sum := sha256.New()
	n := &counter{}
	if err := s.write(to, io.TeeReader(f, io.MultiWriter(sum, n))); err != nil {
		return "", err
	}
	if n.n != size || hex.EncodeToString(sum.Sum(nil)) != want {
		return "", errors.Join(fmt.Errorf("%w: the uploaded bytes are others", domain.ErrStateConflict), s.Delete(ctx, to, ""))
	}
	return "", nil
}

type counter struct{ n int64 }

func (c *counter) Write(b []byte) (int, error) {
	c.n += int64(len(b))
	return len(b), nil
}

// Open implements domain.ObjectStore.
func (s *Store) Open(_ context.Context, key, _ string) (io.ReadCloser, error) {
	f, err := s.root.Open(key)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, domain.ErrNotFound
	}
	return f, err
}

// Delete implements domain.ObjectStore.
func (s *Store) Delete(_ context.Context, key, _ string) error {
	if err := s.root.Remove(key); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
