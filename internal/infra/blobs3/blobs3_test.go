// SPDX-License-Identifier: Apache-2.0

package blobs3_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/blobs3"
	"github.com/Work-Fort/Uplink/internal/infra/s3test"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func config(s *s3test.Server) blobs3.Config {
	return blobs3.Config{Endpoint: s.URL, Region: s3test.Region, Bucket: s3test.Bucket, AccessKey: domain.NewSecret(s3test.AccessKey),
		SecretKey: domain.NewSecret(s3test.SecretKey), PathStyle: true, CACertFile: s.CACertFile}
}

func TestStore(t *testing.T) {
	ctx, server := t.Context(), s3test.New(t)
	store, err := blobs3.New(config(server), time.Now)
	check(t, err)
	const data = "the original bytes"
	sum := sha256.Sum256([]byte(data))
	f := domain.StoredObject{Filename: "päper \"1\".html", MediaType: "text/html", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	signed, err := store.SignUpload(ctx, "uploads/a", f, time.Now().Add(time.Minute))
	check(t, err)
	if !strings.HasPrefix(signed.URL, "https://") || strings.Contains(signed.URL, s3test.SecretKey) {
		t.Fatalf("%s", signed.URL)
	}
	put := func(body string, change func(http.Header)) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, signed.URL, strings.NewReader(body))
		check(t, err)
		for k, v := range signed.Headers {
			req.Header.Set(k, v)
		}
		if change != nil {
			change(req.Header)
		}
		res, err := server.Client().Do(req)
		check(t, err)
		check(t, res.Body.Close())
		return res.StatusCode
	}
	_, err = store.Pin(ctx, "uploads/a", "objects/a", f.SizeBytes, f.SHA256)
	if !errors.Is(err, domain.ErrStateConflict) {
		t.Errorf("without an upload: %v", err)
	}
	for name, code := range map[string]int{
		"longer":           put(data+"!", nil),
		"other bytes":      put(strings.ToUpper(data), nil),
		"without checksum": put(data, func(h http.Header) { h.Del("x-amz-checksum-sha256") }),
		"another type":     put(data, func(h http.Header) { h.Set("content-type", "text/plain") }),
	} {
		if code < 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code := put(data, nil); code != http.StatusOK {
		t.Fatalf("the upload got %d", code)
	}
	version, err := store.Pin(ctx, "uploads/a", "objects/a", f.SizeBytes, f.SHA256)
	check(t, err)
	_, err = store.Put(ctx, "uploads/a", []byte("replaced"))
	check(t, err)
	if _, err := store.Pin(ctx, "uploads/a", "objects/b", f.SizeBytes, f.SHA256); !errors.Is(err, domain.ErrStateConflict) {
		t.Errorf("other bytes were pinned: %v", err)
	}
	if got := server.Keys(); !slices.Equal(got, []string{"objects/a", "uploads/a"}) {
		t.Errorf("%v", got)
	}

	f.ObjectKey, f.ObjectVersion = "objects/a", version
	link, err := store.SignDownload(ctx, f, time.Now().Add(time.Minute))
	check(t, err)
	get := func(link string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
		check(t, err)
		res, err := server.Client().Do(req)
		check(t, err)
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}
	res := get(link)
	body, err := io.ReadAll(res.Body)
	check(t, err)
	if string(body) != data || res.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment;") {
		t.Errorf("%q, %v", body, res.Header)
	}
	// Nobody makes a page of it by changing the link.
	u, err := url.Parse(link)
	check(t, err)
	q := u.Query()
	q.Set("response-content-type", "text/html")
	u.RawQuery = q.Encode()
	if res := get(u.String()); res.StatusCode != http.StatusForbidden {
		t.Errorf("a changed link got %d", res.StatusCode)
	}

	large := bytes.Repeat([]byte("x"), 6<<20)
	_, err = store.Put(ctx, "objects/large", large)
	check(t, err)
	r, err := store.Open(ctx, "objects/large", "")
	check(t, err)
	got, err := io.ReadAll(r)
	check(t, errors.Join(err, r.Close()))
	if !bytes.Equal(got, large) {
		t.Errorf("%d bytes came back", len(got))
	}
	for range 2 { // also when it is gone
		check(t, store.Delete(ctx, "objects/large", ""))
	}
	if _, err := store.Open(ctx, "objects/large", ""); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a deleted object: %v", err)
	}
}

func TestRefusedSettings(t *testing.T) {
	good := config(s3test.New(t))
	for name, change := range map[string]func(*blobs3.Config){
		"plain HTTP":  func(c *blobs3.Config) { c.Endpoint = "http://s3.example" },
		"a path":      func(c *blobs3.Config) { c.Endpoint += "/bucket" },
		"credentials": func(c *blobs3.Config) { c.Endpoint = "https://a:b@s3.example" },
		"no such CA":  func(c *blobs3.Config) { c.CACertFile = "/none.pem" },
		"not a CA":    func(c *blobs3.Config) { c.CACertFile = "blobs3_test.go" },
	} {
		c := good
		change(&c)
		if _, err := blobs3.New(c, time.Now); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	c := good
	c.SecretKey = domain.NewSecret("another")
	store, err := blobs3.New(c, time.Now)
	check(t, err)
	if _, err := store.Put(t.Context(), "objects/a", []byte("a")); err == nil || strings.Contains(err.Error(), "another") {
		t.Errorf("a wrong key: %v", err)
	}
}
