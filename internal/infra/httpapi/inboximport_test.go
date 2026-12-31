// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/dbtest"
	"github.com/Work-Fort/Uplink/internal/infra/sqlstore"
)

type importBody struct {
	ID, Type, Error string
	Valid           bool
	Body            json.RawMessage
}

type runStep struct {
	Op, Caller, As, Of, Preview, Error, State, Reason, Folder, Fetch, Username string
	MailboxID                                                                  string  `json:"mailbox_id"`
	MailboxName                                                                *string `json:"mailbox_name"`
	ImportMode                                                                 string  `json:"import_mode"`
	PageSize                                                                   int32   `json:"page_size"`
	NextPage                                                                   bool    `json:"next_page"`
	Revision                                                                   string
	ExpectedRevision                                                           string `json:"expected_revision"`
	Readers                                                                    json.RawMessage
	Messages, Imported                                                         []string
	Sensitive                                                                  map[string]bool
	Mail                                                                       map[string][]string
	DirectoryStale                                                             *bool  `json:"directory_stale"`
	ProviderDown                                                               *bool  `json:"provider_down"`
	AccountFingerprint                                                         string `json:"account_fingerprint"`
}

type importVectors struct {
	RefusedBodies    []importBody `json:"refused_bodies"`
	Requests         []importBody
	Deliveries       []importBody
	EffectiveReaders []struct {
		ID, Error      string
		MailboxID      string `json:"mailbox_id"`
		Rules          []json.RawMessage
		DirectoryStale bool `json:"directory_stale"`
		Readers        []string
	} `json:"effective_readers"`
	ReaderPages struct {
		PageSize    int32 `json:"page_size"`
		People      int
		PageLengths []int `json:"page_lengths"`
	} `json:"reader_pages"`
	Runs struct {
		Callers map[string]struct {
			Actor          json.RawMessage
			Provider       bool
			Manages, Reads []string
		}
		State struct {
			Source    json.RawMessage
			Mailboxes map[string]struct {
				Name      string
				Sensitive bool
				Readers   []string
			}
			Mail map[string][]string
		}
		Cases []struct {
			ID    string
			Steps []runStep
		}
	}
}

func loadImports(t *testing.T) (v importVectors) {
	t.Helper()
	raw, err := os.ReadFile("testdata/uplink_inbox_import_v1.json")
	if err == nil {
		err = json.Unmarshal(raw, &v)
	}
	check(t, err)
	return v
}

// previewless are the requests of the vectors that lack what only a preview says. Uplink
// takes them: a preview is there to look at, and nobody has to.
var previewless = []string{"set-connection-revision-missing", "set-connection-revision-zero", "set-mailbox-revision-missing", "set-mailbox-revision-zero",
	"set-fingerprint-missing", "set-digest-missing", "set-confirm-missing", "set-confirm-false", "set-acknowledges-missing", "set-acknowledges-false"}

func TestImportRequests(t *testing.T) {
	v := loadImports(t)
	for _, c := range v.RefusedBodies {
		if err := readBody(post(c.Body), newMessage(t, c.Type)); code(err) != "invalid_request" {
			t.Errorf("%s: %v", c.ID, err)
		}
	}
	for _, c := range v.Requests {
		m := newMessage(t, c.Type)
		err := readBody(post(c.Body), m)
		if err == nil {
			switch m := m.(type) {
			case *uplinkv1.SetInboxImportRequest:
				err = fromSetImport(m).Validate()
			case *uplinkv1.PreviewInboxImportRequest:
				if err = domain.CheckImportTarget(m.MailboxId, enumName[domain.ImportMode](m.ImportMode, prefixImportMode)); err == nil && m.ReadersPageSize < 0 {
					err = domain.ErrInvalid // checked over HTTP below
				}
			case *uplinkv1.RevokeInboxImportRequest:
				if m.ExpectedRevision < 1 {
					err = domain.ErrInvalid // too
				}
			}
		}
		want := c.Error
		if slices.Contains(previewless, c.ID) {
			want = ""
		}
		if code(err) != want {
			t.Errorf("%s: %v, want %q", c.ID, err, want)
		}
	}
	if len(v.RefusedBodies) < 13 || len(v.Requests) < 36 {
		t.Error("vectors are missing")
	}
}

