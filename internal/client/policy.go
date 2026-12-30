// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"fmt"
	"strconv"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
)

// Findings says in a line each what is wrong with a policy, and what is only odd.
func Findings(r *policyv1.ValidationReport) (out []string) {
	for _, i := range r.GetIssues() {
		at := ""
		if i.Line != nil {
			at = fmt.Sprintf(" (line %d, column %d)", i.GetLine(), i.GetColumn())
		} else if i.Path != "" {
			at = " (" + i.Path + ")"
		}
		out = append(out, i.Severity+at+": "+i.Message)
	}
	for _, t := range r.GetTests() {
		if !t.Passed {
			out = append(out, fmt.Sprintf("failed test %q: %s for %s: allowed is %t, want %t", t.TestName, t.Permission, t.Principal, t.Allowed, t.WantAllowed))
		}
	}
	return out
}

// PolicyCapabilities lists the permissions that a policy can grant.
func (c *Client) PolicyCapabilities(ctx context.Context) (*policyv1.ListCapabilitiesResponse, error) {
	return ask[policyv1.ListCapabilitiesResponse](ctx, c, "GET", nil, nil, "policy", "shared", "capabilities")
}

// Policy returns the policy that applies now.
func (c *Client) Policy(ctx context.Context) (*policyv1.GetPolicyResponse, error) {
	return ask[policyv1.GetPolicyResponse](ctx, c, "GET", nil, nil, "policy", "shared")
}

// ReplacePolicy saves a policy. One that isn't valid is an APIError with a Report.
func (c *Client) ReplacePolicy(ctx context.Context, in *policyv1.ReplacePolicyRequest) (*policyv1.ReplacePolicyResponse, error) {
	return ask[policyv1.ReplacePolicyResponse](ctx, c, "PUT", nil, in, "policy", "shared")
}

// ValidatePolicy checks a policy, and saves nothing.
func (c *Client) ValidatePolicy(ctx context.Context, in *policyv1.ValidatePolicyRequest) (*policyv1.ValidatePolicyResponse, error) {
	return ask[policyv1.ValidatePolicyResponse](ctx, c, "POST", nil, in, "policy", "shared", "validate")
}

// EvalPolicy says who may do something, and why.
func (c *Client) EvalPolicy(ctx context.Context, in *policyv1.EvalPolicyRequest) (*policyv1.EvalPolicyResponse, error) {
	return ask[policyv1.EvalPolicyResponse](ctx, c, "POST", nil, in, "policy", "shared", "eval")
}

// PolicyRevisions lists the revisions, the newest first.
func (c *Client) PolicyRevisions(ctx context.Context, q *policyv1.ListPolicyRevisionsRequest) (*policyv1.ListPolicyRevisionsResponse, error) {
	return ask[policyv1.ListPolicyRevisionsResponse](ctx, c, "GET", q, nil, "policy", "shared", "revisions")
}

// PolicyRevision returns the policy of one revision.
func (c *Client) PolicyRevision(ctx context.Context, revision int64) (*policyv1.GetPolicyRevisionResponse, error) {
	return ask[policyv1.GetPolicyRevisionResponse](ctx, c, "GET", nil, nil, "policy", "shared", "revisions", strconv.FormatInt(revision, 10))
}

// RollbackPolicy saves an earlier revision as a new one, like ReplacePolicy.
func (c *Client) RollbackPolicy(ctx context.Context, in *policyv1.RollbackPolicyRequest) (*policyv1.RollbackPolicyResponse, error) {
	return ask[policyv1.RollbackPolicyResponse](ctx, c, "POST", nil, in, "policy", "shared", "rollback")
}
