// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"testing"
	"testing/fstest"
)

// Scope loads a new UI when the hash changes, so it depends on the files alone.
func TestUIHash(t *testing.T) {
	files := func(more ...string) fstest.MapFS {
		out := fstest.MapFS{"remoteEntry.js": {Data: []byte("a")}, "assets/x.js": {Data: []byte("b")}}
		for i := 0; i < len(more); i += 2 {
			out[more[i]] = &fstest.MapFile{Data: []byte(more[i+1])}
		}
		return out
	}
	hash := uiHash(files())
	if len(hash) != 16 || uiHash(files()) != hash {
		t.Errorf("the same files: %q and %q", hash, uiHash(files()))
	}
	for name, other := range map[string]fstest.MapFS{
		"content": files("assets/x.js", "c"), "a new file": files("assets/y.js", ""), "swapped": files("remoteEntry.js", "b", "assets/x.js", "a"),
	} {
		if uiHash(other) == hash {
			t.Errorf("%s: still %q", name, hash)
		}
	}
}
