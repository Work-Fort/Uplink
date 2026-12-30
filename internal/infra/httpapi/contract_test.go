// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/dbtest"
	"github.com/Work-Fort/Uplink/internal/infra/sqlstore"
)

type vectorCaller struct{ Kind, Principal string }

func (c vectorCaller) caller() domain.Caller {
	return domain.Caller{Kind: domain.Kind(c.Kind), ID: c.Principal}
}

type vectors struct {
	RefusedBodies []struct {
		ID, Type string
		Body     json.RawMessage
	} `json:"refused_bodies"`
	EnumRequests []struct {
		ID, Type string
		Valid    bool
		Body     json.RawMessage
	} `json:"enum_requests"`
	DomainProofs []struct {
		ID                string
		Outbound, Inbound bool
		Body              json.RawMessage
	} `json:"domain_proofs"`
	DomainUpdates []struct {
		ID, Error              string
		Before, Request, After json.RawMessage
	} `json:"domain_updates"`
	MailboxUpdates []struct {
		ID, Error              string
		PolicyAdmin            bool     `json:"policy_admin"`
		ActiveElsewhere        []string `json:"active_elsewhere"`
		Before, Request, After json.RawMessage
	} `json:"mailbox_updates"`
	RecipientEvents []struct {
		ID            string
		Before, After []json.RawMessage
		Event         struct {
			Addresses []string
			State     string
		}
	} `json:"recipient_events"`
	Authorization struct {
		Capabilities, Directory, Policy, Bundles json.RawMessage
		Mailboxes                                []json.RawMessage
		Cases                                    []struct {
			ID, Op         string
			Caller         vectorCaller
			MailboxID      string `json:"mailbox_id"`
			Allowed        bool
			DirectoryStale bool `json:"directory_stale"`
			BundlesStale   bool `json:"bundles_stale"`
		}
		SenderIdentities []json.RawMessage `json:"sender_identities"`
		SenderLookups    []struct {
			ID, Error      string
			Caller         vectorCaller
			Request        map[string]any
			IDs            []string `json:"ids"`
			NextPage       bool     `json:"next_page"`
			TokenOf        string   `json:"token_of"`
			DirectoryStale bool     `json:"directory_stale"`
			Revoked        []string
		} `json:"sender_lookups"`
	}
}

func load(t *testing.T) (v vectors) {
	t.Helper()
	raw, err := os.ReadFile("testdata/uplink_v1.json")
	if err == nil {
		err = json.Unmarshal(raw, &v)
	}
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func read[M proto.Message](t *testing.T, raw []byte, m M) M {
	t.Helper()
	if err := wire.Unmarshal(raw, m); err != nil {
		t.Fatal(err)
	}
	return m
}

func newMessage(t *testing.T, name string) proto.Message {
	t.Helper()
	mt, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(name))
	if err != nil {
		t.Fatal(err)
	}
	return mt.New().Interface()
}

func post(body []byte) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	return r
}

