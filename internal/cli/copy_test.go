// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"os"
	"strings"
	"testing"
)

// People read the same words here and in the web UI.
func TestImportHasTheWordsOfTheWebUI(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/copy.ts")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "'"+importNote+"'") {
		t.Errorf("web/src/copy.ts lacks %q", importNote)
	}
}