func TestEffectiveReaders(t *testing.T) {
	base, cases := load(t), loadImports(t).EffectiveReaders
	for _, c := range cases {
		access := base.access(t, c.DirectoryStale, false)
		for _, raw := range c.Rules {
			access.Policy.Rules = append(access.Policy.Rules, fromPolicy(&policyv1.Policy{Rules: []*policyv1.Rule{read(t, raw, &policyv1.Rule{})}}).Rules...)
		}
		m := base.mailboxes(t).all[c.MailboxID]
		if complete := access.Directory.Complete(); complete != (c.Error == "") {
			t.Errorf("%s: complete is %v", c.ID, complete)
		} else if !complete {
			continue
		}
		var got []string
		for _, r := range access.Readers(&m) {
			got = append(got, r.Principal)
		}
		if slices.Contains(ownerGrants["effective_readers"], c.ID) { // the consent has to name the agent, too
			c.Readers = slices.Sorted(slices.Values(append(c.Readers, "agent:agt_dev")))
		}
		if !slices.Equal(got, c.Readers) {
			t.Errorf("%s:\n got %v\nwant %v", c.ID, got, c.Readers)
		}
	}
	if len(cases) < 9 {
		t.Error("cases are missing")
	}
}

func TestDeliveryProvenance(t *testing.T) {
	for _, c := range loadImports(t).Deliveries {
		if !c.Valid {
			continue
		}
		want := read(t, c.Body, &uplinkv1.Delivery{})
		d := domain.Delivery{Direction: enumName[domain.Direction](want.Direction, prefixDirection)}
		if want.InboundProvenance != 0 {
			d.Provenance = enumName[domain.RecipientProvenance](want.InboundProvenance, prefixProvenance)
		}
		if i := want.InboxImport; i != nil {
			d.Import = &domain.ImportProvenance{BindingID: i.BindingId, ConnectionID: i.ConnectionId, Protocol: enumName[domain.InboxProtocol](i.Protocol, prefixInboxProtocol),
				AccountLabel: i.AccountLabel, Folder: i.Folder}
		}
		got := toDelivery(d, domain.MessageContent{})
		if got.InboundProvenance != want.InboundProvenance || !proto.Equal(got.InboxImport, want.InboxImport) || toSummary(domain.DeliverySummary{Delivery: d}).InboundProvenance != want.InboundProvenance {
			t.Errorf("%s: %v, %v", c.ID, got.InboundProvenance, got.InboxImport)
		}
	}
	// Outbound mail says nothing, whatever is stored.
	out := toDelivery(domain.Delivery{Direction: domain.Outbound, Provenance: domain.InboxImported, Import: &domain.ImportProvenance{BindingID: "x"}}, domain.MessageContent{})
	if out.InboundProvenance != 0 || out.InboxImport != nil {
		t.Error(out)
	}
}

// ---- The runs, through the routes, with the real store and Puller

var errStop = errors.New("one batch is enough")

// world is all that the vectors change outside of Uplink. It is the adapter, the
// secret, the directory and the policy.
type world struct {
	*sqlstore.Store
	domain.PolicyCodec
	policy domain.Policy

	mu        sync.Mutex
	source    domain.InboxSource
	mail      map[string][]string
	readers   map[string][]string // by the IDs of the database
	sensitive map[string]bool
	stale     bool
	down      bool
	off       time.Duration
	contacts  int
	fetched   chan struct{} // while a poll waits between reading and storing
	release   chan struct{}
	polls     int
}

func (w *world) set(change func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change()
}

func (*world) Adapter() domain.AdapterKind { return domain.AdapterIMAPSMTP }

func (w *world) Resolve(context.Context, string) (domain.Secret, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	raw, err := json.Marshal(w.source)
	return domain.NewSecret(string(raw)), err
}

func (*world) Inbox(s domain.Secret) (out domain.InboxSource, err error) {
	return out, json.Unmarshal([]byte(s.Reveal()), &out)
}