// code is the code that a caller gets for err.
func code(err error) string {
	for _, known := range refusals {
		if errors.Is(err, known.err) {
			return known.code
		}
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func TestStrictRequests(t *testing.T) {
	v := load(t)
	for _, c := range v.RefusedBodies {
		if err := readBody(post(c.Body), newMessage(t, c.Type)); code(err) != "invalid_request" {
			t.Errorf("%s: %v", c.ID, err)
		}
	}
	for _, c := range v.EnumRequests {
		if err := readBody(post(c.Body), newMessage(t, c.Type)); (err == nil) != c.Valid {
			t.Errorf("%s: %v", c.ID, err)
		}
	}
	if len(v.RefusedBodies)+len(v.EnumRequests) < 40 {
		t.Error("vectors are missing")
	}
	// The refusal doesn't quote what was sent.
	secret := "re_SyntheticValue"
	err := readBody(post([]byte(`{"api_key":"`+secret+`"}`)), &uplinkv1.CreateProviderConnectionRequest{})
	if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "api_key") {
		t.Errorf("the refusal is %v", err)
	}
	if err := readBody(httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")), &uplinkv1.VerifyDomainRequest{}); err == nil {
		t.Error("a body without a type was taken")
	}
}

func TestStrictQueries(t *testing.T) {
	for query, want := range map[string]bool{
		"": true, "page_size=2&page_token=x&folder=DELIVERY_FOLDER_INBOX&unread_only=true": true,
		"folder=DELIVERY_FOLDER_UNSPECIFIED": false, "folder=1": false, "folder=INBOX": false, "folder=": false, "pageSize=2": false, "other=1": false,
		"page_size=x": false, "page_size=99999999999": false, "page_size=1&page_size=2": false, "unread_only=1": false, "q=%zz": false,
	} {
		err := readQuery(httptest.NewRequest(http.MethodGet, "/?"+query, nil), &uplinkv1.ListDeliveriesRequest{})
		if (err == nil) != want {
			t.Errorf("%q: %v", query, err)
		}
	}
}

func fromBinding(connection string, status uplinkv1.DomainVerificationStatus, revision int64, p *uplinkv1.DomainBindingProof, records []*uplinkv1.DnsRecord) domain.Binding {
	b := domain.Binding{ConnectionID: connection, Status: enumName[domain.VerificationStatus](status, prefixStatus), Revision: revision}
	if p != nil {
		b.Proof = &domain.BindingProof{Domain: p.Domain, ConnectionID: p.ConnectionId, BindingRevision: p.BindingRevision, ProvenAt: p.ProvenAt.AsTime()}
	}
	for _, r := range records {
		b.Records = append(b.Records, domain.DNSRecord{Type: r.Type, Name: r.Name, Value: r.Value, Priority: r.Priority, Status: enumName[domain.VerificationStatus](r.Status, prefixStatus)})
	}
	return b
}

func fromDomain(m *uplinkv1.Domain) domain.MailDomain {
	out, in := m.GetOutboundVerification(), m.GetInboundVerification()
	d := domain.MailDomain{ID: m.Id, Name: m.Domain, Revision: m.Revision, CreatedAt: m.CreatedAt.AsTime(), UpdatedAt: m.UpdatedAt.AsTime(),
		Outbound: fromBinding(m.OutboundConnectionId, out.GetStatus(), out.GetBindingRevision(), out.GetProof(), out.GetRequiredDnsRecords()),
		Inbound:  fromBinding(m.InboundConnectionId, in.GetStatus(), in.GetBindingRevision(), in.GetProof(), in.GetRequiredDnsRecords())}
	if out.GetLastCheckedAt() != nil {
		d.Outbound.LastCheckedAt = out.LastCheckedAt.AsTime()
	}
	if in.GetLastCheckedAt() != nil {
		d.Inbound.LastCheckedAt = in.LastCheckedAt.AsTime()
	}
	d.Inbound.EnvelopeProven = in.GetEnvelopeRoutingVerified()
	return d
}

func same(t *testing.T, id string, got, want proto.Message) {
	t.Helper()
	if !proto.Equal(got, want) {
		g, _ := wire.Marshal(got)
		w, _ := wire.Marshal(want)
		t.Errorf("%s:\n got %s\nwant %s", id, g, w)
	}
}

func TestDomains(t *testing.T) {
	v := load(t)
	for _, c := range v.DomainProofs {
		d := fromDomain(read(t, c.Body, &uplinkv1.Domain{}))
		if out, in := d.Proven(domain.Outbound), d.Proven(domain.Inbound); out != c.Outbound || in != c.Inbound {
			t.Errorf("%s: outbound %v, inbound %v", c.ID, out, in)
		}
	}
	for _, c := range v.DomainUpdates {
		m := read(t, c.Request, &uplinkv1.UpdateDomainRequest{})
		got, err := fromDomain(read(t, c.Before, &uplinkv1.Domain{})).Patched(domain.DomainPatch{ExpectedRevision: m.ExpectedRevision,
			OutboundID: m.OutboundConnectionId, InboundID: m.InboundConnectionId})
		if code(err) != c.Error {
			t.Errorf("%s: %v", c.ID, err)
		} else if err == nil {
			same(t, c.ID, toDomain(got), read(t, c.After, &uplinkv1.Domain{}))
		}
	}
}

func fromMailbox(m *uplinkv1.Mailbox) domain.Mailbox {
	out := domain.Mailbox{ID: m.Id, Name: m.Name, Addresses: m.Addresses, Sensitive: m.Sensitive, AssignedAgentID: m.AssignedAgentId,
		Limits: limits(m.OutboundLimits), Revision: m.Revision}
	if m.MailboxClass != 0 {
		out.Class = enumName[domain.MailboxClass](m.MailboxClass, prefixClass)
	}
	if m.CreatedAt != nil {
		out.CreatedAt, out.UpdatedAt = m.CreatedAt.AsTime(), m.UpdatedAt.AsTime()
	}
	return out
}

func TestMailboxUpdates(t *testing.T) {
	for _, c := range load(t).MailboxUpdates {
		before := read(t, c.Before, &uplinkv1.Mailbox{})
		got, err := fromMailbox(before).Patched(mailboxPatch(read(t, c.Request, &uplinkv1.UpdateMailboxRequest{})), c.PolicyAdmin)
		if err == nil && slices.ContainsFunc(got.Addresses, func(a string) bool { return slices.Contains(c.ActiveElsewhere, a) }) {
			err = domain.ErrAddressInUse // what the store finds out
		}
		if code(err) != c.Error {
			t.Errorf("%s: %v", c.ID, err)
		} else if err == nil {
			want := read(t, c.After, &uplinkv1.Mailbox{})
			if want.OutboundLimits == nil {
				want.OutboundLimits = &uplinkv1.OutboundLimits{} // always sent
			}
			same(t, c.ID, toMailbox(app.MailboxView{Mailbox: got, Unread: before.UnreadCount}), want)
		}
	}
}

func TestRecipientEvents(t *testing.T) {
	const prefix = "SUBMISSION_RECIPIENT_STATE_"
	for _, c := range load(t).RecipientEvents {
		for i, raw := range c.Before {
			before, after := read(t, raw, &uplinkv1.SubmissionRecipientOutcome{}), read(t, c.After[i], &uplinkv1.SubmissionRecipientOutcome{})
			got := enumName[domain.RecipientState](before.State, prefix)
			if slices.Contains(c.Event.Addresses, before.Address) {
				got = got.After(domain.RecipientState(strings.TrimPrefix(c.Event.State, prefix)))
			}
			if want := enumName[domain.RecipientState](after.State, prefix); got != want {
				t.Errorf("%s: %s is %s, want %s", c.ID, before.Address, got, want)
			}
		}
	}
}

// state is the one that the cases of the contract are in.
func (v vectors) access(t *testing.T, directoryStale, bundlesStale bool) domain.Access {
	t.Helper()
	a := domain.Access{Policy: fromPolicy(read(t, v.Authorization.Policy, &policyv1.Policy{}))}
	shared := fromPolicyBundles(read(t, v.Authorization.Bundles, &policyv1.ListBundlesResponse{}))
	a.Directory.Bundles, a.Directory.BundlesFresh = shared, !bundlesStale
	if directoryStale {
		return a
	}
	a.Directory.Principals, a.Directory.Teams = map[domain.Member]bool{}, map[string][]domain.Member{}
	for _, p := range read(t, v.Authorization.Directory, &hivev1.PrincipalDirectory{}).Principals {
		m := domain.Member{Kind: domain.Kind(p.Kind), ID: p.Principal}
		a.Directory.Principals[m] = p.AgentAccessState == hivev1.AgentAccessState_AGENT_ACCESS_STATE_ACTIVE
		for _, team := range p.Teams {
			a.Directory.Teams[team] = append(a.Directory.Teams[team], m)
		}
	}
	return a
}

func fromPolicyBundles(m *policyv1.ListBundlesResponse) *domain.Bundles {
	out := &domain.Bundles{Version: m.Version}
	for _, b := range m.Bundles {
		one := domain.Bundle{Name: b.Name, Privileged: b.Privileged}
		for _, g := range b.Grants {
			one.Grants = append(one.Grants, domain.Grant{Permission: g.Permission, Scope: g.Scope})
		}
		out.Bundles = append(out.Bundles, one)
	}
	out.Assignments = fromPolicy(&policyv1.Policy{BundleAssignments: m.Assignments}).Assignments
	return out
}

func (v vectors) mailboxes(t *testing.T) fakeMailboxes {
	out := fakeMailboxes{all: map[string]domain.Mailbox{}}
	for _, raw := range v.Authorization.Mailboxes {
		m := fromMailbox(read(t, raw, &uplinkv1.Mailbox{}))
		out.all[m.ID] = m
	}
	return out
}

// ownerGrants are the cases of the vectors that Uplink answers otherwise: they are from
// before the owner of a person's mailbox could open it to an agent. A rule that names
// the agent and that one mailbox does so now. The vectors stay as Work-Fort/Proto has
// them; when it follows, the entries here go.
var ownerGrants = map[string][]string{
	"authorization":     {"agent-human-mailbox", "agent-sensitive"},
	"sender_lookups":    {"agent-other-mailbox", "authorizer-human-mailbox"},
	"effective_readers": {"human", "everyone", "sensitive", "sensitive-ordinary"},
	"runs":              {"denied"},
}

func TestAuthorization(t *testing.T) {
	v := load(t)
	mailboxes := v.mailboxes(t)
	for _, c := range v.Authorization.Cases {
		m := mailboxes.all[c.MailboxID]
		r := v.access(t, c.DirectoryStale, c.BundlesStale).Rights(c.Caller.caller(), &m)
		var got bool
		switch {
		case c.Op == "read":
			got = r.Read
		case c.Op == "draft":
			got = r.Draft
		case c.Op == "see_draft", strings.HasPrefix(c.Op, "MAILBOX_EVENT_KIND_DRAFT_"):
			got = r.SeeDraft
		case c.Op == "send":
			got = r.Send
		case c.Op == "approve":
			got = r.Approve
		case c.Op == "authorize_send":
			got = r.Authorize
		case c.Op == "manage":
			got = r.Manage
		case strings.HasPrefix(c.Op, "MAILBOX_EVENT_KIND_"):
			got = r.Read
		default:
			t.Fatalf("%s: op %s", c.ID, c.Op)
		}
		if got != (c.Allowed || slices.Contains(ownerGrants["authorization"], c.ID)) {
			t.Errorf("%s: %v", c.ID, got)
		}
	}
	if len(v.Authorization.Cases) < 60 {
		t.Error("cases are missing")
	}
}

func TestCapabilitiesAreThoseOfTheContract(t *testing.T) {
	want := read(t, load(t).Authorization.Capabilities, &policyv1.ListCapabilitiesResponse{})
	got := capabilities()
	for _, c := range got.Capabilities { // the contract leaves the texts to the service
		c.Label, c.Description, c.Category = "", "", ""
	}
	for _, k := range got.ScopeKeys {
		k.Description = ""
	}
	same(t, "capabilities", got, want)
}

// ---- Sender lookups, through the routes

type fakeMailboxes struct {
	domain.MailboxStore
	all map[string]domain.Mailbox
}

func (f fakeMailboxes) Mailbox(_ context.Context, id string) (domain.Mailbox, error) {
	m, ok := f.all[id]
	if !ok {
		return m, domain.ErrNotFound
	}
	return m, nil
}

type fakeSenders struct {
	domain.SenderStore
	all []domain.SenderIdentity
}

func (f fakeSenders) Senders(_ context.Context, filter domain.SenderFilter, p domain.Page) (out []domain.SenderIdentity, _ error) {
	start := slices.IndexFunc(f.all, func(s domain.SenderIdentity) bool { return s.ID == p.After }) + 1
	for _, s := range f.all[start:] {
		if (filter.MailboxID == "" || s.MailboxID == filter.MailboxID) && (!filter.UsableOnly || s.Verified && s.Enabled) && len(out) < p.Limit {
			out = append(out, s)
		}
	}
	return out, nil
}

type fakePolicies struct{ domain.PolicyStore }

func (fakePolicies) CurrentPolicy(context.Context) (domain.PolicyRevision, error) {
	return domain.PolicyRevision{Revision: 1}, nil
}

// fakeAccess is the codec and the directory of a fixed access.
type fakeAccess struct {
	domain.PolicyCodec
	domain.Access
}

func (f fakeAccess) Decode(string) (domain.Policy, error) { return f.Policy, nil }
func (f fakeAccess) Directory() domain.Directory          { return f.Access.Directory }

// lookupScene has the mailboxes and senders of the vectors in a database.
func lookupScene(t *testing.T, db string, v vectors) *scene {
	t.Helper()
	ctx := t.Context()
	store, err := sqlstore.Open(ctx, db)
	check(t, err)
	t.Cleanup(func() { _ = store.Close() })
	s := &scene{T: t, Store: store, ids: map[string]string{}}
	s.open(db)
	c, err := store.CreateConnection(ctx, domain.ProviderConnection{Name: "Main", Adapter: domain.AdapterResend, CredentialRef: "mail-main", Enabled: true})
	check(t, err)
	// Whether a sender is verified depends on its domain, so there is one of each kind.
	domains := map[bool]domain.MailDomain{}
	for verified, name := range map[bool]string{true: "example.com", false: "unproven.example.com"} {
		parsed, err := domain.NewMailDomain(name, c.ID, "")
		check(t, err)
		d, err := store.CreateDomain(ctx, parsed)
		check(t, err)
		if verified {
			_, err = store.UpdateDomain(ctx, d.ID, func(d domain.MailDomain) (domain.MailDomain, error) {
				return d.Checked(domain.Outbound, c.ID, d.Outbound.Revision, domain.DomainCheck{Status: domain.StatusVerified}, time.Now()), nil
			})
			check(t, err)
		}
		domains[verified] = d
	}
	for _, raw := range v.Authorization.Mailboxes {
		m := fromMailbox(read(t, raw, &uplinkv1.Mailbox{}))
		id, class := m.ID, m.Class
		m.Class = cmp.Or(class, domain.MailboxAgent)
		made, err := store.CreateMailbox(ctx, m)
		check(t, err)
		if class == "" {
			s.classless(db, made.ID)
		}
		s.ids[id] = made.ID
	}
	for _, raw := range v.Authorization.SenderIdentities { // new IDs sort in this order, too
		m := read(t, raw, &uplinkv1.SenderIdentity{})
		local, _, _ := strings.Cut(m.Address, "@")
		d := domains[m.Verified]
		made, err := store.CreateSender(ctx, domain.SenderIdentity{DomainID: d.ID, Address: local + "@" + d.Name, MailboxID: s.ids[m.MailboxId], Enabled: m.GetEnabled()})
		check(t, err)
		if made.Verified != m.Verified {
			t.Fatalf("%s: verified is %v", m.Id, made.Verified)
		}
		s.ids[m.Id] = made.ID
	}
	return s
}

// without is the access after a caller lost permissions that its rules gave.
func without(a domain.Access, c domain.Caller, permissions []string) domain.Access {
	for i, r := range a.Policy.Rules {
		if slices.Contains(r.Principals, c.Principal()) {
			a.Policy.Rules[i].Grants = slices.DeleteFunc(r.Grants, func(g domain.Grant) bool { return slices.Contains(permissions, g.Permission) })
		}
	}
	return a
}

func TestSenderLookups(t *testing.T) {
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		s := lookupScene(t, db, load(t))
		raw, err := os.ReadFile("testdata/uplink_v1.json")
		check(t, err)
		var v vectors // with the IDs of the database
		check(t, json.Unmarshal(s.real(raw), &v))
		pages := app.NewPager([]byte("synthetic"), time.Now)
		tokens := map[string]string{}
		var ofTeam []string // the usable ones of the mailbox that both of ownerGrants ask about
		for _, c := range v.Authorization.SenderLookups {
			if c.ID == "writer" {
				ofTeam = c.IDs
			}
			if slices.Contains(ownerGrants["sender_lookups"], c.ID) {
				c.IDs, c.Error = ofTeam, ""
			}
			by := c.Caller.caller()
			access := fakeAccess{Access: without(v.access(t, c.DirectoryStale, false), by, c.Revoked)}
			admin := app.NewAdmin(app.AdminStores{Senders: s.Store, Mailboxes: s.Store}, app.NewAuthorizer(fakePolicies{}, access, access), nil, nil, pages, time.Now)
			mailboxID, _ := c.Request["mailbox_id"].(string)
			size, _ := c.Request["page_size"].(float64)
			if c.TokenOf != "" && tokens[c.TokenOf] == "" {
				t.Fatalf("%s: %s gave no token", c.ID, c.TokenOf)
			}
			found, next, err := admin.Senders(t.Context(), by, mailboxID, app.PageRequest{Size: int32(size), Token: tokens[c.TokenOf]})
			var ids []string
			for _, s := range found {
				ids = append(ids, s.ID)
			}
			if code(err) != c.Error || !slices.Equal(ids, c.IDs) || (next != "") != c.NextPage {
				t.Errorf("%s: %v, next page %v, %v", c.ID, ids, next != "", err)
			}
			tokens[c.ID] = next
		}
		if len(v.Authorization.SenderLookups) < 41 {
			t.Error("lookups are missing")
		}
	})
}

