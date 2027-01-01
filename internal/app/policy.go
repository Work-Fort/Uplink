// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// Policy serves the shared policy contract, workfort.policy.v1.
type Policy struct {
	store     domain.PolicyStore
	codec     domain.PolicyCodec
	mailboxes domain.MailboxStore
	auth      *Authorizer
	pages     *Pager
}

// NewPolicy returns a Policy.
func NewPolicy(store domain.PolicyStore, codec domain.PolicyCodec, mailboxes domain.MailboxStore, auth *Authorizer, pages *Pager) *Policy {
	return &Policy{store, codec, mailboxes, auth, pages}
}

// Snapshot is the policy at one revision.
type Snapshot struct {
	domain.PolicyRevision
	Policy domain.Policy
}

// Draft is a proposed policy: Structured, or HuJSON when that is nil.
type Draft struct {
	Structured *domain.Policy
	HuJSON     string
}

// Issue is a problem in a draft.
type Issue struct {
	Warning      bool
	Code         string
	Path         string
	Message      string
	Line, Column int
}

// TestResult is the outcome of one permission of an assertion test.
type TestResult struct {
	Index       int
	Test        domain.AssertionTest
	Permission  string
	WantAllowed bool
	Allowed     bool
	Sources     []domain.GrantSource
}

// Report is what validation found.
type Report struct {
	Issues  []Issue
	Tests   []TestResult
	Dropped int
}

// Valid reports whether the draft can be saved.
func (r Report) Valid() bool {
	return !slices.ContainsFunc(r.Issues, func(i Issue) bool { return !i.Warning }) &&
		!slices.ContainsFunc(r.Tests, func(t TestResult) bool { return t.Allowed != t.WantAllowed })
}

// Bootstrap saves the first policy of a new database, by which the given callers
// administer Uplink. uplink:policy:admin covers every permission that isn't
// ExplicitOnly, ordinary mailboxes included. Sensitive mailboxes, sending, approving
// and authorizing mail, and the quarantine still need a rule that names them. It does
// nothing once there is a policy.
func (p *Policy) Bootstrap(ctx context.Context, admins []domain.Caller) error {
	if _, err := p.store.CurrentPolicy(ctx); !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	var first domain.Policy
	if len(admins) > 0 {
		r := domain.Rule{ID: "bootstrap"}
		for _, a := range admins {
			r.Principals = append(r.Principals, a.Principal())
		}
		for _, name := range []string{domain.PermPolicyRead, domain.PermPolicyAdmin, domain.PermProviderManage, domain.PermMailboxManage} {
			r.Grants = append(r.Grants, domain.Grant{Permission: name})
		}
		first.Rules = []domain.Rule{r}
	}
	text, _, err := p.codec.Encode("", first)
	if err != nil {
		return err
	}
	none := int64(0)
	_, err = p.store.SavePolicy(ctx, &none, domain.PolicyRevision{HuJSON: text, CreatedBy: domain.ServiceName})
	if errors.Is(err, domain.ErrRevisionConflict) {
		return nil // another daemon was faster
	}
	return err
}

// Capabilities says whether the caller may list them.
func (p *Policy) Capabilities(ctx context.Context, by domain.Caller) error {
	_, err := p.auth.need(ctx, by, domain.PermPolicyRead)
	return err
}

func (p *Policy) snapshot(r domain.PolicyRevision) (Snapshot, error) {
	parsed, err := p.codec.Decode(r.HuJSON)
	return Snapshot{r, parsed}, err
}

// Current returns the current policy, and whether the caller may replace it.
func (p *Policy) Current(ctx context.Context, by domain.Caller) (Snapshot, bool, error) {
	access, err := p.auth.need(ctx, by, domain.PermPolicyRead)
	if err != nil {
		return Snapshot{}, false, err
	}
	current, err := p.store.CurrentPolicy(ctx)
	if err != nil {
		return Snapshot{}, false, err
	}
	s, err := p.snapshot(current)
	return s, access.Granted(by, domain.PermPolicyAdmin, nil), err
}

// Revision returns an earlier policy.
func (p *Policy) Revision(ctx context.Context, by domain.Caller, revision int64) (Snapshot, error) {
	if _, err := p.auth.need(ctx, by, domain.PermPolicyRead); err != nil {
		return Snapshot{}, err
	}
	r, err := p.store.PolicyRevision(ctx, revision)
	if err != nil {
		return Snapshot{}, err
	}
	return p.snapshot(r)
}

// Revisions lists revisions before one (0: all), newest first. next is 0 on the
// last page.
func (p *Policy) Revisions(ctx context.Context, by domain.Caller, before int64, limit uint32) (out []domain.PolicyRevision, next int64, err error) {
	if _, err := p.auth.need(ctx, by, domain.PermPolicyRead); err != nil {
		return nil, 0, err
	}
	if before < 0 {
		return nil, 0, domain.Invalid("before", "it can't be negative")
	}
	size := pageSize(limit)
	if out, err = p.store.PolicyRevisions(ctx, before, size+1); err == nil && len(out) > size {
		out = out[:size]
		next = out[size-1].Revision
	}
	return out, next, err
}