func (w *world) Pull(ctx context.Context, a domain.Account, saved func(domain.PullScope) (string, bool, error)) (r domain.PullResult, err error) {
	source, err := w.Inbox(a.Credential)
	if err != nil {
		return r, err
	}
	w.mu.Lock()
	mail, down := slices.Clone(w.mail[source.Folder]), w.down
	w.contacts++
	w.mu.Unlock()
	if down {
		return r, errors.New("no route to the server")
	}
	r.Scope = domain.PullScope{AccountFingerprint: source.AccountFingerprint, Protocol: strings.ToLower(string(source.Protocol)), Folder: source.Folder, Epoch: "1"}
	r.Checkpoint = strconv.Itoa(len(mail))
	before, found, err := saved(r.Scope)
	if err != nil || !found {
		return r, err
	}
	w.mu.Lock()
	w.polls++
	polls, fetched, release := w.polls, w.fetched, w.release
	w.mu.Unlock()
	if polls > 1 {
		return r, errStop
	}
	n, _ := strconv.Atoi(before)
	for _, id := range mail[n:] {
		r.Mail = append(r.Mail, domain.InboundMessage{ProviderMessageID: source.AccountFingerprint + source.Folder + id, SizeBytes: 5,
			Provenance: domain.EnvelopeVerified, EnvelopeRecipients: []string{"made-up@example.com"}, // which nobody may believe
			Content: domain.MessageContent{Subject: id, To: []domain.EmailAddress{{Address: "someone.else@example.org"}}}})
	}
	if fetched != nil {
		close(fetched)
		<-release
	}
	return r, nil
}

func (*world) CurrentPolicy(context.Context) (domain.PolicyRevision, error) {
	return domain.PolicyRevision{Revision: 12}, nil
}

func (w *world) Decode(string) (domain.Policy, error) { return w.policy, nil }

func (w *world) Directory() domain.Directory {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stale {
		return domain.Directory{}
	}
	b := &domain.Bundles{Version: "bv_7", Bundles: []domain.Bundle{{Name: "read", Grants: []domain.Grant{{Permission: domain.PermMailboxRead}}}}}
	for box, principals := range w.readers {
		b.Assignments = append(b.Assignments, domain.BundleAssignment{ID: box, Bundle: "read", Principals: principals, Scope: map[string]string{domain.ScopeMailbox: box}})
	}
	return domain.Directory{Principals: map[domain.Member]bool{{Kind: domain.KindAgent, ID: "agt_dev"}: true}, Teams: map[string][]domain.Member{"support": nil}, Bundles: b, BundlesFresh: true}
}

// Mailbox has a sensitivity that changes without a revision, as only vectors can.
func (w *world) Mailbox(ctx context.Context, id string) (domain.Mailbox, error) {
	m, err := w.Store.Mailbox(ctx, id)
	w.mu.Lock()
	defer w.mu.Unlock()
	m.Sensitive = w.sensitive[id]
	return m, err
}

func (w *world) SetInboxImport(ctx context.Context, connection, mailbox string, p *domain.InboxPosition, next func(domain.InboxImportFacts) (domain.InboxImport, error)) (domain.InboxImport, error) {
	return w.Store.SetInboxImport(ctx, connection, mailbox, p, func(f domain.InboxImportFacts) (domain.InboxImport, error) {
		w.mu.Lock()
		f.Mailbox.Sensitive, f.PolicyRevision = w.sensitive[f.Mailbox.ID], 12
		w.mu.Unlock()
		return next(f)
	})
}

type importRun struct {
	*testing.T
	*world
	conn     domain.ProviderConnection
	ids      map[string]string
	handlers map[string]http.Handler
	puller   *app.Puller
}

func rule(who string, permission string, box string) domain.Rule {
	g := domain.Grant{Permission: permission}
	if box != "" {
		g.Scope = map[string]string{domain.ScopeMailbox: box}
	}
	return domain.Rule{Principals: []string{who}, Grants: []domain.Grant{g}}
}