// The database has no sensitive mailbox of an agent, but the rule holds for one.
func TestAuthorizersOfASensitiveMailbox(t *testing.T) {
	box := domain.Mailbox{ID: "mbx_agent", Class: domain.MailboxAgent, AssignedAgentID: "agt_dev", Sensitive: true}
	senders := fakeSenders{all: []domain.SenderIdentity{{ID: "a", MailboxID: box.ID, Verified: true, Enabled: true}, {ID: "b", MailboxID: box.ID, Enabled: true},
		{ID: "c", MailboxID: box.ID, Verified: true}, {ID: "d", MailboxID: "mbx_other", Verified: true, Enabled: true}}}
	ann := domain.Caller{Kind: domain.KindUser, ID: "sub_ann"}
	for _, c := range []struct {
		permissions []string
		want        string
	}{
		{[]string{domain.PermMailboxRead, domain.PermMailboxReadSens, domain.PermMailboxAuthorize}, ""},
		{[]string{domain.PermMailboxRead, domain.PermMailboxAuthorize}, "not_found"},
		{[]string{domain.PermMailboxRead, domain.PermMailboxReadSens}, "not_found"},
	} {
		rule := domain.Rule{Principals: []string{ann.Principal()}}
		for _, p := range c.permissions {
			rule.Grants = append(rule.Grants, domain.Grant{Permission: p, Scope: map[string]string{domain.ScopeMailbox: box.ID}})
		}
		access := fakeAccess{Access: domain.Access{Policy: domain.Policy{Rules: []domain.Rule{rule}}}}
		admin := app.NewAdmin(app.AdminStores{Senders: senders, Mailboxes: fakeMailboxes{all: map[string]domain.Mailbox{box.ID: box}}},
			app.NewAuthorizer(fakePolicies{}, access, access), nil, nil, app.NewPager([]byte("synthetic"), time.Now), time.Now)
		found, _, err := admin.Senders(t.Context(), ann, box.ID, app.PageRequest{})
		if code(err) != c.want || c.want == "" && (len(found) != 1 || found[0].ID != "a") {
			t.Errorf("%v: %v, %v", c.permissions, found, err)
		}
	}
}

