// SPDX-License-Identifier: Apache-2.0

// Package policydoc reads and writes the policy as HuJSON: JSON with comments
// and trailing commas. Its keys are those of workfort.policy.v1.Policy.
package policydoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tailscale/hujson"

	"github.com/Work-Fort/Uplink/internal/domain"
)

type group struct {
	Name    string   `json:"name"`
	Members []string `json:"members"`
}

type grant struct {
	Permission string            `json:"permission"`
	Scope      map[string]string `json:"scope,omitempty"`
}

type assignment struct {
	ID          string            `json:"id,omitempty"`
	Bundle      string            `json:"bundle"`
	Principals  []string          `json:"principals"`
	Scope       map[string]string `json:"scope,omitempty"`
	Description string            `json:"description,omitempty"`
}

type rule struct {
	ID          string   `json:"id,omitempty"`
	Principals  []string `json:"principals"`
	Grants      []grant  `json:"grants"`
	Description string   `json:"description,omitempty"`
}

type test struct {
	Name      string            `json:"name,omitempty"`
	Principal string            `json:"principal"`
	Resource  map[string]string `json:"resource,omitempty"`
	Allow     []string          `json:"allow,omitempty"`
	Deny      []string          `json:"deny,omitempty"`
}

// The keys that the structured form has. The document may have others.
const (
	keyGroups      = "groups"
	keyAssignments = "bundle_assignments"
	keyRules       = "rules"
	keyTests       = "tests"
)

// Codec implements domain.PolicyCodec.
type Codec struct{}

var _ domain.PolicyCodec = Codec{}

var position = regexp.MustCompile(`line (\d+), column (\d+)`)

func unreadable(err error) error {
	out := &domain.DocumentError{Reason: err.Error()}
	if m := position.FindStringSubmatch(out.Reason); m != nil {
		out.Line, _ = strconv.Atoi(m[1])
		out.Column, _ = strconv.Atoi(m[2])
	}
	return out
}

// Decode implements domain.PolicyCodec. Unknown keys inside of a group, rule,
// assignment or test are refused: they could be a mistyped scope.
func (Codec) Decode(source string) (p domain.Policy, err error) {
	v, err := hujson.Parse([]byte(source))
	if err != nil {
		return p, unreadable(err)
	}
	top, ok := v.Value.(*hujson.Object)
	if !ok {
		return p, &domain.DocumentError{Reason: "the document must be an object"}
	}
	seen := map[string]bool{}
	for _, m := range top.Members {
		name := m.Name.Value.(hujson.Literal).String()
		if seen[name] {
			return p, &domain.DocumentError{Reason: fmt.Sprintf("%q is there twice", name)}
		}
		seen[name] = true
		value := m.Value.Clone()
		if err := uniqueKeys(value); err != nil {
			return p, &domain.DocumentError{Reason: name + ": " + err.Error()}
		}
		value.Standardize()
		var err error
		switch raw := value.Pack(); name {
		case keyGroups:
			p.Groups, err = list(raw, func(g group) domain.Group { return domain.Group(g) })
		case keyAssignments:
			p.Assignments, err = list(raw, func(a assignment) domain.BundleAssignment { return domain.BundleAssignment(a) })
		case keyRules:
			p.Rules, err = list(raw, func(r rule) domain.Rule {
				out := domain.Rule{ID: r.ID, Principals: r.Principals, Description: r.Description}
				for _, g := range r.Grants {
					out.Grants = append(out.Grants, domain.Grant(g))
				}
				return out
			})
		case keyTests:
			p.Tests, err = list(raw, func(t test) domain.AssertionTest { return domain.AssertionTest(t) })
		}
		if err != nil {
			return p, &domain.DocumentError{Reason: name + ": " + err.Error()}
		}
	}
	return p, nil
}

// uniqueKeys refuses keys that are there twice, of which decoding would take the last.
func uniqueKeys(v hujson.Value) error {
	switch v := v.Value.(type) {
	case *hujson.Object:
		seen := map[string]bool{}
		for _, m := range v.Members {
			name := m.Name.Value.(hujson.Literal).String()
			if seen[name] {
				return fmt.Errorf("%q is there twice", name)
			}
			seen[name] = true
			if err := uniqueKeys(m.Value); err != nil {
				return err
			}
		}
	case *hujson.Array:
		for _, e := range v.Elements {
			if err := uniqueKeys(e); err != nil {
				return err
			}
		}
	}
	return nil
}

func list[T, D any](raw []byte, to func(T) D) (out []D, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var in []T
	if err := dec.Decode(&in); err != nil {
		return nil, errors.New(strings.TrimPrefix(err.Error(), "json: "))
	}
	for _, v := range in {
		out = append(out, to(v))
	}
	return out, nil
}

