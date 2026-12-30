// SPDX-License-Identifier: Apache-2.0

//go:build ui

package main

import (
	"encoding/json"
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/Work-Fort/Uplink/web"
)

// TestEmbeddedUI looks at the UI that a release is built with: every file is
// served, and the manifest that the module exports is the one of /ui/health.
func TestEmbeddedUI(t *testing.T) {
	each(t, func(d *daemon) {
		health := func() obj {
			res, err := d.request("GET", "/ui/health", "", nil)
			must(d.T, err)
			var m obj
			must(d.T, json.Unmarshal(res.body, &m))
			if res.code != 200 {
				d.Errorf("/ui/health: %d %s", res.code, res.body)
			}
			return m
		}
		m := health()
		hash, _ := m["ui_hash"].(string)
		if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(hash) || health()["ui_hash"] != hash {
			d.Errorf("ui_hash: %q", hash)
		}
		var scripts strings.Builder
		must(d.T, fs.WalkDir(web.Files(), ".", func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			res, err := d.request("GET", "/ui/"+path, "", nil)
			must(d.T, err)
			want, err := fs.ReadFile(web.Files(), path)
			must(d.T, err)
			// The file server sends index.html as the folder.
			if path != "index.html" && (res.code != 200 || string(res.body) != string(want)) {
				d.Errorf("%s: %d, %d bytes", path, res.code, len(res.body))
			}
			cached := strings.Contains(res.header.Get("Cache-Control"), "immutable")
			if strings.HasPrefix(path, "assets/") != cached {
				d.Errorf("%s: Cache-Control %q", path, res.header.Get("Cache-Control"))
			}
			if strings.HasSuffix(path, ".js") {
				if kind := res.header.Get("Content-Type"); !strings.Contains(kind, "javascript") {
					d.Errorf("%s is %q", path, kind)
				}
				scripts.Write(want)
			}
			return nil
		}))
		for _, name := range []string{"name", "label", "route", "display", "icon"} {
			if value, _ := m[name].(string); value == "" || !regexp.MustCompile(name+":[\"'`]"+regexp.QuoteMeta(value)+"[\"'`]").MatchString(scripts.String()) {
				d.Errorf("the module's manifest has another %s than %q", name, value)
			}
		}
	})
}