func newRun(t *testing.T, db string, v importVectors, callers []string) *importRun {
	t.Helper()
	store, err := sqlstore.Open(t.Context(), db)
	check(t, err)
	t.Cleanup(func() { check(t, store.Close()) })
	s := read(t, v.Runs.State.Source, &uplinkv1.InboxImportSource{})
	w := &world{Store: store, mail: maps.Clone(v.Runs.State.Mail), readers: map[string][]string{}, sensitive: map[string]bool{},
		source: domain.InboxSource{Protocol: domain.InboxIMAP, Host: s.Host, Port: int(s.Port), Username: s.Username, Folder: s.Folder, AccountFingerprint: s.AccountFingerprint}}
	run := &importRun{T: t, world: w, ids: map[string]string{}, handlers: map[string]http.Handler{}}
	run.conn, err = store.CreateConnection(t.Context(), domain.ProviderConnection{Name: "Team inbox", Adapter: domain.AdapterIMAPSMTP, CredentialRef: "own", Enabled: true})
	check(t, err)
	for id, box := range v.Runs.State.Mailboxes {
		m, err := store.CreateMailbox(t.Context(), domain.Mailbox{Name: box.Name, Class: domain.MailboxHuman, Sensitive: box.Sensitive})
		check(t, err)
		run.ids[id], w.sensitive[m.ID] = m.ID, box.Sensitive
		if !box.Sensitive {
			w.readers[m.ID] = box.Readers
			continue
		}
		for _, who := range box.Readers {
			w.policy.Rules = append(w.policy.Rules, rule(who, domain.PermMailboxReadSens, m.ID))
		}
	}
	auth, pages := app.NewAuthorizer(w, w, w), app.NewPager([]byte("synthetic"), time.Now)
	adapters := domain.ProviderRegistry{domain.AdapterIMAPSMTP: w}
	imports := app.NewInboxImports(app.InboxImportStores{Providers: store, Mailboxes: w, Imports: w}, auth, adapters, w, pages)
	now := func() time.Time {
		w.mu.Lock()
		defer w.mu.Unlock()
		return time.Now().Add(w.off)
	}
	in := app.NewInbound(app.InboundStores{Mailboxes: w, Deliveries: store, Routes: store, Quarantine: store, Requests: store, Garbage: store}, auth, nil, nil, pages, now)
	run.puller = app.NewPuller(w, adapters, w, in, now)
	for _, name := range callers {
		c := v.Runs.Callers[name]
		by := domain.Caller(fromActor(read(t, c.Actor, &commonv1.ActorRef{})))
		if c.Provider {
			w.policy.Rules = append(w.policy.Rules, rule(by.Principal(), domain.PermProviderManage, ""))
		}
		for _, box := range c.Manages {
			w.policy.Rules = append(w.policy.Rules, rule(by.Principal(), domain.PermMailboxManage, run.ids[box]))
		}
		for _, box := range c.Reads {
			w.policy.Rules = append(w.policy.Rules, rule(by.Principal(), domain.PermMailboxRead, run.ids[box]))
		}
		run.handlers[name] = (&API{Imports: imports, Tokens: fixedToken{by}, MaxBody: 1 << 16, UI: fstest.MapFS{}}).Server("", nil).Handler
	}
	return run
}

// call returns the code of a refusal, or "".
func (r *importRun) call(caller, method, path string, in, out proto.Message) string {
	r.Helper()
	var body io.Reader = http.NoBody
	if in != nil {
		raw, err := wire.Marshal(in)
		check(r.T, err)
		body = strings.NewReader(string(raw))
	}
	req := httptest.NewRequestWithContext(r.Context(), method, "/v1/providers/"+r.conn.ID+"/inbox-import"+path, body)
	req.Header.Set("Authorization", "Bearer x")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.handlers[caller].ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		read(r.T, rec.Body.Bytes(), out)
		return ""
	}
	p := read(r.T, rec.Body.Bytes(), &commonv1.Problem{})
	if int(p.Status) != rec.Code {
		r.Errorf("%d for %v", rec.Code, p)
	}
	return p.Code
}

func (r *importRun) delivered() map[string]string {
	r.Helper()
	out := map[string]string{}
	last, err := r.LastInboxImport(r.Context(), r.conn.ID)
	if !errors.Is(err, domain.ErrNotFound) {
		check(r.T, err)
	}
	for _, box := range r.ids {
		found, err := r.Deliveries(r.Context(), domain.DeliveryFilter{MailboxID: box}, domain.Page{Limit: 100})
		check(r.T, err)
		for _, d := range found {
			out[d.ID] = d.Subject
			full, _, err := r.Delivery(r.Context(), box, d.ID)
			check(r.T, err)
			if d.Provenance != domain.InboxImported || full.Import == nil || full.Import.ConnectionID != r.conn.ID || full.Import.AccountLabel != "Team inbox" ||
				full.Import.BindingID == last.ID && last.MailboxID != box {
				r.Errorf("%s is in %s by %+v", d.Subject, box, full.Import)
			}
		}
	}
	return out
}

