// SPDX-License-Identifier: Apache-2.0

// Package s3test is a small S3 server that checks the signatures and checksums
// of what it gets. Only tests import it.
package s3test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The settings of every Server.
const (
	Region    = "auto"
	Bucket    = "mail"
	AccessKey = "synthetic-id"
	SecretKey = "synthetic-key"
)

// Server has one bucket.
type Server struct {
	*httptest.Server
	CACertFile string

	mu      sync.Mutex
	objects map[string][]byte
	direct  []Direct
}

// Direct is a request with a signed URL, as people's own programs make it.
type Direct struct {
	Method string
	Header http.Header
}

// Direct lists the requests with signed URLs so far.
func (s *Server) Direct() []Direct {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.direct)
}

// New starts a server that ends with the test.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{objects: map[string][]byte{}}
	s.Server = httptest.NewTLSServer(s)
	t.Cleanup(s.Close)
	s.CACertFile = filepath.Join(t.TempDir(), "s3.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
	if err := os.WriteFile(s.CACertFile, cert, 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// Keys lists the objects.
func (s *Server) Keys() (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.objects {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func mac(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = io.WriteString(h, s) // never fails
	return h.Sum(nil)
}

// signed checks the AWS signature, version 4, of a request with a signed URL or
// an Authorization header.
func signed(r *http.Request) bool {
	q := r.URL.Query()
	date, scope, names, given, payload := q.Get("X-Amz-Date"), q.Get("X-Amz-Credential"), q.Get("X-Amz-SignedHeaders"), q.Get("X-Amz-Signature"), "UNSIGNED-PAYLOAD"
	if auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 "); ok {
		parts := map[string]string{}
		for p := range strings.SplitSeq(auth, ",") {
			k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
			parts[k] = v
		}
		date, payload = r.Header.Get("X-Amz-Date"), r.Header.Get("X-Amz-Content-Sha256")
		scope, names, given = parts["Credential"], parts["SignedHeaders"], parts["Signature"]
	} else {
		at, err := time.Parse("20060102T150405Z", date)
		lives, bad := strconv.Atoi(q.Get("X-Amz-Expires"))
		if err != nil || bad != nil || time.Now().After(at.Add(time.Duration(lives)*time.Second)) {
			return false
		}
	}
	q.Del("X-Amz-Signature")
	var headers strings.Builder
	for name := range strings.SplitSeq(names, ";") {
		value := strings.Join(r.Header.Values(name), ",")
		switch name {
		case "host":
			value = r.Host
		case "content-length":
			value = strconv.FormatInt(r.ContentLength, 10)
		}
		fmt.Fprintf(&headers, "%s:%s\n", name, strings.TrimSpace(value))
	}
	request := strings.Join([]string{r.Method, r.URL.EscapedPath(), strings.ReplaceAll(q.Encode(), "+", "%20"), headers.String(), names, payload}, "\n")
	sum := sha256.Sum256([]byte(request))
	id, scope, _ := strings.Cut(scope, "/")
	key := []byte("AWS4" + SecretKey)
	for part := range strings.SplitSeq(scope, "/") {
		key = mac(key, part)
	}
	want := hex.EncodeToString(mac(key, strings.Join([]string{"AWS4-HMAC-SHA256", date, scope, hex.EncodeToString(sum[:])}, "\n")))
	return id == AccessKey && strings.Contains(scope, "/"+Region+"/") && hmac.Equal([]byte(given), []byte(want))
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code) // the client may be gone
}

// ServeHTTP has the calls that Uplink makes, with the bucket in the path.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("X-Amz-Signature") {
		s.mu.Lock()
		s.direct = append(s.direct, Direct{r.Method, r.Header.Clone()})
		s.mu.Unlock()
	}
	key, ok := strings.CutPrefix(r.URL.Path, "/"+Bucket+"/")
	if !ok || !signed(r) {
		refuse(w, http.StatusForbidden, "SignatureDoesNotMatch")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		refuse(w, http.StatusBadRequest, "IncompleteBody")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	etag := func(b []byte) string { sum := sha256.Sum256(b); return `"` + hex.EncodeToString(sum[:16]) + `"` }
	switch r.Method {
	case http.MethodPut:
		if from := r.Header.Get("X-Amz-Copy-Source"); from != "" {
			from, _ = url.PathUnescape(from)
			data, ok := s.objects[strings.TrimPrefix(strings.TrimPrefix(from, "/"), Bucket+"/")]
			if !ok {
				refuse(w, http.StatusNotFound, "NoSuchKey")
				return
			}
			s.objects[key] = bytes.Clone(data)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(w, "<CopyObjectResult><ETag>%s</ETag><LastModified>2026-12-30T10:00:00.000Z</LastModified></CopyObjectResult>", etag(data))
			return
		}
		if strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
			body = unchunked(body)
		}
		sum := sha256.Sum256(body)
		if want := r.Header.Get("X-Amz-Checksum-Sha256"); want != "" && want != base64.StdEncoding.EncodeToString(sum[:]) {
			refuse(w, http.StatusBadRequest, "BadDigest")
			return
		}
		s.objects[key] = body
		w.Header().Set("ETag", etag(body))
	case http.MethodGet, http.MethodHead:
		data, ok := s.objects[key]
		if !ok {
			refuse(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		h, q := w.Header(), r.URL.Query()
		for name, from := range map[string]string{"Content-Type": "response-content-type", "Content-Disposition": "response-content-disposition", "Cache-Control": "response-cache-control"} {
			if v := q.Get(from); v != "" {
				h.Set(name, v)
			}
		}
		h.Set("ETag", etag(data))
		h.Set("Last-Modified", "Wed, 30 Dec 2026 10:00:00 GMT")
		h.Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data)
	case http.MethodDelete:
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		refuse(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

// unchunked takes the data out of the aws-chunked encoding.
func unchunked(b []byte) (out []byte) {
	for {
		head, rest, ok := bytes.Cut(b, []byte("\r\n"))
		size, _, _ := strings.Cut(string(head), ";")
		n, err := strconv.ParseInt(size, 16, 32)
		if !ok || err != nil || n == 0 || int(n)+2 > len(rest) {
			return out
		}
		out, b = append(out, rest[:n]...), rest[n+2:]
	}
}
