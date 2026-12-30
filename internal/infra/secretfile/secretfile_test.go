// SPDX-License-Identifier: Apache-2.0

package secretfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Uplink/internal/domain"
)

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{"mail-main": "synthetic-value\n", "empty": " \n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "other")
	if err := errors.Join(os.WriteFile(outside, []byte("outside"), 0o600), os.Symlink(outside, filepath.Join(dir, "link"))); err != nil {
		t.Fatal(err)
	}
	r := Resolver{Dir: dir}
	got, err := r.Resolve(t.Context(), "mail-main")
	if err != nil || got.Reveal() != "synthetic-value" {
		t.Fatalf("%v, %v", got, err)
	}
	if shown := fmt.Sprintf("%v %+v %#v %s", got, got, got, got); strings.Contains(shown, "synthetic") {
		t.Errorf("printing shows the secret: %s", shown)
	}
	for _, ref := range []string{"none", "empty"} {
		if _, err := r.Resolve(t.Context(), ref); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: %v", ref, err)
		}
	}
	for _, ref := range []string{"link", "../other", "", "a/b"} {
		if got, err := r.Resolve(t.Context(), ref); err == nil {
			t.Errorf("%q gave %q", ref, got.Reveal())
		} else if strings.Contains(err.Error(), dir) {
			t.Errorf("%q: the error has the path", ref)
		}
	}
	if _, err := (Resolver{}).Resolve(t.Context(), "mail-main"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("without a directory: %v", err)
	}
}