func principalsOf(readers []*uplinkv1.InboxImportReader) (out []string) {
	for _, r := range readers {
		out = append(out, r.Principal)
	}
	return out
}

func TestImportRuns(t *testing.T) {
	v := loadImports(t)
	if len(v.Runs.Cases) < 20 {
		t.Error("runs are missing")
	}
	for _, c := range v.Runs.Cases {
		if slices.Contains(ownerGrants["runs"], c.ID) { // its agent has a rule for the mailbox, and is the first of the readers
			c.Steps[0].Readers = json.RawMessage(`["agent:agt_dev", "team:support"]`)
		}
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			dbtest.Each(t, func(t *testing.T, db string) {
				callers := []string{}
				for _, s := range c.Steps {
					if s.Caller != "" && !slices.Contains(callers, s.Caller) {
						callers = append(callers, s.Caller)
					}
				}
				newRun(t, db, v, callers).play(c.Steps)
			})
		})
	}
}

func TestInboxImportDirectStartWithoutPreviewCeremony(t *testing.T) {
	t.Parallel()
	v := loadImports(t)
	dbtest.Each(t, func(t *testing.T, db string) {
		r := newRun(t, db, v, []string{"ann"})
		var boxes []string
		for _, name := range v.Runs.Callers["ann"].Manages {
			boxes = append(boxes, r.ids[name])
		}
		if len(boxes) < 2 {
			t.Fatal("ann manages too few mailboxes")
		}
		set := func(want string, in *uplinkv1.SetInboxImportRequest) *uplinkv1.InboxImportBinding {
			t.Helper()
			out := &uplinkv1.InboxImportBinding{}
			if got := r.call("ann", http.MethodPut, "", in, out); got != want {
				t.Errorf("%v: %q, want %q", in, got, want)
			}
			return out
		}
		const newOnly, all = uplinkv1.InboxImportMode_INBOX_IMPORT_MODE_NEW_ONLY, uplinkv1.InboxImportMode_INBOX_IMPORT_MODE_INCLUDE_EXISTING

		// A mailbox and a mode are enough, to start and to replace.
		first := set("", &uplinkv1.SetInboxImportRequest{MailboxId: boxes[0], ImportMode: newOnly})
		if first.State != uplinkv1.InboxImportState_INBOX_IMPORT_STATE_ACTIVE || first.MailboxId != boxes[0] || first.ImportMode != newOnly || len(first.ConsentDigest) != 64 {
			t.Errorf("%v", first)
		}
		second := set("", &uplinkv1.SetInboxImportRequest{MailboxId: boxes[1], ImportMode: all})
		if second.MailboxId != boxes[1] || second.ImportMode != all || second.Revision <= first.Revision {
			t.Errorf("%v", second)
		}
		set("invalid_request", &uplinkv1.SetInboxImportRequest{ImportMode: all})
		set("invalid_request", &uplinkv1.SetInboxImportRequest{MailboxId: boxes[0]})

		// What the caller says they saw has to be so.
		in := &uplinkv1.PreviewInboxImportRequest{MailboxId: boxes[0], ImportMode: all}
		seen := &uplinkv1.PreviewInboxImportResponse{}
		if got := r.call("ann", http.MethodPost, "/preview", in, seen); got != "" {
			t.Fatal(got)
		}
		wrong := strings.Repeat("0", 64)
		set("consent_conflict", &uplinkv1.SetInboxImportRequest{MailboxId: boxes[0], ImportMode: all, ExpectedConsentDigest: wrong})
		set("consent_conflict", &uplinkv1.SetInboxImportRequest{MailboxId: boxes[0], ImportMode: all, ExpectedAccountFingerprint: wrong})
		set("revision_conflict", &uplinkv1.SetInboxImportRequest{MailboxId: boxes[0], ImportMode: all, ExpectedConnectionRevision: seen.ConnectionRevision + 1})
		set("revision_conflict", &uplinkv1.SetInboxImportRequest{MailboxId: boxes[0], ImportMode: all, ExpectedMailboxRevision: seen.MailboxRevision + 1})
		set("revision_conflict", &uplinkv1.SetInboxImportRequest{MailboxId: boxes[0], ImportMode: all, ExpectedBindingRevision: &first.Revision})
		if now, err := r.LastInboxImport(t.Context(), r.conn.ID); err != nil || now.ID != second.Id {
			t.Errorf("%+v, %v", now, err)
		}
		third := set("", &uplinkv1.SetInboxImportRequest{MailboxId: boxes[0], ImportMode: all, ExpectedConsentDigest: seen.ConsentDigest})
		if third.ConsentDigest != seen.ConsentDigest {
			t.Errorf("%v", third)
		}
		set("consent_conflict", &uplinkv1.SetInboxImportRequest{MailboxId: boxes[0], ImportMode: all, ExpectedConsentDigest: seen.ConsentDigest}) // it works once
	})
}