func pageSize(limit uint32) int {
	if limit == 0 {
		return defaultPage
	}
	return int(min(limit, maxPage))
}

// Validate checks a draft as Replace does, and saves nothing.
func (p *Policy) Validate(ctx context.Context, by domain.Caller, d Draft) (Report, error) {
	access, err := p.auth.need(ctx, by, domain.PermPolicyRead)
	if err != nil {
		return Report{}, err
	}
	current, err := p.store.CurrentPolicy(ctx)
	if err != nil {
		return Report{}, err
	}
	_, _, report, err := p.check(ctx, access.Directory, current.HuJSON, d)
	return report, err
}

// Replace saves a draft as a new revision when it is valid. An invalid one gives
// a report and no error.
func (p *Policy) Replace(ctx context.Context, by domain.Caller, d Draft, base *int64, note string) (domain.PolicyRevision, Report, error) {
	return p.save(ctx, by, base, func(domain.PolicyRevision) (Draft, domain.PolicyRevision, error) {
		return d, domain.PolicyRevision{Note: note}, nil
	})
}

// Rollback saves the content of an earlier revision as a new one, after the same checks.
func (p *Policy) Rollback(ctx context.Context, by domain.Caller, revision int64, base *int64, note string) (domain.PolicyRevision, Report, error) {
	return p.save(ctx, by, base, func(domain.PolicyRevision) (Draft, domain.PolicyRevision, error) {
		old, err := p.store.PolicyRevision(ctx, revision)
		return Draft{HuJSON: old.HuJSON}, domain.PolicyRevision{Note: note, RolledBackFrom: &revision}, err
	})
}

func (p *Policy) save(ctx context.Context, by domain.Caller, base *int64, propose func(domain.PolicyRevision) (Draft, domain.PolicyRevision, error)) (domain.PolicyRevision, Report, error) {
	const tries = 5
	for try := 1; ; try++ {
		access, err := p.auth.need(ctx, by, domain.PermPolicyAdmin)
		if err != nil {
			return domain.PolicyRevision{}, Report{}, err
		}
		current, err := p.store.CurrentPolicy(ctx)
		if err != nil {
			return current, Report{}, err
		}
		if base != nil && *base != current.Revision {
			return current, Report{}, fmt.Errorf("%w: the policy is at revision %d", domain.ErrRevisionConflict, current.Revision)
		}
		d, next, err := propose(current)
		if err != nil {
			return current, Report{}, err
		}
		_, text, report, err := p.check(ctx, access.Directory, current.HuJSON, d)
		if err != nil || !report.Valid() {
			return domain.PolicyRevision{}, report, err
		}
		next.HuJSON, next.CreatedBy = text, by.Principal()
		// Against the revision that was read, or keys of others could get lost.
		saved, err := p.store.SavePolicy(ctx, &current.Revision, next)
		if errors.Is(err, domain.ErrRevisionConflict) && base == nil && try < tries {
			continue
		}
		return saved, report, err
	}
}

// check reads a draft, and returns it with the document to save.
func (p *Policy) check(ctx context.Context, dir domain.Directory, before string, d Draft) (domain.Policy, string, Report, error) {
	var report Report
	var policy domain.Policy
	var err error
	text := d.HuJSON
	if d.Structured != nil {
		policy = *d.Structured
		text, report.Dropped, err = p.codec.Encode(before, policy)
	} else {
		policy, err = p.codec.Decode(text)
	}
	var bad *domain.DocumentError
	if errors.As(err, &bad) {
		report.Issues = []Issue{{Code: "invalid_document", Message: bad.Reason, Line: bad.Line, Column: bad.Column}}
		return policy, text, report, nil
	} else if err != nil {
		return policy, text, report, err
	}
	report.Issues = issuesOf(policy, dir.Bundles)
	if report.Valid() {
		report.Tests, err = p.runTests(ctx, domain.Access{Policy: policy, Directory: dir})
	}
	return policy, text, report, err
}

func (p *Policy) runTests(ctx context.Context, access domain.Access) (out []TestResult, err error) {
	for i, t := range access.Policy.Tests {
		who, _ := domain.ParsePrincipal(t.Principal)
		on, err := p.target(ctx, t.Resource, false)
		if err != nil {
			return nil, err
		}
		for _, want := range []bool{true, false} {
			names := t.Deny
			if want {
				names = t.Allow
			}
			for _, name := range names {
				sources, _ := access.Sources(who, name, on)
				out = append(out, TestResult{Index: i, Test: t, Permission: name, WantAllowed: want, Allowed: len(sources) > 0, Sources: sources})
			}
		}
	}
	return out, nil
}

