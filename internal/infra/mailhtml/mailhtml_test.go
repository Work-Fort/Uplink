// SPDX-License-Identifier: Apache-2.0

package mailhtml

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Work-Fort/Uplink/internal/domain"
)

func TestReadHTML(t *testing.T) {
	for source, want := range map[string]string{
		`<p>Hello <b>you</b></p><p>Bye</p>`:                                              "Hello you\n\nBye",
		`a<script>alert(1)</script><style>p{}</style><title>t</title>b`:                  "ab",
		`<a href="https://example.org/a">link</a> <a href="javascript:alert(1)">bad</a>`: "link (https://example.org/a) bad",
		`<img src="https://tracker.example/x.png" onerror="x()">text`:                    "text",
		`&lt;script&gt;`: "<script>",
		``:               "",
	} {
		text, blocks := (Reader{}).ReadHTML(source)
		if strings.Join(strings.Fields(text), " ") != strings.Join(strings.Fields(want), " ") {
			t.Errorf("%s: %q, want %q", source, text, want)
		}
		if err := domain.CheckBlocks(blocks); err != nil {
			t.Errorf("%s: %v", source, err)
		}
		raw, _ := json.Marshal(blocks)
		for _, bad := range []string{"javascript", "tracker", "alert", "onerror"} {
			if strings.Contains(string(raw), bad) {
				t.Errorf("%s: %s", source, raw)
			}
		}
	}
	_, blocks := (Reader{}).ReadHTML(`<a href="https://example.org/a">link</a><ol><li>one<li>two</ol><blockquote>old</blockquote>`)
	raw, _ := json.Marshal(blocks)
	if len(blocks) != 3 || !strings.Contains(string(raw), "https://example.org/a") || blocks[1].List == nil || !blocks[1].List.Ordered || len(blocks[1].List.Items) != 2 || blocks[2].Quote == nil {
		t.Errorf("%s", raw)
	}
}

func TestHostileHTML(t *testing.T) {
	for name, source := range map[string]string{
		"deep quotes": strings.Repeat("<blockquote>", 400) + "deep",
		"deep lists":  strings.Repeat("<ul><li>", 400) + "<script>alert(1)</script>deep",
		"many blocks": strings.Repeat("<p>deep</p>", 30000),
		"deep spans":  strings.Repeat("<b><i>", 400) + "deep",
	} {
		text, blocks := (Reader{}).ReadHTML(source)
		if err := domain.CheckBlocks(blocks); err != nil || !strings.Contains(text, "deep") || strings.Contains(text, "alert") {
			t.Errorf("%s: %v, %d bytes of text", name, err, len(text))
		}
	}
}

func FuzzReadHTML(f *testing.F) {
	f.Add(`<table><tr><td>a<td><a href=//x>b</a></table><ul><p>x</ul>`)
	f.Fuzz(func(t *testing.T, source string) {
		if _, blocks := (Reader{}).ReadHTML(source); domain.CheckBlocks(blocks) != nil {
			t.Errorf("the blocks of %q break the rules", source)
		}
	})
}