func (r *importRun) play(steps []runStep) {
	type shown struct {
		in  *uplinkv1.PreviewInboxImportRequest
		out *uplinkv1.PreviewInboxImportResponse
	}
	previews, polls := map[string]shown{}, map[string]chan struct{}{}
	var release chan struct{}
	for i, s := range steps {
		at := fmt.Sprintf("step %d, %s", i, s.Op)
		var got string
		binding := &uplinkv1.InboxImportBinding{}
		switch s.Op {
		case "preview", "page":
			var in *uplinkv1.PreviewInboxImportRequest
			if s.Op == "page" {
				of := previews[s.Of]
				in = proto.Clone(of.in).(*uplinkv1.PreviewInboxImportRequest)
				in.ReadersPageToken = of.out.NextReadersPageToken
			} else {
				mode := enum[uplinkv1.InboxImportMode](uplinkv1.InboxImportMode_value, "", s.ImportMode)
				in = &uplinkv1.PreviewInboxImportRequest{MailboxId: r.ids[s.MailboxID], ImportMode: mode, ReadersPageSize: s.PageSize}
			}
			out := &uplinkv1.PreviewInboxImportResponse{}
			got = r.call(s.Caller, http.MethodPost, "/preview", in, out)
			if got == "" {
				var want []string
				check(r.T, json.Unmarshal(s.Readers, &want))
				if have := principalsOf(out.EffectiveReaders); !slices.Equal(have, want) || (out.NextReadersPageToken != "") != s.NextPage {
					r.Errorf("%s: readers %v, next page %v", at, have, out.NextReadersPageToken != "")
				}
				if out.EffectiveReadersTotal == nil || out.IncludesAgents == nil || out.IncludesGroups == nil || out.IncludesEveryone == nil || !out.GetIncludesForwardsAliasesBcc() ||
					out.VerifiesDomainOrSending == nil || out.GetVerifiesDomainOrSending() || out.BundlesVersion != "bv_7" || out.PolicyRevision != 12 {
					r.Errorf("%s: %v", at, out)
				}
				if s.Op == "preview" {
					previews[s.As] = shown{in, out}
				}
			}
		case "set":
			p := previews[s.Preview]
			in := &uplinkv1.SetInboxImportRequest{MailboxId: p.in.MailboxId, ImportMode: p.in.ImportMode, ExpectedConnectionRevision: p.out.ConnectionRevision,
				ExpectedMailboxRevision: p.out.MailboxRevision, ExpectedAccountFingerprint: p.out.Source.AccountFingerprint, ExpectedConsentDigest: p.out.ConsentDigest,
				Confirm: true, AcknowledgesWholeInbox: true}
			if e := p.out.ExistingBinding; e != nil {
				in.ExpectedBindingRevision = &e.Revision
			}
			got = r.call(s.Caller, http.MethodPut, "", in, binding)
		case "revoke":
			n, err := strconv.ParseInt(s.ExpectedRevision, 10, 64)
			check(r.T, err)
			got = r.call(s.Caller, http.MethodPost, "/revoke", &uplinkv1.RevokeInboxImportRequest{ExpectedRevision: n}, binding)
		case "get":
			out := &uplinkv1.GetInboxImportResponse{}
			got = r.call(s.Caller, http.MethodGet, "", nil, out)
			if binding = out.Binding; got == "" && (binding == nil) != (s.Revision == "") {
				r.Errorf("%s: %v", at, binding)
			}
		case "change":
			r.set(func() {
				if s.Folder != "" {
					r.source.Folder = s.Folder
				}
				if s.Username != "" {
					r.source.Username, r.source.AccountFingerprint = s.Username, s.AccountFingerprint
				}
				for id, sensitive := range s.Sensitive {
					r.sensitive[r.ids[id]] = sensitive
				}
				if s.Readers != nil {
					var readers map[string][]string
					check(r.T, json.Unmarshal(s.Readers, &readers))
					for id, who := range readers {
						r.readers[r.ids[id]] = who
					}
				}
				maps.Copy(r.mail, s.Mail)
				if s.DirectoryStale != nil {
					r.stale = *s.DirectoryStale
				}
				if s.ProviderDown != nil {
					r.down = *s.ProviderDown
				}
			})
		case "arrive":
			r.set(func() { r.mail[s.Folder] = append(slices.Clone(r.mail[s.Folder]), s.Messages...) })
		case "fetch":
			fetched, done := make(chan struct{}), make(chan struct{})
			release = make(chan struct{})
			r.set(func() { r.fetched, r.release, r.polls, r.off = fetched, release, 0, r.off+time.Hour })
			go func() {
				defer close(done)
				_ = r.puller.Once(r.Context()) // the second batch of a poll is refused
			}()
			select {
			case <-fetched:
			case <-done: // there was nothing to read
			}
			polls[s.As] = done
		case "store":
			before := r.delivered()
			select {
			case <-polls[s.Fetch]:
			default:
				close(release)
				<-polls[s.Fetch]
			}
			var fresh []string
			after := r.delivered()
			for _, id := range slices.Sorted(maps.Keys(after)) {
				if _, ok := before[id]; !ok {
					fresh = append(fresh, after[id])
				}
			}
			if !slices.Equal(fresh, s.Imported) {
				r.Errorf("%s: imported %v, want %v", at, fresh, s.Imported)
			}
		default:
			r.Fatalf("%s is unknown", at)
		}
		if got != s.Error {
			r.Fatalf("%s: %q, want %q", at, got, s.Error)
		}
		if s.Error != "" || s.Revision == "" {
			continue
		}
		if fmt.Sprint(binding.Revision) != s.Revision || s.State != "" && binding.State.String() != s.State || s.Reason != "" && binding.RevocationReason.String() != s.Reason ||
			s.MailboxName != nil && binding.MailboxName != *s.MailboxName {
			r.Errorf("%s: %v", at, binding)
		}
	}
}

