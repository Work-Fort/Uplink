// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Uplink/internal/client"
)

func policy(c *connection) *cobra.Command {
	return group("policy", "Manage who may do what in Uplink", policyCapabilities(c), getPolicy(c), setPolicy(c), validatePolicy(c), evalPolicy(c),
		policyRevisions(c), policyRevision(c), rollbackPolicy(c))
}

func policyCapabilities(c *connection) *cobra.Command {
	return asking(c, "capabilities", "List the permissions that a policy can grant", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*policyv1.ListCapabilitiesResponse, error) {
		return api.PolicyCapabilities(cmd.Context())
	}, func(p *page, r *policyv1.ListCapabilitiesResponse) {
		var rows [][]string
		for _, k := range r.Capabilities {
			rows = append(rows, []string{k.Name, k.Label, strings.Join(k.ScopeKeys, ", "), yes(k.Privileged), yes(k.ExplicitOnly)})
		}
		p.table("No permissions.", []string{"PERMISSION", "NAME", "SCOPE", "PRIVILEGED", "EXPLICIT ONLY"}, rows)
	})
}

func (p *page) policyRevision(r *policyv1.PolicyRevision) {
	from := ""
	if r.GetRolledBackFrom() != 0 {
		from = fmt.Sprint(r.GetRolledBackFrom())
	}
	p.facts("Revision", fmt.Sprint(r.GetRevision()), "Created", when(r.GetCreatedAt()), "By", r.GetCreatedBy(), "Note", r.GetNote(), "Rolled back from", from, "SHA-256", r.GetSha256())
}

// snapshot writes a policy, or only its text, which "policy set" takes again.
func (p *page) snapshot(s *policyv1.PolicySnapshot, only bool) {
	if only {
		p.line("%s", strings.TrimRight(Plain(s.GetHujson()), "\n"))
		return
	}
	p.policyRevision(s.GetRevision())
	p.text(s.GetHujson())
}

func getPolicy(c *connection) *cobra.Command {
	var only bool
	cmd := asking(c, "get", "Show the policy", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*policyv1.GetPolicyResponse, error) {
		return api.Policy(cmd.Context())
	}, func(p *page, r *policyv1.GetPolicyResponse) { p.snapshot(r.Snapshot, only) })
	cmd.Flags().BoolVar(&only, "hujson", false, `print only the text of the policy, for "uplink policy set"`)
	return cmd
}

func policyRevision(c *connection) *cobra.Command {
	var only bool
	cmd := asking(c, "revision <revision>", "Show an earlier policy", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*policyv1.GetPolicyRevisionResponse, error) {
		n, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil || n < 1 {
			return nil, errors.New("the revision must be a number of at least 1")
		}
		return api.PolicyRevision(cmd.Context(), n)
	}, func(p *page, r *policyv1.GetPolicyRevisionResponse) { p.snapshot(r.Snapshot, only) })
	cmd.Flags().BoolVar(&only, "hujson", false, `print only the text of the policy, for "uplink policy set"`)
	return cmd
}

func policyFile(cmd *cobra.Command, name string) (*policyv1.PolicyDraft, error) {
	text, err := readInput(cmd, "file", name)
	return &policyv1.PolicyDraft{Source: &policyv1.PolicyDraft_Hujson{Hujson: text}}, err
}

// change are the flags of what saves a policy.
type change struct {
	base int64
	note string
}

func (v *change) addFlags(cmd *cobra.Command) {
	cmd.Flags().Int64Var(&v.base, "base-revision", 0, "the revision that you looked at; Uplink refuses if there is a newer one (default the current one)")
	cmd.Flags().StringVar(&v.note, "note", "", "why, for the list of revisions")
}

func (p *page) saved(r *policyv1.PolicyRevision, report *policyv1.ValidationReport) {
	p.policyRevision(r)
	for _, f := range client.Findings(report) {
		p.line("%s", inLine(f))
	}
}

func setPolicy(c *connection) *cobra.Command {
	var file string
	var v change
	cmd := asking(c, "set", "Replace the policy", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*policyv1.ReplacePolicyResponse, error) {
		draft, err := policyFile(cmd, file)
		if err != nil {
			return nil, err
		}
		return api.ReplacePolicy(cmd.Context(), &policyv1.ReplacePolicyRequest{Draft: draft, BaseRevision: given(cmd, "base-revision", &v.base), Note: v.note})
	}, func(p *page, r *policyv1.ReplacePolicyResponse) { p.saved(r.Revision, r.Report) })
	cmd.Flags().StringVar(&file, "file", "", "file with the policy (HuJSON), or - for the standard input")
	v.addFlags(cmd)
	require(cmd, "file")
	return cmd
}

var errInvalidPolicy = errors.New("the policy is not valid")

func validatePolicy(c *connection) *cobra.Command {
	var file string
	valid := true
	cmd := asking(c, "validate", "Check a policy without saving it", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*policyv1.ValidatePolicyResponse, error) {
		draft, err := policyFile(cmd, file)
		if err != nil {
			return nil, err
		}
		r, err := api.ValidatePolicy(cmd.Context(), &policyv1.ValidatePolicyRequest{Draft: draft})
		valid = err != nil || r.GetReport().GetValid()
		return r, err
	}, func(p *page, r *policyv1.ValidatePolicyResponse) {
		for _, f := range client.Findings(r.Report) {
			p.line("%s", inLine(f))
		}
		if r.GetReport().GetValid() {
			p.line("The policy is valid.")
		}
	})
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if err := run(cmd, args); err != nil || valid {
			return err
		}
		return errInvalidPolicy // after the report, for scripts
	}
	cmd.Flags().StringVar(&file, "file", "", "file with the policy (HuJSON), or - for the standard input")
	require(cmd, "file")
	return cmd
}

