// SPDX-License-Identifier: Apache-2.0

package app

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Work-Fort/Uplink/internal/domain"
)

type issues []Issue

func (l *issues) fail(code, path, format string, args ...any) {
	*l = append(*l, Issue{Code: code, Path: path, Message: path + ": " + fmt.Sprintf(format, args...)})
}

func (l *issues) warn(code, path, format string, args ...any) {
	l.fail(code, path, format, args...)
	(*l)[len(*l)-1].Warning = true
}

// issuesOf checks a policy against the contract. bundles is nil when Hive has
// never answered.
func issuesOf(p domain.Policy, bundles *domain.Bundles) []Issue {
	var l issues
	groups := map[string]bool{}
	for i, g := range p.Groups {
		at := fmt.Sprintf("groups[%d]", i)
		if g.Name == "" || g.Name != strings.TrimSpace(g.Name) {
			l.fail("invalid_group", at+".name", "a group needs a name without spaces around it")
		} else if groups[g.Name] {
			l.fail("duplicate_group", at+".name", "there is another group with this name")
		}
		groups[g.Name] = true
		for j, m := range g.Members {
			if _, ok := domain.ParsePrincipal(m); !ok {
				l.fail("invalid_principal", fmt.Sprintf("%s.members[%d]", at, j), "a member must be user:<subject> or agent:<id>")
			}
		}
	}
	ids := map[string]bool{}
	for i, r := range p.Rules {
		at := fmt.Sprintf("rules[%d]", i)
		if r.ID != "" && ids[r.ID] {
			l.fail("duplicate_rule", at+".id", "there is another rule with this ID")
		}
		ids[r.ID] = true
		l.principals(at, r.Principals, groups)
		if len(r.Grants) == 0 {
			l.fail("empty_grants", at+".grants", "a rule needs a grant")
		}
		for j, g := range r.Grants {
			l.grant(fmt.Sprintf("%s.grants[%d]", at, j), g)
		}
	}
	for i, a := range p.Assignments {
		l.assignment(fmt.Sprintf("bundle_assignments[%d]", i), a, bundles, groups)
	}
	for i, t := range p.Tests {
		l.test(fmt.Sprintf("tests[%d]", i), t)
	}
	return l
}

func (l *issues) principals(at string, names []string, groups map[string]bool) {
	if len(names) == 0 {
		l.fail("empty_principals", at+".principals", "it needs a principal")
	}
	for i, name := range names {
		path := fmt.Sprintf("%s.principals[%d]", at, i)
		_, one := domain.ParsePrincipal(name)
		group, isGroup := strings.CutPrefix(name, "group:")
		team, isTeam := strings.CutPrefix(name, "team:")
		switch {
		case one, name == "*":
		case isGroup && !groups[group]:
			l.fail("unknown_group", path, "there is no such group")
		case isGroup, isTeam && team != "" && team == strings.TrimSpace(team) && !strings.Contains(team, "*"):
		default:
			// A bare name would match nobody.
			l.fail("invalid_principal", path, "it must be user:<subject>, agent:<id>, group:<name>, team:<slug> or *")
		}
	}
}

// reached are the capabilities that a permission name or pattern gives.
func reached(name string) (out []domain.Capability) {
	parts := strings.Split(name, ":")
	if len(parts) != 3 {
		return nil
	}
	for _, c := range domain.Capabilities {
		want := strings.Split(c.Name, ":")
		wild := parts[0] == "*" || parts[1] == "*"
		if c.Name == name || wild && !c.ExplicitOnly && parts[2] == want[2] && (parts[0] == "*" || parts[0] == want[0]) &&
			(parts[1] == want[1] || parts[1] == "*" && !c.Privileged) {
			out = append(out, c)
		}
	}
	return out
}

// scope checks keys and values, and returns whether they are fine.
func (l *issues) scope(at string, scope map[string]string) bool {
	fine := true
	for key, value := range scope {
		if key != domain.ScopeMailbox {
			l.fail("unknown_scope_key", at, "the only scope key is mailbox")
			fine = false
		} else if value == "" || strings.ContainsAny(value, "*?[]{}, \t\r\n\\") {
			l.fail("invalid_pattern", at, "it must be the ID of one mailbox; patterns don't work here")
			fine = false
		}
	}
	return fine
}

func (l *issues) grant(at string, g domain.Grant) {
	if g.Permission == "*" {
		if len(g.Scope) > 0 {
			l.fail("privileged_scoped", at+".scope", "* can't have a scope; name the permissions instead")
		}
		return
	}
	found := reached(g.Permission)
	if len(found) == 0 {
		l.fail("unknown_permission", at+".permission", "Uplink has no such permission")
		return
	}
	named := found[0].Name == g.Permission
	if len(g.Scope) == 0 {
		if named && found[0].ExplicitOnly && found[0].ByMailbox {
			l.warn("scope_required", at+".scope", "this permission works only with the ID of one mailbox, so the grant gives nothing")
		}
		return
	}
	if !l.scope(at+".scope", g.Scope) {
		return
	}
	switch {
	case slices.ContainsFunc(found, func(c domain.Capability) bool { return c.Privileged && (!named || !c.ByMailbox) }):
		l.fail("privileged_scoped", at+".scope", "this permission can't have a scope here")
	case !slices.ContainsFunc(found, func(c domain.Capability) bool { return c.ByMailbox }):
		l.fail("unknown_scope_key", at+".scope", "this permission has no scope")
	}
}

func (l *issues) assignment(at string, a domain.BundleAssignment, bundles *domain.Bundles, groups map[string]bool) {
	l.principals(at, a.Principals, groups)
	l.scope(at+".scope", a.Scope)
	if a.Bundle == "" {
		l.fail("unknown_bundle", at+".bundle", "it needs the name of a bundle")
		return
	}
	if bundles == nil {
		l.warn("bundles_unavailable", at+".bundle", "the bundles aren't known now, so this one can't be checked")
		return
	}
	i := slices.IndexFunc(bundles.Bundles, func(b domain.Bundle) bool { return b.Name == a.Bundle })
	if i < 0 {
		l.fail("unknown_bundle", at+".bundle", "there is no such bundle")
		return
	}
	b := bundles.Bundles[i]
	privileged := b.Privileged || slices.ContainsFunc(b.Grants, func(g domain.Grant) bool {
		return slices.ContainsFunc(reached(g.Permission), func(c domain.Capability) bool { return c.Privileged })
	})
	if privileged && len(a.Scope) > 0 {
		l.fail("privileged_scoped", at+".scope", "a privileged bundle can't have a scope")
	}
}

func (l *issues) test(at string, t domain.AssertionTest) {
	if _, ok := domain.ParsePrincipal(t.Principal); !ok {
		l.fail("invalid_principal", at+".principal", "it must be user:<subject> or agent:<id>")
	}
	l.scope(at+".resource", t.Resource)
	if len(t.Allow)+len(t.Deny) == 0 {
		l.fail("invalid_test", at, "a test needs a permission in allow or deny")
	}
	for key, names := range map[string][]string{"allow": t.Allow, "deny": t.Deny} {
		for i, name := range names {
			if _, ok := domain.CapabilityNamed(name); !ok {
				l.fail("unknown_permission", fmt.Sprintf("%s.%s[%d]", at, key, i), "Uplink has no such permission")
			}
		}
	}
}