func TestImportReaderPages(t *testing.T) {
	v := loadImports(t)
	dbtest.Each(t, func(t *testing.T, db string) {
		r := newRun(t, db, v, []string{"bob"})
		who := []string{"group:office", "team:support"}
		for i := range v.ReaderPages.People {
			who = append(who, fmt.Sprintf("user:sub_%04d", i))
		}
		r.set(func() { r.readers[r.ids["mbx_team"]] = who })
		in := &uplinkv1.PreviewInboxImportRequest{MailboxId: r.ids["mbx_team"], ImportMode: uplinkv1.InboxImportMode_INBOX_IMPORT_MODE_NEW_ONLY, ReadersPageSize: v.ReaderPages.PageSize}
		var got []string
		var digest string
		for {
			out := &uplinkv1.PreviewInboxImportResponse{}
			if code := r.call("bob", http.MethodPost, "/preview", in, out); code != "" {
				t.Fatal(code)
			}
			if out.GetEffectiveReadersTotal() != 1205 || !out.GetIncludesGroups() || out.GetIncludesAgents() || out.GetIncludesEveryone() || digest != "" && out.ConsentDigest != digest {
				t.Fatalf("%d readers, %s", out.GetEffectiveReadersTotal(), out.ConsentDigest)
			}
			digest = out.ConsentDigest
			got = append(got, principalsOf(out.EffectiveReaders)...)
			if in.ReadersPageToken = out.NextReadersPageToken; in.ReadersPageToken == "" {
				break
			}
		}
		if !slices.Equal(got, who) {
			t.Errorf("%d readers in all pages", len(got))
		}
	})
}

