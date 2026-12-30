// SPDX-License-Identifier: Apache-2.0

package app

import (
	"slices"
	"testing"

	"github.com/Work-Fort/Uplink/internal/domain"
)

func TestPolicyIssues(t *testing.T) {
	rule := func(principal, permission string, scope map[string]string) domain.Policy {
		return domain.Policy{Rules: []domain.Rule{{ID: "r", Principals: []string{principal}, Grants: []domain.Grant{{Permission: permission, Scope: scope}}}}}
	}
	mailbox := func(v string) map[string]string { return map[string]string{"mailbox": v} }
	bundles := &domain.Bundles{Bundles: []domain.Bundle{{Name: "readers", Grants: []domain.Grant{{Permission: "uplink:mailbox:read"}}},
		{Name: "admins", Privileged: true, Grants: []domain.Grant{{Permission: "uplink:provider:manage"}}}}}
	assigned := func(bundle string, scope map[string]string) domain.Policy {
		return domain.Policy{Assignments: []domain.BundleAssignment{{Bundle: bundle, Principals: []string{"team:mail"}, Scope: scope}}}
	}
	for name, c := range map[string]struct {
		policy domain.Policy
		want   string // "" when there is no issue
	}{
		"exact mailbox":            {rule("user:a", domain.PermMailboxRead, mailbox("mbx_1")), ""},
		"no scope":                 {rule("team:mail", domain.PermPolicyRead, nil), ""},
		"star scope":               {rule("user:a", domain.PermMailboxRead, mailbox("*")), "invalid_pattern"},
		"prefix scope":             {rule("user:a", domain.PermMailboxRead, mailbox("mbx_*")), "invalid_pattern"},
		"list scope":               {rule("user:a", domain.PermMailboxRead, mailbox("mbx_1,mbx_2")), "invalid_pattern"},
		"empty scope":              {rule("user:a", domain.PermMailboxRead, mailbox("")), "invalid_pattern"},
		"another key":              {rule("user:a", domain.PermMailboxRead, map[string]string{"domain": "x"}), "unknown_scope_key"},
		"scope of a global one":    {rule("user:a", domain.PermProviderManage, mailbox("mbx_1")), "privileged_scoped"},
		"unknown permission":       {rule("user:a", "uplink:mailbox:delete", nil), "unknown_permission"},
		"bare name":                {rule("alice", domain.PermPolicyRead, nil), "invalid_principal"},
		"unknown group":            {rule("group:none", domain.PermPolicyRead, nil), "unknown_group"},
		"sensitive for everything": {rule("user:a", domain.PermMailboxReadSens, nil), "scope_required"},
		"bundle":                   {assigned("readers", mailbox("mbx_1")), ""},
		"bundle everywhere":        {assigned("readers", mailbox("*")), "invalid_pattern"},
		"unknown bundle":           {assigned("none", nil), "unknown_bundle"},
		"scoped privileged bundle": {assigned("admins", mailbox("mbx_1")), "privileged_scoped"},
	} {
		var codes []string
		for _, i := range issuesOf(c.policy, bundles) {
			codes = append(codes, i.Code)
		}
		if c.want == "" && len(codes) > 0 || c.want != "" && !slices.Contains(codes, c.want) {
			t.Errorf("%s: %v", name, codes)
		}
	}
}