func TestPageTokensExpire(t *testing.T) {
	now := time.Now()
	senders := fakeSenders{all: []domain.SenderIdentity{{ID: "a"}, {ID: "b"}}}
	eve := vectorCaller{"user", "sub_eve"}.caller()
	access := fakeAccess{Access: load(t).access(t, false, false)}
	admin := app.NewAdmin(app.AdminStores{Senders: senders}, app.NewAuthorizer(fakePolicies{}, access, access), nil, nil, app.NewPager([]byte("k"), func() time.Time { return now }), time.Now)
	_, token, err := admin.Senders(t.Context(), eve, "", app.PageRequest{Size: 1})
	if err != nil || token == "" {
		t.Fatal(token, err)
	}
	other := eve
	other.Issuer = "https://other.example"
	for name, c := range map[string]struct {
		by    domain.Caller
		token string
		size  int32
		later time.Duration
	}{"other issuer": {other, token, 1, 0}, "other size": {eve, token, 2, 0}, "forged": {eve, "x" + token[1:] + "A", 1, 0}, "negative size": {eve, "", -1, 0}, "expired": {eve, token, 1, 25 * time.Hour}} {
		now = now.Add(c.later)
		if _, _, err := admin.Senders(t.Context(), c.by, "", app.PageRequest{Size: c.size, Token: c.token}); code(err) != "invalid_request" {
			t.Errorf("%s: %v", name, err)
		}
		now = now.Add(-c.later)
	}
}