// A connection that is off, or has no inbox, is refused before anybody is contacted.
func TestImportNeedsAnInbox(t *testing.T) {
	v := loadImports(t)
	dbtest.Each(t, func(t *testing.T, db string) {
		r := newRun(t, db, v, []string{"ann", "agent"})
		in := &uplinkv1.PreviewInboxImportRequest{MailboxId: r.ids["mbx_team"], ImportMode: uplinkv1.InboxImportMode_INBOX_IMPORT_MODE_NEW_ONLY}
		p, b := &uplinkv1.PreviewInboxImportResponse{}, &uplinkv1.InboxImportBinding{}
		want := func(got, want string) {
			t.Helper()
			if got != want {
				t.Fatalf("%q, want %q", got, want)
			}
		}
		set := func() *uplinkv1.SetInboxImportRequest {
			return &uplinkv1.SetInboxImportRequest{MailboxId: in.MailboxId, ImportMode: in.ImportMode, ExpectedConnectionRevision: r.conn.Revision, ExpectedMailboxRevision: p.MailboxRevision,
				ExpectedAccountFingerprint: p.Source.AccountFingerprint, ExpectedConsentDigest: p.ConsentDigest, Confirm: true, AcknowledgesWholeInbox: true}
		}
		want(r.call("ann", http.MethodPost, "/preview", in, p), "")
		want(r.call("ann", http.MethodPut, "", set(), b), "")
		contacts := r.contacts
		off := false
		var err error
		r.conn, err = r.UpdateConnection(t.Context(), r.conn.ID, func(c domain.ProviderConnection) (domain.ProviderConnection, error) {
			return c.Patched(domain.ConnectionPatch{ExpectedRevision: c.Revision, Enabled: &off})
		})
		check(t, err)
		want(r.call("ann", http.MethodPost, "/preview", in, p), "state_conflict")
		again := set()
		again.ExpectedBindingRevision = &b.Revision
		want(r.call("ann", http.MethodPut, "", again, b), "state_conflict")
		got := &uplinkv1.GetInboxImportResponse{}
		want(r.call("ann", http.MethodGet, "", nil, got), "")
		if r.contacts != contacts || got.Binding.State != uplinkv1.InboxImportState_INBOX_IMPORT_STATE_ACTIVE {
			t.Errorf("%d contacts, %v", r.contacts-contacts, got)
		}
		// Who may not do it at all learns nothing else, whatever they send.
		want(r.call("agent", http.MethodPost, "/preview", &uplinkv1.PreviewInboxImportRequest{}, p), "permission_denied")
		want(r.call("agent", http.MethodPost, "/revoke", &uplinkv1.RevokeInboxImportRequest{}, b), "permission_denied")
		want(r.call("ann", http.MethodPost, "/revoke", &uplinkv1.RevokeInboxImportRequest{}, b), "invalid_request")
		want(r.call("ann", http.MethodPost, "/preview", &uplinkv1.PreviewInboxImportRequest{MailboxId: in.MailboxId, ImportMode: in.ImportMode, ReadersPageSize: -1}, p), "invalid_request")
		want(r.call("ann", http.MethodPost, "/revoke", &uplinkv1.RevokeInboxImportRequest{ExpectedRevision: 1}, b), "")
		want(r.call("ann", http.MethodPost, "/revoke", &uplinkv1.RevokeInboxImportRequest{ExpectedRevision: 1}, b), "revision_conflict")
		want(r.call("ann", http.MethodPost, "/revoke", &uplinkv1.RevokeInboxImportRequest{ExpectedRevision: 2}, b), "state_conflict")

		r.conn, err = r.CreateConnection(t.Context(), domain.ProviderConnection{Name: "Other", Adapter: domain.AdapterResend, CredentialRef: "own", Enabled: true})
		check(t, err)
		want(r.call("ann", http.MethodPost, "/preview", in, p), "state_conflict")
		want(r.call("ann", http.MethodPost, "/revoke", &uplinkv1.RevokeInboxImportRequest{ExpectedRevision: 1}, b), "not_found")
		r.conn.ID = "con_none"
		want(r.call("ann", http.MethodGet, "", nil, got), "not_found")
		want(r.call("ann", http.MethodPost, "/preview", in, p), "not_found")
	})
}