// because says why a decision is what it is.
func because(d *policyv1.EvalDecision) string {
	if !d.Allowed {
		return d.DeniedReason
	}
	var out []string
	for _, s := range d.Sources {
		why := s.Kind
		for _, name := range []string{s.Rule, s.Bundle, s.BundleAssignment} {
			if name != "" {
				why += " " + name
			}
		}
		if s.MatchedPrincipal != "" {
			why += " for " + s.MatchedPrincipal
		}
		out = append(out, why)
	}
	return strings.Join(out, "; ")
}

func evalPolicy(c *connection) *cobra.Command {
	var in policyv1.EvalPolicyRequest
	var principal, query, token, mailbox, file string
	var limit uint32
	cmd := asking(c, "eval", "Show who may do something, and why", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*policyv1.EvalPolicyResponse, error) {
		in.Principal, in.PrincipalQuery = given(cmd, "principal", &principal), given(cmd, "principal-query", &query)
		in.Limit, in.PageToken = given(cmd, "limit", &limit), given(cmd, "page-token", &token)
		if mailbox != "" {
			in.Resource = map[string]string{"mailbox": mailbox}
		}
		if file != "" {
			draft, err := policyFile(cmd, file)
			if err != nil {
				return nil, err
			}
			in.Draft = draft
		}
		return api.EvalPolicy(cmd.Context(), &in)
	}, func(p *page, r *policyv1.EvalPolicyResponse) {
		for _, key := range slices.Sorted(maps.Keys(r.Resource)) {
			p.line("For %s %s:", inLine(key), inLine(r.Resource[key]))
		}
		var rows [][]string
		for _, d := range r.Decisions {
			rows = append(rows, []string{d.Principal, d.Permission, yes(d.Allowed), because(d)})
		}
		p.table("Nobody.", []string{"PRINCIPAL", "PERMISSION", "ALLOWED", "BECAUSE"}, rows)
		p.next("--page-token", r.GetNextPageToken())
	})
	cmd.Long = "With --principal, shows what they may do. With --permission, shows who may do it."
	f := cmd.Flags()
	f.StringVar(&principal, "principal", "", "who, such as user:kim or agent:<agent-id>")
	f.StringVar(&in.Permission, "permission", "", "what, such as uplink:mailbox:read")
	f.StringVar(&mailbox, "mailbox", "", "ID of the mailbox that it is about")
	f.BoolVar(&in.Anywhere, "anywhere", false, "if it is allowed for any mailbox")
	f.StringVar(&query, "principal-query", "", "only principals with this in their name")
	f.StringVar(&file, "file", "", "file with a policy to try instead of the current one, or - for the standard input")
	f.Uint32Var(&limit, "limit", 0, "how many to list at most; 0 leaves it to Uplink")
	f.StringVar(&token, "page-token", "", "where to go on, from the page before")
	cmd.MarkFlagsOneRequired("principal", "permission")
	return cmd
}

func policyRevisions(c *connection) *cobra.Command {
	var before int64
	var limit uint32
	cmd := asking(c, "revisions", "List the revisions of the policy, the newest first", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*policyv1.ListPolicyRevisionsResponse, error) {
		return api.PolicyRevisions(cmd.Context(), &policyv1.ListPolicyRevisionsRequest{Before: given(cmd, "before", &before), Limit: given(cmd, "limit", &limit)})
	}, func(p *page, r *policyv1.ListPolicyRevisionsResponse) {
		var rows [][]string
		for _, v := range r.Revisions {
			rows = append(rows, []string{fmt.Sprint(v.Revision), when(v.CreatedAt), v.CreatedBy, v.Note})
		}
		p.table("No revisions.", []string{"REVISION", "CREATED", "BY", "NOTE"}, rows)
		if r.NextBefore != nil {
			p.next("--before", fmt.Sprint(*r.NextBefore))
		}
	})
	cmd.Flags().Int64Var(&before, "before", 0, "only revisions before this one")
	cmd.Flags().Uint32Var(&limit, "limit", 0, "how many to list at most; 0 leaves it to Uplink")
	return cmd
}

func rollbackPolicy(c *connection) *cobra.Command {
	var revision int64
	var v change
	cmd := asking(c, "rollback", "Save an earlier policy as the newest one", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*policyv1.RollbackPolicyResponse, error) {
		return api.RollbackPolicy(cmd.Context(), &policyv1.RollbackPolicyRequest{Revision: revision, BaseRevision: given(cmd, "base-revision", &v.base), Note: v.note})
	}, func(p *page, r *policyv1.RollbackPolicyResponse) { p.saved(r.Revision, r.Report) })
	cmd.Flags().Int64Var(&revision, "revision", 0, "the revision to go back to")
	v.addFlags(cmd)
	require(cmd, "revision")
	return cmd
}
