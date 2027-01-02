// SPDX-License-Identifier: Apache-2.0

// Package infra_test holds every file storage to one contract.
package infra_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/blobdb"
	"github.com/Work-Fort/Uplink/internal/infra/blobfs"
	"github.com/Work-Fort/Uplink/internal/infra/bloblink"
	"github.com/Work-Fort/Uplink/internal/infra/blobs3"
	"github.com/Work-Fort/Uplink/internal/infra/dbtest"
	"github.com/Work-Fort/Uplink/internal/infra/s3test"
	"github.com/Work-Fort/Uplink/internal/infra/sqlstore"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// contract is one storage, and a client that trusts its certificate.
type contract struct {
	*testing.T
	store  domain.ObjectStore
	client *http.Client
}

// served is a server for the handler of a storage that has none of its own.
func served(t *testing.T, open func(*bloblink.Links) (domain.ObjectStore, http.Handler)) *contract {
	t.Helper()
	var handler http.Handler
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(server.Close)
	links, err := bloblink.New(server.URL+"/v1/files", bytes.Repeat([]byte("k"), 32), time.Now)
	check(t, err)
	store, h := open(links)
	handler = h
	return &contract{t, store, server.Client()}
}

func TestObjectStores(t *testing.T) {
	t.Run("s3", func(t *testing.T) {
		t.Parallel()
		server := s3test.New(t)
		store, err := blobs3.New(blobs3.Config{Endpoint: server.URL, Region: s3test.Region, Bucket: s3test.Bucket, AccessKey: domain.NewSecret(s3test.AccessKey),
			SecretKey: domain.NewSecret(s3test.SecretKey), PathStyle: true, CACertFile: server.CACertFile}, time.Now)
		check(t, err)
		(&contract{t, store, server.Client()}).run()
	})
	t.Run("fs", func(t *testing.T) {
		t.Parallel()
		served(t, func(links *bloblink.Links) (domain.ObjectStore, http.Handler) {
			store, err := blobfs.New(filepath.Join(t.TempDir(), "made", "files"), links)
			check(t, err)
			t.Cleanup(func() { check(t, store.Close()) })
			return store, store.Handler()
		}).run()
	})
	t.Run("db", func(t *testing.T) {
		t.Parallel()
		dbtest.Each(t, func(t *testing.T, db string) {
			served(t, func(links *bloblink.Links) (domain.ObjectStore, http.Handler) {
				table, err := sqlstore.Open(t.Context(), db)
				check(t, err)
				t.Cleanup(func() { check(t, table.Close()) })
				store := blobdb.New(table, links)
				return store, store.Handler()
			}).run()
		})
	})
}

func (c *contract) do(method, link, body string, header map[string]string) (*http.Response, string) {
	c.Helper()
	req, err := http.NewRequestWithContext(c.Context(), method, link, strings.NewReader(body))
	check(c.T, err)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := c.client.Do(req)
	check(c.T, err)
	got, err := io.ReadAll(res.Body)
	check(c.T, errors.Join(err, res.Body.Close()))
	return res, string(got)
}

func (c *contract) read(key, version string) string {
	c.Helper()
	r, err := c.store.Open(c.Context(), key, version)
	check(c.T, err)
	got, err := io.ReadAll(r)
	check(c.T, errors.Join(err, r.Close()))
	return string(got)
}

func with(header map[string]string, name, value string) map[string]string {
	out := map[string]string{}
	for k, v := range header {
		out[k] = v
	}
	if out[name] = value; value == "" {
		delete(out, name)
	}
	return out
}

// changed is link with another value of a parameter that it has.
func changed(t *testing.T, link, value string, names ...string) string {
	t.Helper()
	u, err := url.Parse(link)
	check(t, err)
	q := u.Query()
	for _, name := range names {
		if q.Has(name) {
			q.Set(name, value)
			u.RawQuery = q.Encode()
			return u.String()
		}
	}
	t.Fatalf("the link has none of %v", names)
	return ""
}

