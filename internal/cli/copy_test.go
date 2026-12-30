// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"os"
	"strings"
	"testing"
)

// People agree to the same words here and in the web UI.
func TestConsentHasTheWordsOfTheWebUI(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/copy.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{importScope, importReplaces, importConsent, importNoReaders} {
		if !strings.Contains(string(raw), "'"+s+"'") {
			t.Errorf("web/src/copy.ts lacks %q", s)
		}
	}
}