// Encode implements domain.PolicyCodec. A group with the same name and a rule
// with the same ID keep their comments; so does every key that isn't of the
// structured form.
func (Codec) Encode(before string, p domain.Policy) (string, int, error) {
	if strings.TrimSpace(before) == "" {
		before = "{}"
	}
	doc, err := hujson.Parse([]byte(before))
	if err != nil {
		return "", 0, unreadable(err)
	}
	top, ok := doc.Value.(*hujson.Object)
	if !ok {
		return "", 0, &domain.DocumentError{Reason: "the document must be an object"}
	}
	had := comments(doc)

	groups, assignments, rules, tests := []group{}, []assignment{}, []rule{}, []test{}
	for _, g := range p.Groups {
		groups = append(groups, group(g))
	}
	for _, a := range p.Assignments {
		assignments = append(assignments, assignment(a))
	}
	for _, r := range p.Rules {
		out := rule{ID: r.ID, Principals: r.Principals, Grants: []grant{}, Description: r.Description}
		for _, g := range r.Grants {
			out.Grants = append(out.Grants, grant(g))
		}
		rules = append(rules, out)
	}
	for _, t := range p.Tests {
		tests = append(tests, test(t))
	}
	for _, part := range []struct {
		key, id string // id names the member that says which entry it is
		value   any
		n       int
	}{{keyGroups, "name", groups, len(groups)}, {keyAssignments, "", assignments, len(assignments)}, {keyRules, "id", rules, len(rules)}, {keyTests, "", tests, len(tests)}} {
		if err := setList(top, part.key, part.id, part.value, part.n); err != nil {
			return "", 0, err
		}
	}
	doc.Format()
	return string(doc.Pack()), max(had-comments(doc), 0), nil
}

func setList(top *hujson.Object, key, id string, value any, n int) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	next, err := hujson.Parse(raw)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(top.Members, func(m hujson.ObjectMember) bool { return m.Name.Value.(hujson.Literal).String() == key })
	if at < 0 {
		if n > 0 {
			top.Members = append(top.Members, hujson.ObjectMember{Name: hujson.Value{Value: hujson.String(key)}, Value: next})
		}
		return nil
	}
	old, ok := top.Members[at].Value.Value.(*hujson.Array)
	list := next.Value.(*hujson.Array)
	if ok && id != "" {
		kept := map[string]hujson.Value{}
		for _, e := range old.Elements {
			if name := memberText(e, id); name != "" {
				kept[name] = e
			}
		}
		for i, e := range list.Elements {
			if before, ok := kept[memberText(e, id)]; ok {
				list.Elements[i] = withComments(before, e)
			}
		}
	}
	if ok {
		list.AfterExtra = old.AfterExtra
	}
	next.BeforeExtra, next.AfterExtra = top.Members[at].Value.BeforeExtra, top.Members[at].Value.AfterExtra
	top.Members[at].Value = next
	return nil
}

func memberText(v hujson.Value, name string) string {
	if o, ok := v.Value.(*hujson.Object); ok {
		for _, m := range o.Members {
			if m.Name.Value.(hujson.Literal).String() == name {
				if text, ok := m.Value.Value.(hujson.Literal); ok {
					return text.String()
				}
			}
		}
	}
	return ""
}

// withComments returns next with the comments of before. An entry that says the
// same stays as it was written; otherwise its comments go to where they fit, and
// those from within what changed to the top of the entry.
func withComments(before, next hujson.Value) hujson.Value {
	if same(before, next) {
		return before
	}
	old, new := before.Value.(*hujson.Object), next.Value.(*hujson.Object)
	next.BeforeExtra, next.AfterExtra = before.BeforeExtra, before.AfterExtra
	new.AfterExtra = old.AfterExtra
	for _, was := range old.Members {
		name := was.Name.Value.(hujson.Literal).String()
		i := slices.IndexFunc(new.Members, func(m hujson.ObjectMember) bool { return m.Name.Value.(hujson.Literal).String() == name })
		if i >= 0 && same(was.Value, new.Members[i].Value) {
			new.Members[i] = was
			continue
		}
		var loose hujson.Extra
		each(was.Name, func(e *hujson.Extra) { loose = append(loose, onlyComments(*e)...) })
		each(was.Value, func(e *hujson.Extra) { loose = append(loose, onlyComments(*e)...) })
		if i >= 0 {
			new.Members[i].Name.BeforeExtra = loose
		} else {
			next.BeforeExtra = append(slices.Clone(next.BeforeExtra), loose...)
		}
	}
	return next
}

func onlyComments(e hujson.Extra) hujson.Extra {
	if len(bytes.TrimSpace(e)) == 0 {
		return nil
	}
	return append(slices.Clone(e), '\n')
}

func same(a, b hujson.Value) bool {
	plain := func(v hujson.Value) string {
		v = v.Clone()
		v.Standardize()
		var parsed any
		if json.Unmarshal(v.Pack(), &parsed) != nil {
			return ""
		}
		raw, _ := json.Marshal(parsed) // was parsed from JSON
		return string(raw)
	}
	text := plain(a)
	return text != "" && text == plain(b)
}

// each calls fn for every place where comments can be.
func each(v hujson.Value, fn func(*hujson.Extra)) {
	fn(&v.BeforeExtra)
	switch x := v.Value.(type) {
	case *hujson.Object:
		for _, m := range x.Members {
			each(m.Name, fn)
			each(m.Value, fn)
		}
		fn(&x.AfterExtra)
	case *hujson.Array:
		for _, e := range x.Elements {
			each(e, fn)
		}
		fn(&x.AfterExtra)
	}
	fn(&v.AfterExtra)
}

func comments(v hujson.Value) (n int) {
	each(v, func(e *hujson.Extra) {
		rest := []byte(*e)
		for {
			start := bytes.IndexByte(rest, '/')
			if start < 0 {
				return
			}
			end := []byte("\n")
			if bytes.HasPrefix(rest[start:], []byte("/*")) {
				end = []byte("*/")
			}
			n++
			stop := bytes.Index(rest[start+2:], end)
			if stop < 0 {
				return
			}
			rest = rest[start+2+stop+len(end):]
		}
	})
	return n
}