// target reads a resource of the contract. A mailbox that doesn't exist is one of
// an unknown class, which no agent opens.
func (p *Policy) target(ctx context.Context, resource map[string]string, anywhere bool) (domain.Target, error) {
	var failed error
	find := func(id string) *domain.Mailbox {
		if id == "" {
			return nil
		}
		m, err := p.mailboxes.Mailbox(ctx, id)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			failed = err
		}
		m.ID = id
		return &m
	}
	if anywhere {
		if len(resource) > 0 {
			return domain.Target{}, domain.Invalid("resource", "it must be empty with anywhere")
		}
		return domain.Target{Anywhere: true, Mailboxes: find}, nil
	}
	for key := range resource {
		if key != domain.ScopeMailbox {
			return domain.Target{}, domain.Invalid("resource", "the only scope key is mailbox")
		}
	}
	on := domain.Target{Mailbox: find(resource[domain.ScopeMailbox])}
	return on, failed
}

// EvalRequest is a question about the policy.
type EvalRequest struct {
	Principal  string
	Permission string
	Resource   map[string]string
	Draft      *Draft
	Limit      uint32
	PageToken  string
	Query      string
	Anywhere   bool
}

// Decision is the answer for one principal and one permission.
type Decision struct {
	Principal    string
	Permission   string
	Allowed      bool
	Sources      []domain.GrantSource
	DeniedReason string
}

// Evaluation is the answer to an EvalRequest. Revision is 0 for a draft.
type Evaluation struct {
	Revision  int64
	Decisions []Decision
	NextToken string
	Total     *int
}

// Eval says who may do what, and why.
func (p *Policy) Eval(ctx context.Context, by domain.Caller, r EvalRequest) (out Evaluation, err error) {
	if _, err := p.auth.need(ctx, by, domain.PermPolicyRead); err != nil {
		return out, err
	}
	access, current, err := p.auth.Access(ctx)
	if err != nil {
		return out, err
	}
	out.Revision = current.Revision
	draft := ""
	if r.Draft != nil {
		policy, text, report, err := p.check(ctx, access.Directory, current.HuJSON, *r.Draft)
		if err != nil {
			return out, err
		}
		for _, i := range report.Issues {
			if !i.Warning {
				return out, domain.Invalid("draft", "%s", i.Message)
			}
		}
		access.Policy, out.Revision, draft = policy, 0, text
	}
	if r.Permission != "" {
		if _, ok := domain.CapabilityNamed(r.Permission); !ok {
			return out, domain.Invalid("permission", "Uplink has no such permission")
		}
	} else if r.Principal == "" {
		return out, domain.Invalid("principal", "it needs a principal, a permission or both")
	}
	on, err := p.target(ctx, r.Resource, r.Anywhere)
	if err != nil {
		return out, err
	}
	if r.Principal != "" {
		who, ok := domain.ParsePrincipal(r.Principal)
		if !ok {
			return out, domain.Invalid("principal", "it must be user:<subject> or agent:<id>")
		}
		for _, c := range domain.Capabilities {
			if r.Permission == "" || r.Permission == c.Name {
				out.Decisions = append(out.Decisions, decide(access, who, c.Name, on))
			}
		}
		return out, nil
	}
	return p.whoMay(access, by, r, on, draft, out)
}

func decide(access domain.Access, who domain.Caller, permission string, on domain.Target) Decision {
	sources, why := access.Sources(who, permission, on)
	d := Decision{Principal: who.Principal(), Permission: permission, Allowed: len(sources) > 0, Sources: sources}
	if !d.Allowed {
		d.DeniedReason = why
	}
	return d
}

func (p *Policy) whoMay(access domain.Access, by domain.Caller, r EvalRequest, on domain.Target, draft string, out Evaluation) (Evaluation, error) {
	version := ""
	if access.Directory.Bundles != nil {
		version = access.Directory.Bundles.Version
	}
	b := p.pages.bind(by, "policy-eval", 0, r.Permission, r.Resource[domain.ScopeMailbox], strconv.FormatBool(r.Anywhere), r.Query, strconv.Itoa(int(r.Limit)), draft)
	cursor, err := p.pages.open(b, r.PageToken)
	if err != nil {
		return out, err
	}
	state := strconv.FormatInt(out.Revision, 10) + "\n" + version + "\n"
	after := ""
	if cursor != "" {
		var same bool
		if after, same = strings.CutPrefix(cursor, state); !same {
			return out, fmt.Errorf("%w: the policy or the bundles have changed; start the list again", domain.ErrRevisionConflict)
		}
	}
	size, total := pageSize(r.Limit), 0
	for _, name := range access.Candidates() {
		if !strings.Contains(strings.ToLower(name), strings.ToLower(r.Query)) {
			continue
		}
		var d Decision
		if who, ok := domain.ParsePrincipal(name); ok {
			d = decide(access, who, r.Permission, on)
		} else {
			d = Decision{Principal: name, Permission: r.Permission, Sources: access.EntrySources(name, r.Permission, on)}
			d.Allowed = len(d.Sources) > 0
		}
		if !d.Allowed {
			continue
		}
		total++
		switch {
		case name <= after:
		case len(out.Decisions) < size:
			out.Decisions = append(out.Decisions, d)
		case out.NextToken == "":
			out.NextToken = p.pages.seal(b, state+out.Decisions[size-1].Principal)
		}
	}
	out.Total = &total
	return out, nil
}
