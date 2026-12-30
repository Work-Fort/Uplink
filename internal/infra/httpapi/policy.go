// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"net/http"
	"strconv"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
)

func (s *server) policyRoutes() {
	p := s.Policy
	s.handle("GET "+policyBase+"/capabilities", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		return answer{http.StatusOK, capabilities()}, p.Capabilities(r.Context(), by)
	})
	s.handle("GET "+policyBase, func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		current, replace, err := p.Current(r.Context(), by)
		return answer{http.StatusOK, &policyv1.GetPolicyResponse{Snapshot: toSnapshot(current), CanReplace: replace}}, err
	})
	s.handle("PUT "+policyBase, func(r *http.Request, by domain.Caller) (answer, error) {
		var m policyv1.ReplacePolicyRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		d, err := draft(m.Draft)
		if err != nil {
			return answer{}, err
		}
		if d == nil {
			return answer{}, domain.Invalid("draft", "it is required")
		}
		saved, report, err := p.Replace(r.Context(), by, *d, m.BaseRevision, m.Note)
		out := &policyv1.ReplacePolicyResponse{Report: toReport(report)}
		if !report.Valid() {
			return answer{http.StatusUnprocessableEntity, out}, err
		}
		out.Saved, out.Revision = true, toRevision(saved)
		return answer{http.StatusOK, out}, err
	})
	s.handle("POST "+policyBase+"/validate", func(r *http.Request, by domain.Caller) (answer, error) {
		var m policyv1.ValidatePolicyRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		d, err := draft(m.Draft)
		if err != nil {
			return answer{}, err
		}
		if d == nil {
			return answer{}, domain.Invalid("draft", "it is required")
		}
		report, err := p.Validate(r.Context(), by, *d)
		return answer{http.StatusOK, &policyv1.ValidatePolicyResponse{Report: toReport(report)}}, err
	})
	s.handle("POST "+policyBase+"/eval", func(r *http.Request, by domain.Caller) (answer, error) {
		var m policyv1.EvalPolicyRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		d, err := draft(m.Draft)
		if err != nil {
			return answer{}, err
		}
		e, err := p.Eval(r.Context(), by, app.EvalRequest{Principal: m.GetPrincipal(), Permission: m.Permission, Resource: m.Resource, Draft: d,
			Limit: m.GetLimit(), PageToken: m.GetPageToken(), Query: m.GetPrincipalQuery(), Anywhere: m.Anywhere})
		if err != nil {
			return answer{}, err
		}
		out := &policyv1.EvalPolicyResponse{Permission: m.Permission, Resource: m.Resource}
		if e.Revision > 0 {
			out.Revision = &e.Revision
		}
		if e.NextToken != "" {
			out.NextPageToken = &e.NextToken
		}
		if e.Total != nil {
			out.Total = proto.Uint32(uint32(*e.Total)) //nolint:gosec // a count
		}
		for _, d := range e.Decisions {
			out.Decisions = append(out.Decisions, &policyv1.EvalDecision{Principal: d.Principal, Permission: d.Permission, Allowed: d.Allowed,
				Sources: toSources(d.Sources), DeniedReason: d.DeniedReason})
		}
		return ok(out)
	})
	s.handle("GET "+policyBase+"/revisions", func(r *http.Request, by domain.Caller) (answer, error) {
		var q policyv1.ListPolicyRevisionsRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := p.Revisions(r.Context(), by, q.GetBefore(), q.GetLimit())
		out := &policyv1.ListPolicyRevisionsResponse{}
		for _, v := range found {
			out.Revisions = append(out.Revisions, toRevision(v))
		}
		if next > 0 {
			out.NextBefore = &next
		}
		return answer{http.StatusOK, out}, err
	})
	s.handle("GET "+policyBase+"/revisions/{revision}", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		n, err := strconv.ParseInt(r.PathValue("revision"), 10, 64)
		if err != nil {
			return answer{}, domain.Invalid("revision", "it must be a number")
		}
		found, err := p.Revision(r.Context(), by, n)
		return answer{http.StatusOK, &policyv1.GetPolicyRevisionResponse{Snapshot: toSnapshot(found)}}, err
	})
	s.handle("POST "+policyBase+"/rollback", func(r *http.Request, by domain.Caller) (answer, error) {
		var m policyv1.RollbackPolicyRequest
		if err := readBody(r, &m); err != nil {
			return answer{}, err
		}
		if m.Revision < 1 {
			return answer{}, domain.Invalid("revision", "it is required")
		}
		saved, report, err := p.Rollback(r.Context(), by, m.Revision, m.BaseRevision, m.Note)
		out := &policyv1.RollbackPolicyResponse{Report: toReport(report)}
		if !report.Valid() {
			return answer{http.StatusUnprocessableEntity, out}, err
		}
		out.Saved, out.Revision = true, toRevision(saved)
		return answer{http.StatusOK, out}, err
	})
}

func capabilities() *policyv1.ListCapabilitiesResponse {
	out := &policyv1.ListCapabilitiesResponse{Service: domain.ServiceName, BundlesSupported: proto.Bool(true),
		ScopeKeys: []*policyv1.ScopeKey{{Key: domain.ScopeMailbox, Label: domain.ScopeMailboxLabel, Description: domain.ScopeMailboxDescription, ValueSyntax: "exact"}}}
	for _, c := range domain.Capabilities {
		one := &policyv1.Capability{Name: c.Name, Label: c.Label, Description: c.Description, Category: c.Category, Privileged: c.Privileged, ExplicitOnly: c.ExplicitOnly}
		if c.ByMailbox {
			one.ScopeKeys = []string{domain.ScopeMailbox}
		}
		out.Capabilities = append(out.Capabilities, one)
	}
	return out
}

