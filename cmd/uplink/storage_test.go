// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Uplink/internal/config"
)

// An Uplink that keeps its files itself serves them behind somebody's HTTPS.
func TestOwnStorage(t *testing.T) {
	for _, backend := range []string{config.StorageFS, config.StorageDB} {
		t.Run(backend, func(t *testing.T) {
			each(t, func(d *daemon) {
				d.stop()
				front := httptest.NewTLSServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
					r.SetURL(&url.URL{Scheme: "http", Host: d.cfg.Addr})
				}})
				d.Cleanup(front.Close)
				d.cfg.Storage = config.Storage{Backend: backend, PublicURL: front.URL}
				dir := filepath.Join(d.TempDir(), "files")
				if backend == config.StorageFS {
					d.cfg.Storage.Dir = dir
				}
				d.start()
				box, _, sender := d.writable()
				draft := d.as("writer", "201", "POST", box+"/drafts", obj{"sender_identity_id": sender})
				// The file is larger than any other request may be.
				data := strings.Repeat("synthetic file\n", int(d.cfg.MaxBodyBytes)/8)
				file, _ := d.attach(front, "writer", box+"/drafts/"+draft["id"].(string), "1", data)
				link := d.as("writer", "200", "POST", file+"/download-link", nil)["url"].(string)

				// Links outlive a restart.
				d.stop()
				d.start()
				res, err := front.Client().Get(link)
				must(d.T, err)
				body, err := io.ReadAll(res.Body)
				must(d.T, err)
				must(d.T, res.Body.Close())
				if res.StatusCode != http.StatusOK || string(body) != data || res.Header.Get("Cache-Control") != "private, no-store" {
					d.Errorf("after a restart: %d, %d bytes, %v", res.StatusCode, len(body), res.Header)
				}
				if res, err := d.request("PUT", "/v1/files", "", []byte("x")); err != nil || res.code != http.StatusForbidden {
					d.Errorf("without a signature: %d, %v", res.code, err)
				}
				if _, err := os.Stat(dir); (err == nil) != (backend == config.StorageFS) {
					d.Errorf("the directory for files: %v", err)
				}
			})
		})
	}
}