func (c *contract) run() {
	ctx, soon := c.Context(), time.Now().Add(time.Minute)
	data := "bytes \x00\xff that are no text\r\n" + strings.Repeat("x", 2<<20)
	sum := sha256.Sum256([]byte(data))
	f := domain.StoredObject{Filename: "päper \"1\".html", MediaType: "text/html", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	conflict := func(name, from, to string, size int64, sum string) {
		c.Helper()
		if _, err := c.store.Pin(ctx, from, to, size, sum); !errors.Is(err, domain.ErrStateConflict) {
			c.Errorf("%s was pinned: %v", name, err)
		}
		if _, err := c.store.Open(ctx, to, ""); !errors.Is(err, domain.ErrNotFound) {
			c.Errorf("%s left an object: %v", name, err)
		}
	}

	// An upload takes only the bytes, size and type that it was signed for.
	signed, err := c.store.SignUpload(ctx, "uploads/a", f, soon)
	check(c.T, err)
	if !strings.HasPrefix(signed.URL, "https://") {
		c.Fatal(signed.URL)
	}
	conflict("nothing", "uploads/a", "objects/none", f.SizeBytes, f.SHA256)
	other := strings.Repeat("y", len(data))
	for name, try := range map[string]struct {
		body   string
		header map[string]string
	}{
		"a longer file":    {data + "!", signed.Headers},
		"a shorter file":   {data[1:], signed.Headers},
		"other bytes":      {other, signed.Headers},
		"another type":     {data, with(signed.Headers, "content-type", "text/plain")},
		"no checksum":      {data, with(signed.Headers, "x-amz-checksum-sha256", "")},
		"another checksum": {other, with(signed.Headers, "x-amz-checksum-sha256", "AAAA")},
	} {
		if res, _ := c.do("PUT", signed.URL, try.body, try.header); res.StatusCode < 400 || res.StatusCode > 499 {
			c.Errorf("%s: %d", name, res.StatusCode)
		}
	}
	if res, _ := c.do("GET", signed.URL, "", nil); res.StatusCode != http.StatusForbidden {
		c.Errorf("reading with the link of an upload: %d", res.StatusCode)
	}
	if _, err := c.store.Open(ctx, "uploads/a", ""); !errors.Is(err, domain.ErrNotFound) {
		c.Errorf("a refused upload was stored: %v", err)
	}
	if res, body := c.do("PUT", signed.URL, data, signed.Headers); res.StatusCode != http.StatusOK {
		c.Fatalf("the upload: %d %s", res.StatusCode, body)
	}

	// Pinned bytes are those that were promised, and later uploads don't change them.
	conflict("another size", "uploads/a", "objects/size", f.SizeBytes-1, f.SHA256)
	conflict("another checksum", "uploads/a", "objects/sum", f.SizeBytes, strings.Repeat("0", 64))
	version, err := c.store.Pin(ctx, "uploads/a", "objects/a", f.SizeBytes, f.SHA256)
	check(c.T, err)
	_, err = c.store.Put(ctx, "uploads/a", []byte("replaced"))
	check(c.T, err)
	if c.read("uploads/a", "") != "replaced" || c.read("objects/a", version) != data {
		c.Error("the objects have other bytes")
	}
	conflict("a replaced upload", "uploads/a", "objects/b", f.SizeBytes, f.SHA256)

	// A download is never a page, nor kept by a cache.
	f.ObjectKey, f.ObjectVersion = "objects/a", version
	link, err := c.store.SignDownload(ctx, f, soon)
	check(c.T, err)
	res, body := c.do("GET", link, "", nil)
	if res.StatusCode != http.StatusOK || body != data {
		c.Errorf("the download: %d, %d bytes", res.StatusCode, len(body))
	}
	for name, want := range map[string]string{"Content-Type": "application/octet-stream", "Cache-Control": "private, no-store",
		"Content-Disposition": domain.Disposition(f.Filename), "Content-Length": strconv.Itoa(len(data))} {
		if got := res.Header.Get(name); got != want {
			c.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	safe := f
	safe.MediaType = "image/png"
	png, err := c.store.SignDownload(ctx, safe, soon)
	check(c.T, err)
	if res, _ := c.do("GET", png, "", nil); res.Header.Get("Content-Type") != "image/png" {
		c.Errorf("a safe type became %q", res.Header.Get("Content-Type"))
	}

	// Nobody changes a link, or uses it for something else or for longer.
	for name, l := range map[string]string{
		"type":        changed(c.T, link, "text/html", "response-content-type", "type"),
		"disposition": changed(c.T, link, "inline", "response-content-disposition", "disposition"),
		"lifetime":    changed(c.T, link, "4000000000", "X-Amz-Expires", "expires"),
		"signature":   changed(c.T, link, strings.Repeat("0", 64), "X-Amz-Signature", "signature"),
	} {
		if res, _ := c.do("GET", l, "", nil); res.StatusCode != http.StatusForbidden {
			c.Errorf("a link with another %s: %d", name, res.StatusCode)
		}
	}
	if res, _ := c.do("PUT", link, data, signed.Headers); res.StatusCode != http.StatusForbidden {
		c.Errorf("writing with the link of a download: %d", res.StatusCode)
	}
	if c.read("objects/a", version) != data {
		c.Error("the object changed")
	}

	for range 2 { // also when it is gone
		check(c.T, c.store.Delete(ctx, "objects/a", version))
	}
	if _, err := c.store.Open(ctx, "objects/a", version); !errors.Is(err, domain.ErrNotFound) {
		c.Errorf("a deleted object: %v", err)
	}
	if res, _ := c.do("GET", link, "", nil); res.StatusCode != http.StatusNotFound {
		c.Errorf("the link of a deleted object: %d", res.StatusCode)
	}
}