// draft returns nil when there is none.
func draft(d *policyv1.PolicyDraft) (*app.Draft, error) {
	switch source := d.GetSource().(type) {
	case *policyv1.PolicyDraft_Hujson:
		return &app.Draft{HuJSON: source.Hujson}, nil
	case *policyv1.PolicyDraft_Policy:
		p := fromPolicy(source.Policy)
		return &app.Draft{Structured: &p}, nil
	}
	if d != nil {
		return nil, domain.Invalid("draft", "it needs a policy or hujson")
	}
	return nil, nil
}

func fromPolicy(m *policyv1.Policy) (p domain.Policy) {
	for _, g := range m.GetGroups() {
		p.Groups = append(p.Groups, domain.Group{Name: g.Name, Members: g.Members})
	}
	for _, a := range m.GetBundleAssignments() {
		p.Assignments = append(p.Assignments, domain.BundleAssignment{ID: a.Id, Bundle: a.Bundle, Principals: a.Principals, Scope: a.Scope, Description: a.Description})
	}
	for _, r := range m.GetRules() {
		rule := domain.Rule{ID: r.Id, Principals: r.Principals, Description: r.Description}
		for _, g := range r.Grants {
			rule.Grants = append(rule.Grants, domain.Grant{Permission: g.Permission, Scope: g.Scope})
		}
		p.Rules = append(p.Rules, rule)
	}
	for _, t := range m.GetTests() {
		p.Tests = append(p.Tests, domain.AssertionTest{Name: t.Name, Principal: t.Principal, Resource: t.Resource, Allow: t.Allow, Deny: t.Deny})
	}
	return p
}

func toGrant(g domain.Grant) *policyv1.Grant {
	return &policyv1.Grant{Permission: g.Permission, Scope: g.Scope}
}

func toPolicy(p domain.Policy) *policyv1.Policy {
	m := &policyv1.Policy{}
	for _, g := range p.Groups {
		m.Groups = append(m.Groups, &policyv1.Group{Name: g.Name, Members: g.Members})
	}
	for _, a := range p.Assignments {
		m.BundleAssignments = append(m.BundleAssignments, &policyv1.BundleAssignment{Id: a.ID, Bundle: a.Bundle, Principals: a.Principals, Scope: a.Scope, Description: a.Description})
	}
	for _, r := range p.Rules {
		rule := &policyv1.Rule{Id: r.ID, Principals: r.Principals, Description: r.Description}
		for _, g := range r.Grants {
			rule.Grants = append(rule.Grants, toGrant(g))
		}
		m.Rules = append(m.Rules, rule)
	}
	for _, t := range p.Tests {
		m.Tests = append(m.Tests, &policyv1.AssertionTest{Name: t.Name, Principal: t.Principal, Resource: t.Resource, Allow: t.Allow, Deny: t.Deny})
	}
	return m
}

func toRevision(r domain.PolicyRevision) *policyv1.PolicyRevision {
	return &policyv1.PolicyRevision{Revision: r.Revision, Sha256: r.SHA256, CreatedBy: r.CreatedBy, Note: r.Note, CreatedAt: stamp(r.CreatedAt), RolledBackFrom: r.RolledBackFrom}
}

func toSnapshot(s app.Snapshot) *policyv1.PolicySnapshot {
	return &policyv1.PolicySnapshot{Revision: toRevision(s.PolicyRevision), Policy: toPolicy(s.Policy), Hujson: s.HuJSON}
}

func toSources(in []domain.GrantSource) (out []*policyv1.GrantSource) {
	for _, s := range in {
		out = append(out, &policyv1.GrantSource{Kind: s.Kind, Rule: s.Rule, Bundle: s.Bundle, BundleAssignment: s.BundleAssignment,
			MatchedPrincipal: s.MatchedPrincipal, Grant: toGrant(s.Grant), AssignmentScope: s.AssignmentScope})
	}
	return out
}

func toReport(r app.Report) *policyv1.ValidationReport {
	out := &policyv1.ValidationReport{Valid: r.Valid(), CommentsDropped: uint32(r.Dropped)} //nolint:gosec // a count
	for _, i := range r.Issues {
		issue := &policyv1.ValidationIssue{Severity: "error", Code: i.Code, Path: i.Path, Message: i.Message}
		if i.Warning {
			issue.Severity = "warning"
		}
		if i.Line > 0 {
			issue.Line, issue.Column = proto.Uint32(uint32(i.Line)), proto.Uint32(uint32(i.Column)) //nolint:gosec // positions
		}
		out.Issues = append(out.Issues, issue)
	}
	for _, t := range r.Tests {
		out.Tests = append(out.Tests, &policyv1.AssertionResult{TestIndex: uint32(t.Index), TestName: t.Test.Name, Principal: t.Test.Principal, //nolint:gosec // an index
			Resource: t.Test.Resource, Permission: t.Permission, WantAllowed: t.WantAllowed, Allowed: t.Allowed, Passed: t.Allowed == t.WantAllowed, Sources: toSources(t.Sources)})
	}
	return out
}
