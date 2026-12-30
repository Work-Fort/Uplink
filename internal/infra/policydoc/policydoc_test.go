// SPDX-License-Identifier: Apache-2.0

package policydoc

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const document = `// Who may do what.
{
	// ours
	"x_owner": "ops",
	"groups": [
		// the mail people
		{"name": "mail", "members": ["user:sub_a"]},
	],
	"rules": [
		// they read
		{"id": "r1", "principals": ["group:mail"], "grants": [{"permission": "uplink:mailbox:read", "scope": {"mailbox": "mbx_1"}}]},
		{"id": "r2", "principals": ["user:sub_b"], "grants": [{"permission": "uplink:policy:read"}]}, // goes
	],
}
`

func TestEncodeKeepsWhatItDoesNotKnow(t *testing.T) {
	p, err := Codec{}.Decode(document)
	if err != nil || len(p.Rules) != 2 || p.Rules[0].Grants[0].Scope["mailbox"] != "mbx_1" {
		t.Fatalf("%+v, %v", p, err)
	}
	p.Rules = p.Rules[:1]
	p.Groups[0].Members = append(p.Groups[0].Members, "user:sub_c")
	text, _, err := Codec{}.Encode(document, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"// Who may do what.", "// ours", `"x_owner": "ops"`, "// the mail people", "// they read"} {
		if !strings.Contains(text, want) {
			t.Errorf("%s is gone:\n%s", want, text)
		}
	}
	if again, err := (Codec{}).Decode(text); err != nil || !reflect.DeepEqual(again, p) {
		t.Errorf("%+v, %v", again, err)
	}
}

func TestDecodeRefuses(t *testing.T) {
	for name, text := range map[string]string{
		"syntax":          "{\n  \"rules\": [}",
		"list":            `[]`,
		"key twice":       `{"rules": [], "rules": []}`,
		"scope twice":     `{"rules": [{"scope": 1, "scope": 2}]}`,
		"mistyped scope":  `{"rules": [{"principals": ["*"], "grants": [{"permission": "x", "scoped": {}}]}]}`,
		"unknown in rule": `{"rules": [{"principals": ["*"], "grant": []}]}`,
		"wrong type":      `{"groups": {}}`,
	} {
		var bad *domain.DocumentError
		if _, err := (Codec{}).Decode(text); !errors.As(err, &bad) {
			t.Errorf("%s: %v", name, err)
		} else if name == "syntax" && bad.Line != 2 {
			t.Errorf("%s: line %d", name, bad.Line)
		}
	}
}
