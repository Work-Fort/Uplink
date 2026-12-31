// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/dbtest"
	"github.com/Work-Fort/Uplink/internal/infra/mailhtml"
	"github.com/Work-Fort/Uplink/internal/infra/sqlstore"
)

type step struct {
	Op, Caller, Error, Right string
	AttachmentID             string `json:"attachment_id"`
	IdentityID               string `json:"identity_id"`
	StoredSHA256             string `json:"stored_sha256"`
	SHA256                   string `json:"sha256"`
	SizeBytes                string `json:"size_bytes"`
	Request, Draft           json.RawMessage
	Submission, Identity     json.RawMessage
	Authorization, Usage     json.RawMessage
	DirectoryStale           bool      `json:"directory_stale"`
	Accepted                 *[]string // nil: everyone
	NotTaken                 []string  `json:"not_taken"`
}

type vectorIdentity struct {
	Address     string
	DisplayName string `json:"display_name"`
	ReplyTo     string `json:"reply_to_address"`
}

type scenario struct {
	ID             string
	Draft, Mailbox json.RawMessage
	Authorizations []json.RawMessage
	Used           struct{ Hourly, Daily string }
	Steps          []step
}

type mailVectors struct {
	Messages []struct {
		ID, Type string
		Body     json.RawMessage
	}
	AbsentFields map[string][]string `json:"absent_fields"`
	Deliveries   []struct {
		ID    string
		Valid bool
		Body  json.RawMessage
	}
	Isolation []struct {
		ID         string
		Deliveries []struct {
			Hidden []string
			Body   json.RawMessage
		}
	}
	Drafts struct {
		Identities map[string]vectorIdentity
		Callers    map[string]struct {
			Actor                                 json.RawMessage
			Read, Draft, Send, Approve, Authorize bool
		}
		Scenarios []scenario
	}
	SendChoices []struct {
		ID              string
		Valid           bool
		Body, Canonical json.RawMessage
	} `json:"send_choices"`
	Submissions []struct {
		ID    string
		Retry []string
		Body  json.RawMessage
	}
}

func loadMail(t *testing.T) (v mailVectors) {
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

// claims is an object store that believes what is said of the bytes, as the
// vectors have only their sizes and hashes.
type claims struct {
	domain.ObjectStore
	mu      sync.Mutex
	objects map[string]domain.StoredObject
}

func (c *claims) SignUpload(_ context.Context, key string, f domain.StoredObject, _ time.Time) (domain.SignedUpload, error) {
	return domain.SignedUpload{URL: "https://objects.example/" + key, Headers: map[string]string{"content-type": f.MediaType}}, nil
}

func (c *claims) SignDownload(_ context.Context, o domain.StoredObject, _ time.Time) (string, error) {
	return "https://objects.example/" + o.ObjectKey, nil
}

func (c *claims) Pin(_ context.Context, from, to string, size int64, sum string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	o, ok := c.objects[from]
	if !ok || o.SizeBytes != size || o.SHA256 != sum {
		return "", domain.ErrStateConflict
	}
	c.objects[to] = o
	return "", nil
}

func (c *claims) at(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(u.Path, "/")
}

type fixedAuthority map[domain.Caller]*domain.Rights

func (f fixedAuthority) Rights(_ context.Context, by domain.Caller, _ *domain.Mailbox) (domain.Rights, bool, error) {
	if r := f[by]; r != nil {
		all := *r
		// As the policy does: nothing without reading.
		if !all.Read {
			return domain.Rights{}, false, nil
		}
		all.SeeDraft = all.Draft || all.Approve
		return all, false, nil
	}
	return domain.Rights{}, false, nil
}

// sceneAuthority is the authority of a scenario with a mailbox of its own.
type sceneAuthority struct {
	fixedAuthority
	stale bool
}

func (a *sceneAuthority) AgentActive(id string) bool {
	return !a.stale && a.fixedAuthority[domain.Caller{Kind: domain.KindAgent, ID: id}] != nil
}

func (a *sceneAuthority) Rights(ctx context.Context, by domain.Caller, m *domain.Mailbox) (domain.Rights, bool, error) {
	// What an agent may do in a person's mailbox, its owner has granted it by name.
	if by.Kind == domain.KindAgent && (a.stale || m.Class != domain.MailboxHuman && (m.Class != domain.MailboxAgent || m.AssignedAgentID != by.ID)) {
		return domain.Rights{}, a.stale, nil
	}
	return a.fixedAuthority.Rights(ctx, by, m)
}

func (fixedAuthority) AgentActive(string) bool { return false }

// answers is a provider that takes everything, or only what a step says.
type answers struct {
	accepted *[]string // of the next calls; for the others it doesn't answer
	later    domain.SubmitResult
	key      string
	calls    [][]string
}

func (*answers) Adapter() domain.AdapterKind      { return domain.AdapterResend }
func (*answers) IdempotencyWindow() time.Duration { return time.Hour }
func (p *answers) Submit(_ context.Context, _ domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error) {
	var to []string
	out := domain.SubmitResult{ProviderMessageID: "synthetic", Recipients: map[string]domain.RecipientState{}}
	for _, r := range m.Recipients {
		to = append(to, r.Address)
		if p.accepted != nil && !slices.Contains(*p.accepted, r.Address) {
			out.Recipients[r.Address] = domain.RecipientQueued
		}
	}
	p.calls, p.key = append(p.calls, to), m.IdempotencyKey
	// Until a step says more, nobody knows about the others.
	p.later = domain.SubmitResult{ProviderMessageID: "synthetic", Recipients: maps.Clone(out.Recipients)}
	if p.accepted != nil && len(*p.accepted) == 0 {
		p.later.Recipients = map[string]domain.RecipientState{}
		for _, a := range to {
			p.later.Recipients[a] = domain.RecipientQueued
		}
	}
	if p.accepted != nil && len(*p.accepted) == 0 {
		return domain.SubmitResult{}, context.DeadlineExceeded
	}
	return out, nil
}

func (p *answers) FindSubmission(context.Context, domain.Account, string) (domain.SubmitResult, string, error) {
	return p.later, p.key, nil
}

type anySecret struct{}

func (anySecret) Resolve(context.Context, string) (domain.Secret, error) {
	return domain.NewSecret("synthetic"), nil
}

func fromActor(m *commonv1.ActorRef) domain.Actor {
	if m == nil {
		return domain.Actor{}
	}
	return domain.Actor{Kind: domain.Kind(m.Kind), ID: m.Id + m.Subject, Issuer: m.GetIssuer()}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Helper()
		t.Fatal(err)
	}
}

// scene is one scenario against a real database. ids has the real ID, or snapshot
// hash, for each in the vectors.
type scene struct {
	*testing.T
	*sqlstore.Store
	mail    *app.Mail
	sender  *app.Dispatcher
	objects *claims
	ids     map[string]string
	uploads map[string]string
	connID  string
	sending *app.SendAuthorizations
	out     *answers
	raw     *sql.DB
	now     time.Time
}

func (s *scene) real(raw []byte) []byte {
	pairs := []string{}
	for v, r := range s.ids {
		pairs = append(pairs, `"`+v+`"`, `"`+r+`"`)
	}
	return []byte(strings.NewReplacer(pairs...).Replace(string(raw)))
}

// learn pairs the IDs in an answer with those that the vector has there.
func (s *scene) learn(id string, pairs ...string) {
	s.Helper()
	for i := 0; i < len(pairs); i += 2 {
		want, got := pairs[i], pairs[i+1]
		if want == "" && got == "" {
			continue
		}
		known, ok := s.ids[want]
		if !ok && !slices.Contains(slices.Collect(maps.Values(s.ids)), got) {
			s.ids[want] = got
			continue
		}
		if known != got {
			s.Errorf("%s: %q is %q, but was %q", id, want, got, known)
		}
	}
}

func (s *scene) sameDraft(id string, d domain.Draft, raw []byte) {
	s.Helper()
	got, want := toDraft(d), read(s.T, raw, &uplinkv1.Draft{})
	s.learn(id, want.SnapshotHash, got.SnapshotHash)
	want = read(s.T, s.real(raw), &uplinkv1.Draft{})
	got.CreatedAt, got.UpdatedAt, want.CreatedAt, want.UpdatedAt = nil, nil, nil, nil
	if want.Author == nil {
		want.Author = &commonv1.ActorRef{}
	}
	same(s.T, id, got, want)
}

func (s *scene) sameSubmission(id string, sub domain.Submission, raw []byte) {
	s.Helper()
	got, want := toSubmission(sub), read(s.T, raw, &uplinkv1.Submission{})
	s.learn(id, want.Id, got.Id)
	want = read(s.T, s.real(raw), &uplinkv1.Submission{})
	if want.DeliveryId == "" {
		got.DeliveryId = ""
	}
	if got.State != uplinkv1.SubmissionState_SUBMISSION_STATE_QUEUED && got.Revision > want.Revision {
		got.Revision = want.Revision // DISPATCHING, which the vectors skip, was one too
	}
	for _, m := range []*uplinkv1.Submission{got, want} {
		m.CreatedAt, m.UpdatedAt = nil, nil
		for _, r := range m.Recipients {
			r.UpdatedAt = nil
		}
	}
	same(s.T, id, got, want)
}

func newScene(t *testing.T, db string, v mailVectors, auth app.AgentAuthority, box domain.Mailbox) *scene {
	ctx := t.Context()
	store, err := sqlstore.Open(ctx, db)
	check(t, err)
	t.Cleanup(func() { _ = store.Close() })
	c, err := store.CreateConnection(ctx, domain.ProviderConnection{Name: "Main", Adapter: domain.AdapterResend, CredentialRef: "mail-main", Enabled: true})
	check(t, err)
	parsed, err := domain.NewMailDomain("example.com", c.ID, "")
	check(t, err)
	d, err := store.CreateDomain(ctx, parsed)
	check(t, err)
	_, err = store.UpdateDomain(ctx, d.ID, func(d domain.MailDomain) (domain.MailDomain, error) {
		return d.Checked(domain.Outbound, c.ID, d.Outbound.Revision, domain.DomainCheck{Status: domain.StatusVerified}, time.Now()), nil
	})
	check(t, err)
	class := box.Class
	box.Class = cmp.Or(class, domain.MailboxAgent)
	m, err := store.CreateMailbox(ctx, box)
	check(t, err)
	s := &scene{T: t, Store: store, objects: &claims{objects: map[string]domain.StoredObject{}}, ids: map[string]string{"mbx_dev": m.ID}, uploads: map[string]string{}, connID: c.ID, out: &answers{}, now: time.Now()}
	s.open(db)
	if class == "" {
		s.classless(db, m.ID)
	}
	other, err := store.CreateMailbox(ctx, domain.Mailbox{Name: "Other", Class: domain.MailboxHuman})
	check(t, err)
	s.ids["mbx_other"] = other.ID
	for id, i := range v.Drafts.Identities {
		made, err := store.CreateSender(ctx, domain.SenderIdentity{DomainID: d.ID, Address: i.Address, DisplayName: i.DisplayName, ReplyToAddress: i.ReplyTo, MailboxID: m.ID, Enabled: true})
		check(t, err)
		s.ids[id] = made.ID
	}
	adapters := domain.ProviderRegistry{domain.AdapterResend: s.out}
	now, pages := func() time.Time { return s.now }, app.NewPager([]byte("synthetic"), time.Now)
	s.mail = app.NewMail(app.MailStores{Mailboxes: store, Deliveries: store, Drafts: store, Submissions: store, Garbage: store}, auth, s.objects, mailhtml.Reader{}, adapters,
		pages, now, func() {})
	s.sender = app.NewDispatcher(store, auth, adapters, anySecret{}, s.objects, mailhtml.Reader{}, now)
	s.sending = app.NewSendAuthorizations(app.SendAuthorizationStores{Mailboxes: store, Authorizations: store}, auth, pages, now)
	return s
}

// open connects to the database beside the store.
func (s *scene) open(db string) {
	s.Helper()
	driver, dsn := "sqlite", "file:"+db+"?_pragma=busy_timeout(5000)"
	if sqlstore.IsPostgres(db) {
		driver, dsn = "pgx", db
	}
	var err error
	s.raw, err = sql.Open(driver, dsn)
	check(s.T, err)
	s.Cleanup(func() { _ = s.raw.Close() })
}

// classless takes the class of a mailbox away. The database doesn't take that,
// unless it is told to.
func (s *scene) classless(db, mailbox string) {
	s.Helper()
	s.raw.SetMaxOpenConns(1)
	if sqlstore.IsPostgres(db) {
		s.exec(`ALTER TABLE mailboxes DROP CONSTRAINT mailboxes_class_check, DROP CONSTRAINT mailboxes_check`)
	} else {
		s.exec(`PRAGMA ignore_check_constraints = ON`)
	}
	s.exec(`UPDATE mailboxes SET class = '' WHERE id = ?`, mailbox)
}

func (s *scene) exec(query string, args ...any) {
	s.Helper()
	for _, a := range args { // the drivers differ in their placeholders
		query = strings.Replace(query, "?", "'"+strings.ReplaceAll(fmt.Sprint(a), "'", "")+"'", 1)
	}
	_, err := s.raw.ExecContext(s.Context(), query)
	check(s.T, err)
}

// authorized puts the authorizations of a scenario into the database, also those
// that Uplink would never make.
func (s *scene) authorized(c scenario) {
	s.Helper()
	var all []*uplinkv1.AgentSendAuthorization
	for _, raw := range c.Authorizations {
		id := read(s.T, raw, &uplinkv1.AgentSendAuthorization{}).Id
		m := read(s.T, s.real(raw), &uplinkv1.AgentSendAuthorization{})
		a, err := s.CreateSendAuthorization(s.Context(), domain.SendAuthorization{MailboxID: m.MailboxId, AgentID: m.AgentId, SenderIdentityID: m.SenderIdentityId, ReplyTo: m.ReplyToAddress,
			Recipients: sendRecipients(m.Recipients), Limits: sendLimits(m.Limits), AuthorizedBy: fromActor(m.AuthorizedBy)}, func(domain.Mailbox, domain.SenderIdentity) error { return nil })
		check(s.T, err)
		s.exec(`UPDATE agent_send_authorizations SET state = 'REVOKED' WHERE id = ?`, a.ID) // for the next one
		s.ids[id], m.Id = a.ID, a.ID
		all = append(all, m)
		hour, day, _ := domain.Windows(s.now)
		for period, w := range map[string]struct {
			start time.Time
			used  string
		}{"hour": {hour, c.Used.Hourly}, "day": {day, c.Used.Daily}} {
			if w.used != "" {
				s.exec(`INSERT INTO quota_usage (owner, period, starts_at, used) VALUES (?, ?, ?, ?)`, "authorization:"+a.ID, period, w.start.UnixMilli(), w.used)
			}
		}
	}
	for _, m := range all {
		state := ""
		if m.State != 0 {
			state = enumName[string](m.State, prefixAuthorization)
		}
		s.exec(`UPDATE agent_send_authorizations SET state = ? WHERE id = ?`, state, m.Id)
	}
}

func (s *scene) sameAuthorization(id string, a domain.SendAuthorization, raw []byte) {
	s.Helper()
	got, want := toAuthorization(a), read(s.T, raw, &uplinkv1.AgentSendAuthorization{})
	s.learn(id, want.Id, got.Id)
	want = read(s.T, s.real(raw), &uplinkv1.AgentSendAuthorization{})
	if (got.RevokedAt == nil) != (want.RevokedAt == nil) || got.CreatedAt == nil || got.UpdatedAt == nil {
		s.Errorf("%s: the times are %v", id, got)
	}
	for _, m := range []*uplinkv1.AgentSendAuthorization{got, want} {
		m.CreatedAt, m.UpdatedAt, m.RevokedAt = nil, nil, nil
	}
	same(s.T, id, got, want)
}

// only returns the one submission of the scenario.
func (s *scene) only(id string) domain.Submission {
	s.Helper()
	all, err := s.Submissions(s.Context(), s.ids["mbx_dev"], "", domain.Page{Limit: 9})
	check(s.T, err)
	if len(all) != 1 {
		s.Fatalf("%s: %d submissions", id, len(all))
	}
	return all[0]
}

// due makes the outbox entry due, if there still is one.
func (s *scene) due(id string) {
	s.Helper()
	if err := s.RetryOutbox(s.Context(), id, s.now.Add(-time.Second)); err != nil && !errors.Is(err, domain.ErrNotFound) {
		s.Fatal(err)
	}
}

func (s *scene) do(id string, st step, auth *sceneAuthority, callers map[string]domain.Caller) {
	s.Helper()
	ctx, by, box, draft := s.Context(), callers[st.Caller], s.ids["mbx_dev"], s.ids["drf_1"]
	attachment := s.ids[st.AttachmentID]
	request := s.real(st.Request)
	var (
		d    domain.Draft
		sub  domain.Submission
		err  error
		have bool // whether d is an answer
	)
	switch st.Op {
	case "get":
		d, err = s.mail.Draft(ctx, by, box, draft)
	case "update":
		m := read(s.T, request, &uplinkv1.UpdateDraftRequest{})
		d, err = s.mail.UpdateDraft(ctx, by, box, draft, m.ExpectedRevision, draftContent(m))
		have = true
	case "delete":
		err = s.mail.DeleteDraft(ctx, by, box, draft, read(s.T, request, &uplinkv1.DeleteDraftRequest{}).ExpectedRevision)
	case "request_review":
		m := read(s.T, request, &uplinkv1.RequestDraftReviewRequest{})
		d, err = s.mail.RequestReview(ctx, by, box, draft, m.ExpectedRevision, m.ExpectedSnapshotHash)
		have = true
	case "submit":
		if st.Error == "confirmation_required" {
			return // Uplink asks nobody to confirm: TestHumanDraftSendsDirectlyWithoutConfirmCeremony
		}
		m := read(s.T, request, &uplinkv1.SubmitDraftRequest{})
		sub, err = s.mail.Submit(ctx, by, box, draft, app.SubmitDraft{ExpectedRevision: m.ExpectedRevision, SnapshotHash: m.ExpectedSnapshotHash, IdempotencyKey: m.IdempotencyKey})
		if err == nil {
			s.sameSubmission(id, sub, st.Submission)
			d, err = s.Draft(ctx, box, draft)
			have = true
		}
	case "upload_intent":
		m := read(s.T, request, &uplinkv1.CreateDraftAttachmentUploadIntentRequest{})
		var u domain.UploadIntent
		var signed domain.SignedUpload
		u, signed, err = s.mail.UploadIntent(ctx, by, box, draft, m.ExpectedRevision, domain.StoredObject{Filename: m.Filename, MediaType: m.MediaType, SizeBytes: m.SizeBytes, SHA256: m.Sha256})
		if err == nil {
			s.ids[st.AttachmentID], s.uploads[st.AttachmentID] = u.AttachmentID, s.objects.at(s.T, signed.URL)
		}
	case "put":
		var size int64
		_, err = fmt.Sscan(st.SizeBytes, &size)
		s.objects.objects[s.uploads[st.AttachmentID]] = domain.StoredObject{SizeBytes: size, SHA256: st.SHA256}
	case "finalize":
		d, err = s.mail.Finalize(ctx, by, box, draft, attachment, read(s.T, request, &uplinkv1.FinalizeDraftAttachmentRequest{}).ExpectedRevision)
		have = st.Draft != nil
	case "delete_attachment":
		d, err = s.mail.DeleteAttachment(ctx, by, box, draft, attachment, read(s.T, request, &uplinkv1.DeleteDraftAttachmentRequest{}).ExpectedRevision)
		have = true
	case "download_link":
		var l app.Link
		if l, err = s.mail.DraftLink(ctx, by, box, draft, attachment); err == nil && s.objects.objects[s.objects.at(s.T, l.URL)].SHA256 != st.StoredSHA256 {
			s.Errorf("%s: the link has other bytes", id)
		}
	case "identity":
		var i vectorIdentity
		check(s.T, json.Unmarshal(st.Identity, &i))
		_, err = s.UpdateSender(ctx, s.ids[st.IdentityID], func(was domain.SenderIdentity) (domain.SenderIdentity, bool, error) {
			return was.Patched(domain.SenderPatch{ExpectedRevision: was.Revision, DisplayName: &i.DisplayName, ReplyToAddress: &i.ReplyTo})
		})
		check(s.T, err)
		d, err = s.Draft(ctx, box, draft)
		have = true
	case "revoke":
		if st.Right == "active" {
			delete(auth.fixedAuthority, by)
			break
		}
		r := auth.fixedAuthority[by]
		*map[string]*bool{"read": &r.Read, "draft": &r.Draft, "send": &r.Send, "approve": &r.Approve, "authorize": &r.Authorize}[st.Right] = false
	case "submit_authorized":
		var m uplinkv1.SubmitAuthorizedDraftRequest
		if err = readBody(post(request), &m); err == nil {
			sub, err = s.mail.SubmitAuthorized(ctx, by, box, draft, authorizedSubmit(&m))
		}
		if err == nil {
			if st.Submission != nil {
				s.sameSubmission(id, sub, st.Submission)
			}
			d, err = s.Draft(ctx, box, draft)
			have = st.Draft != nil
		}
	case "authorize", "update_authorization", "revoke_authorization":
		var a domain.SendAuthorization
		var made uplinkv1.CreateAgentSendAuthorizationRequest
		var change uplinkv1.UpdateAgentSendAuthorizationRequest
		var end uplinkv1.RevokeAgentSendAuthorizationRequest
		one := s.ids["asa_1"]
		switch st.Op {
		case "authorize":
			if err = readBody(post(request), &made); err == nil {
				a, err = s.sending.Create(ctx, by, newAuthorization(box, &made))
			}
		case "update_authorization":
			if err = readBody(post(request), &change); err == nil {
				a, err = s.sending.Update(ctx, by, box, one, authorizationChange(&change))
			}
		default:
			if err = readBody(post(request), &end); err == nil {
				a, err = s.sending.Revoke(ctx, by, box, one, end.ExpectedRevision)
			}
		}
		if err == nil {
			s.sameAuthorization(id, a, st.Authorization)
		}
	case "usage":
		want := read(s.T, s.real(st.Usage), &uplinkv1.AgentSendAuthorizationUsage{})
		used, usageErr := s.SendAuthorizationUsage(ctx, want.AuthorizationId, s.now)
		check(s.T, usageErr)
		if used.Hour != want.GetHourlyUsed() || used.Day != want.GetDailyUsed() {
			s.Errorf("%s: %+v, want %v", id, used, want)
		}
	case "dispatch":
		before, calls := s.only(id), len(s.out.calls)
		s.due(before.ID)
		s.out.accepted, auth.stale = st.Accepted, st.DirectoryStale
		err = s.sender.Once(ctx)
		if auth.stale = false; st.Accepted == nil {
			check(s.T, err)
		}
		err = nil
		sub = s.only(id)
		if before.State == domain.SubmissionReconciling && (len(s.out.calls) != calls || sub.Revision != before.Revision) {
			s.Errorf("%s: %d more calls, and revision %d after %d", id, len(s.out.calls)-calls, sub.Revision, before.Revision)
		}
		if len(s.out.calls) > calls {
			var open []string
			for _, r := range before.Recipients {
				if r.State == domain.RecipientQueued {
					open = append(open, r.Address)
				}
			}
			if !slices.Equal(s.out.calls[calls], open) {
				s.Errorf("%s: sent to %v, but %v waited", id, s.out.calls[calls], open)
			}
		}
		s.sameSubmission(id, sub, st.Submission)
	case "reconcile":
		s.out.later = domain.SubmitResult{ProviderMessageID: "synthetic", NotTaken: st.NotTaken, Recipients: map[string]domain.RecipientState{}}
		for _, r := range s.only(id).Recipients {
			if st.Accepted == nil || !slices.Contains(*st.Accepted, r.Address) {
				s.out.later.Recipients[r.Address] = domain.RecipientQueued
			}
		}
		var known bool
		known, err = s.sender.Observe(ctx, domain.ProviderConnection{ID: s.connID, Adapter: domain.AdapterResend}, domain.DeliveryEvent{ProviderMessageID: "synthetic", IdempotencyKey: s.out.key})
		if !known {
			s.Errorf("%s: the event is of nothing", id)
		}
		s.sameSubmission(id, s.only(id), st.Submission)
	default:
		s.Fatalf("%s: op %s", id, st.Op)
	}
	if code(err) != st.Error {
		s.Fatalf("%s: got %v, want %q", id, err, st.Error)
	}
	if err == nil && have {
		s.sameDraft(id, d, st.Draft)
	}
}

func TestDraftScenarios(t *testing.T) {
	t.Parallel()
	v := loadMail(t)
	for _, c := range v.Drafts.Scenarios {
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			dbtest.Each(t, func(t *testing.T, db string) {
				auth, callers := &sceneAuthority{fixedAuthority: fixedAuthority{}}, map[string]domain.Caller{}
				for name, who := range v.Drafts.Callers {
					callers[name] = domain.Caller(fromActor(read(t, who.Actor, &commonv1.ActorRef{})))
					// An agent has the same rights by any name: all that it was ever given.
					r := auth.fixedAuthority[callers[name]]
					if r == nil {
						r = &domain.Rights{}
						auth.fixedAuthority[callers[name]] = r
					}
					all := c.Mailbox != nil
					r.Read, r.Draft = r.Read || who.Read, r.Draft || who.Draft
					if callers[name].Kind == domain.KindUser || all {
						r.Send, r.Approve, r.Authorize = r.Send || who.Send, r.Approve || who.Approve, r.Authorize || who.Authorize
					}
				}
				box := domain.Mailbox{Name: "Dev", Class: domain.MailboxHuman}
				var authority app.AgentAuthority = auth.fixedAuthority
				if c.Mailbox != nil {
					authority, box = auth, fromMailbox(read(t, c.Mailbox, &uplinkv1.Mailbox{}))
				}
				s := newScene(t, db, v, authority, box)
				s.authorized(c)
				answered, err := s.Deliver(t.Context(), domain.MessageContent{Subject: "Plans"}, []domain.Delivery{{MailboxID: s.ids["mbx_dev"], Direction: domain.Inbound, Folder: domain.FolderInbox}})
				check(t, err)
				s.ids["dlv_1"] = answered[0].ID
				start := read(t, s.real(c.Draft), &uplinkv1.Draft{})
				if i := v.Drafts.Identities["snd_1"]; len(start.ReplyTo) == 1 && start.ReplyTo[0].Address == i.ReplyTo {
					start.ReplyTo = nil // it comes from the identity
				}
				d, err := s.CreateDraft(t.Context(), domain.Draft{MailboxID: start.MailboxId, Author: fromActor(start.Author)}.With(draftContent(start)))
				check(t, err)
				if start.Revision > 1 {
					d, err = s.UpdateDraft(t.Context(), start.MailboxId, d.ID, func(d domain.Draft) (domain.Draft, error) {
						d.Status, d.Revision = enumName[domain.DraftStatus](start.Status, prefixDraft), start.Revision
						return d, nil
					})
					check(t, err)
				}
				s.ids["drf_1"] = d.ID
				s.sameDraft("start", d, c.Draft)
				for i, st := range c.Steps {
					s.do(fmt.Sprintf("step %d, %s by %s", i+1, st.Op, st.Caller), st, auth, callers)
				}
			})
		})
	}
	if len(v.Drafts.Scenarios) < 52 {
		t.Error("scenarios are missing")
	}
}

func TestSendChoices(t *testing.T) {
	v := loadMail(t)
	for _, c := range v.SendChoices {
		var m uplinkv1.CreateAgentSendAuthorizationRequest
		err := readBody(post(c.Body), &m)
		a := newAuthorization("mbx_dev", &m)
		if err == nil {
			err = a.Validate()
		}
		if (err == nil) != c.Valid || err != nil && code(err) != "invalid_request" {
			t.Errorf("%s: %v", c.ID, err)
		}
		if c.Canonical == nil {
			continue
		}
		var want map[string]any
		check(t, json.Unmarshal(c.Canonical, &want))
		if fmt.Sprint(want["reply_to_address"]) != a.ReplyTo || fmt.Sprint(want["allowed_addresses"]) != fmt.Sprint(a.Recipients.Allowed) {
			t.Errorf("%s: %+v, want %v", c.ID, a, want)
		}
	}
	if len(v.SendChoices) < 40 {
		t.Error("choices are missing")
	}
}

// fixedToken signs everyone in as one caller.
type fixedToken struct{ domain.Caller }

func (f fixedToken) Verify(string) (domain.Caller, error) { return f.Caller, nil }

func TestSubmitAnswers(t *testing.T) {
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		by := domain.Caller{Kind: domain.KindUser, ID: "sub_ann", Issuer: "https://id.example.com"}
		s := newScene(t, db, loadMail(t), fixedAuthority{by: {Read: true, Draft: true, Send: true}}, domain.Mailbox{Name: "Dev", Class: domain.MailboxHuman})
		d, err := s.mail.CreateDraft(t.Context(), by, s.ids["mbx_dev"], domain.DraftContent{SenderIdentityID: s.ids["snd_1"], To: []domain.EmailAddress{{Address: "kim@example.org"}}})
		check(t, err)
		h := (&API{Mail: s.mail, Tokens: fixedToken{by}, MaxBody: 1 << 16, UI: fstest.MapFS{}}).Server("", nil).Handler
		call := func(method, path, body string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, "/v1/mailboxes/"+d.MailboxID+path, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer x")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		}
		body := fmt.Sprintf(`{"expected_revision":"1","expected_snapshot_hash":%q,"confirm":true,"idempotency_key":"k"}`, d.SnapshotHash())
		first, again := call("POST", "/drafts/"+d.ID+"/submit", body), call("POST", "/drafts/"+d.ID+"/submit", body)
		if first.Code != 202 || again.Code != 202 || first.Body.String() != again.Body.String() {
			t.Errorf("%d %s, then %d %s", first.Code, first.Body, again.Code, again.Body)
		}
		if w := call("POST", "/drafts/"+d.ID+"/submit", strings.Replace(body, `"k"`, `"other"`, 1)); w.Code != 409 || !strings.Contains(w.Body.String(), "state_conflict") {
			t.Errorf("another key: %d %s", w.Code, w.Body)
		}
		check(t, s.sender.Once(t.Context()))
		sub := read(t, first.Body.Bytes(), &uplinkv1.Submission{})
		if w := call("GET", "/submissions/"+sub.Id, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "SUBMISSION_STATE_ACCEPTED") || strings.Contains(w.Body.String(), "synthetic") {
			t.Errorf("%d %s", w.Code, w.Body) // with the provider's own ID
		}
	})
}

func TestHumanDraftSendsDirectlyWithoutConfirmCeremony(t *testing.T) {
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		ann := domain.Caller{Kind: domain.KindUser, ID: "sub_ann", Issuer: "https://id.example.com"}
		ben := domain.Caller{Kind: domain.KindUser, ID: "sub_ben", Issuer: "https://id.example.com"}
		robot := domain.Caller{Kind: domain.KindAgent, ID: "agt_dev"}
		s := newScene(t, db, loadMail(t), fixedAuthority{ann: {Read: true, Draft: true, Send: true, Approve: true}, ben: {Read: true, Draft: true, Send: true},
			robot: {Read: true, Draft: true}}, domain.Mailbox{Name: "Dev", Class: domain.MailboxHuman})
		draft := func(by domain.Caller) domain.Draft {
			t.Helper()
			d, err := s.mail.CreateDraft(t.Context(), by, s.ids["mbx_dev"], domain.DraftContent{SenderIdentityID: s.ids["snd_1"], To: []domain.EmailAddress{{Address: "kim@example.org"}}})
			check(t, err)
			return d
		}
		submit := func(by domain.Caller, d domain.Draft, want int, code, body string) string {
			t.Helper()
			h := (&API{Mail: s.mail, Tokens: fixedToken{by}, MaxBody: 1 << 16, UI: fstest.MapFS{}}).Server("", nil).Handler
			r := httptest.NewRequest("POST", "/v1/mailboxes/"+d.MailboxID+"/drafts/"+d.ID+"/submit", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer x")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != want || !strings.Contains(w.Body.String(), code) {
				t.Errorf("%s: %d %s, want %d %s", body, w.Code, w.Body, want, code)
			}
			return w.Body.String()
		}

		// A person's draft goes out at once, whatever is said about confirming.
		for _, confirm := range []string{"", `,"confirm":false`, `,"confirm":true`} {
			d := draft(ann)
			body := fmt.Sprintf(`{"expected_revision":"1","expected_snapshot_hash":%q,"idempotency_key":"k"%s}`, d.SnapshotHash(), confirm)
			submit(ann, d, 409, "snapshot_conflict", strings.Replace(body, d.SnapshotHash(), strings.Repeat("0", 64), 1))
			submit(ann, d, 409, "revision_conflict", strings.Replace(body, `"1"`, `"2"`, 1))
			if first := submit(ann, d, 202, "", body); first != submit(ann, d, 202, "", body) {
				t.Error("a repeat is another submission")
			}
		}
		// The revision alone says what is sent, too.
		d := draft(ann)
		submit(ann, d, 409, "revision_conflict", `{"expected_revision":"2","idempotency_key":"k"}`)
		first := submit(ann, d, 202, "", `{"expected_revision":"1","idempotency_key":"k"}`)
		if sub := read(t, []byte(first), &uplinkv1.Submission{}); sub.SnapshotHash != d.SnapshotHash() {
			t.Errorf("%v", sub)
		}
		if submit(ann, d, 202, "", `{"expected_revision":"1","idempotency_key":"k"}`) != first {
			t.Error("a repeat is another submission")
		}

		// An agent's draft still needs its review, and somebody who may approve it.
		d = draft(robot)
		body := func() string {
			return fmt.Sprintf(`{"expected_revision":"%d","expected_snapshot_hash":%q,"idempotency_key":"k"}`, d.Revision, d.SnapshotHash())
		}
		submit(ann, d, 409, "state_conflict", body())
		var err error
		d, err = s.mail.RequestReview(t.Context(), robot, d.MailboxID, d.ID, d.Revision, d.SnapshotHash())
		check(t, err)
		submit(robot, d, 403, "permission_denied", body())
		submit(ben, d, 403, "permission_denied", body())
		submit(ann, d, 400, "invalid_request", fmt.Sprintf(`{"expected_revision":"%d","idempotency_key":"k"}`, d.Revision)) // approves what it doesn't name
		submit(ann, d, 202, "approved_by", body())
	})
}

func TestDeliveryRoutes(t *testing.T) {
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		by := domain.Caller{Kind: domain.KindUser, ID: "sub_ann"}
		auth := fixedAuthority{by: {Read: true}}
		s := newScene(t, db, loadMail(t), auth, domain.Mailbox{Name: "Dev", Class: domain.MailboxHuman})
		check(t, s.ExpectObject(t.Context(), "objects/a", time.Now().Add(time.Hour)))
		made, err := s.Deliver(t.Context(), domain.MessageContent{Subject: "Plans", BodyText: "Hello,\r\n\r\n  it's\there. " + strings.Repeat("é", 2000), SPF: "softfail",
			Attachments: []domain.StoredObject{{ObjectKey: "objects/a", Filename: "a.txt", MediaType: "text/plain", SizeBytes: 1, SHA256: strings.Repeat("a", 64)}}},
			[]domain.Delivery{{MailboxID: s.ids["mbx_dev"], Direction: domain.Inbound, Folder: domain.FolderInbox}})
		check(t, err)
		path := "/v1/mailboxes/" + s.ids["mbx_dev"] + "/deliveries"
		one := path + "/" + made[0].ID
		link := one + "/attachments/" + made[0].Attachments[0].ID + "/download-link"
		h := (&API{Mail: s.mail, Tokens: fixedToken{by}, MaxBody: 1 << 16, UI: fstest.MapFS{}}).Server("", nil).Handler
		call(t, h, 200, "GET", path+"?q=plans&folder=DELIVERY_FOLDER_INBOX&unread_only=true", "", made[0].ID, `"snippet":"Hello,it'shere.`+strings.Repeat("é", 142)+`"`)
		call(t, h, 200, "GET", path+"?starred_only=false", "", made[0].ID)
		call(t, h, 200, "GET", one, "", "MAIL_AUTH_RESULT_SOFT_FAIL")
		call(t, h, 200, "PATCH", one, `{"expected_revision":"1","is_read":true,"folder":"DELIVERY_FOLDER_ARCHIVE","add_labels":["later"]}`, `"later"`, "DELIVERY_FOLDER_ARCHIVE")
		call(t, h, 409, "PATCH", one, `{"expected_revision":"1","is_read":false}`, "revision_conflict")
		call(t, h, 400, "PATCH", one, `{"expected_revision":"2","folder":"DELIVERY_FOLDER_SENT"}`, "invalid_request")
		call(t, h, 400, "PATCH", one, `{"expected_revision":"2","folder":"DELIVERY_FOLDER_UNSPECIFIED"}`, "invalid_request")
		call(t, h, 400, "PATCH", one, `{"expected_revision":"2","subject":"Other"}`, "invalid_request")
		call(t, h, 400, "GET", path+"?mailbox=x", "", "invalid_request")
		call(t, h, 200, "POST", link, "", "https://objects.example/objects/a", "expires_at")
		auth[by].Read = false
		call(t, h, 404, "POST", link, "", "not_found")
		call(t, h, 404, "PATCH", one, `{"expected_revision":"2","is_read":false}`, "not_found")
	})
}

// call asks a handler as one caller does, and checks the answer.
func call(t *testing.T, h http.Handler, want int, method, path, body string, has ...string) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer x")
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Errorf("%s %s %s: %d %s, want %d", method, path, body, w.Code, w.Body, want)
	}
	for _, part := range has {
		if !strings.Contains(strings.ReplaceAll(w.Body.String(), " ", ""), part) {
			t.Errorf("%s %s: %s isn't in %s", method, path, part, w.Body)
		}
	}
}

func TestSendAuthorizationRoutes(t *testing.T) {
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		by, agent := domain.Caller{Kind: domain.KindUser, ID: "sub_ann"}, domain.Caller{Kind: domain.KindAgent, ID: "agt_dev"}
		auth := &sceneAuthority{fixedAuthority: fixedAuthority{by: {Read: true, Authorize: true}, agent: {Read: true, Draft: true}}}
		s := newScene(t, db, loadMail(t), auth, domain.Mailbox{Name: "Dev", Class: domain.MailboxAgent, AssignedAgentID: agent.ID})
		person := (&API{Mail: s.mail, Sending: s.sending, Tokens: fixedToken{by}, MaxBody: 1 << 16, UI: fstest.MapFS{}}).Server("", nil).Handler
		robot := (&API{Mail: s.mail, Sending: s.sending, Tokens: fixedToken{agent}, MaxBody: 1 << 16, UI: fstest.MapFS{}}).Server("", nil).Handler
		path := "/v1/mailboxes/" + s.ids["mbx_dev"] + "/send-authorizations"
		choice := `"reply_to_address":"help@example.com","recipients":{"mode":"AGENT_SEND_RECIPIENT_MODE_ANY"},"limits":`
		body := `{"agent_id":"agt_dev","sender_identity_id":"` + s.ids["snd_1"] + `",` + choice + `{"mode":"AGENT_SEND_LIMIT_MODE_LIMITED","hourly_recipient_limit":"5"}}`
		call(t, robot, 403, "POST", path, body, "permission_denied")
		call(t, person, 201, "POST", path, body, `"revision":"1"`)
		call(t, person, 409, "POST", path, body)
		all, err := s.SendAuthorizations(t.Context(), domain.SendAuthorizationFilter{MailboxID: s.ids["mbx_dev"]}, domain.Page{Limit: 9})
		check(t, err)
		if len(all) != 1 {
			t.Fatalf("%d authorizations", len(all))
		}
		one := path + "/" + all[0].ID
		for _, h := range []http.Handler{person, robot} {
			call(t, h, 200, "GET", path+"?state=AGENT_SEND_AUTHORIZATION_STATE_ACTIVE&page_size=5", "", all[0].ID)
			call(t, h, 200, "GET", one, "", all[0].ID)
			call(t, h, 200, "GET", one+"/usage", "", `"hourly_used":"0"`)
			call(t, h, 400, "GET", path+"?mode=x", "", "invalid_request")
			call(t, h, 404, "GET", path+"/asa_none", "", "not_found")
		}
		call(t, robot, 403, "PUT", one, `{"expected_revision":"1",`+choice+`{"mode":"AGENT_SEND_LIMIT_MODE_UNLIMITED"}}`, "permission_denied")
		call(t, person, 200, "PUT", one, `{"expected_revision":"1",`+choice+`{"mode":"AGENT_SEND_LIMIT_MODE_UNLIMITED"}}`, `"revision":"2"`)
		call(t, person, 409, "PUT", one, `{"expected_revision":"1",`+choice+`{"mode":"AGENT_SEND_LIMIT_MODE_UNLIMITED"}}`, "revision_conflict")
		call(t, robot, 403, "POST", one+"/revoke", `{"expected_revision":"2"}`, "permission_denied")
		call(t, person, 200, "POST", one+"/revoke", `{"expected_revision":"2"}`, "REVOKED")
		call(t, robot, 404, "GET", one, "", "not_found")
		call(t, robot, 404, "POST", "/v1/mailboxes/"+s.ids["mbx_dev"]+"/drafts/drf_none/submit-authorized",
			`{"expected_revision":"1","expected_snapshot_hash":"`+strings.Repeat("a", 64)+`","authorization_id":"`+all[0].ID+`","expected_authorization_revision":"2","idempotency_key":"key"}`, "not_found")
	})
}

// ---- Bodies

func fromSpans(in []*uplinkv1.BodySpan) (out []domain.BodySpan, ok bool) {
	for _, s := range in {
		switch x := s.Span.(type) {
		case *uplinkv1.BodySpan_Text:
			out = append(out, domain.BodySpan{Text: x.Text})
		case *uplinkv1.BodySpan_Link:
			if x.Link.Href == "" {
				return nil, false
			}
			out = append(out, domain.BodySpan{Text: x.Link.Text, Href: x.Link.Href})
		case *uplinkv1.BodySpan_Emphasis:
			inner, ok := fromSpans(x.Emphasis.Spans)
			if !ok {
				return nil, false
			}
			out = append(out, domain.BodySpan{Strong: x.Emphasis.Strong, Emphasis: inner})
		default:
			return nil, false
		}
	}
	return out, true
}

// fromBlocks is false for what the types of the domain can't even say.
func fromBlocks(in []*uplinkv1.BodyBlock) (out []domain.BodyBlock, ok bool) {
	for _, b := range in {
		var one domain.BodyBlock
		switch x := b.Block.(type) {
		case *uplinkv1.BodyBlock_Paragraph:
			if one.Paragraph, ok = fromSpans(x.Paragraph.Spans); !ok {
				return nil, false
			}
		case *uplinkv1.BodyBlock_List:
			one.List = &domain.BodyList{Ordered: x.List.Ordered}
			for _, item := range x.List.Items {
				inner, ok := fromBlocks(item.Blocks)
				if !ok {
					return nil, false
				}
				one.List.Items = append(one.List.Items, inner)
			}
		case *uplinkv1.BodyBlock_Quote:
			if one.Quote, ok = fromBlocks(x.Quote.Blocks); !ok {
				return nil, false
			}
		default:
			return nil, false
		}
		out = append(out, one)
	}
	return out, true
}

func fromDelivery(m *uplinkv1.Delivery) (d domain.Delivery, c domain.MessageContent, valid bool) {
	blocks, valid := fromBlocks(m.BodyBlocks)
	valid = valid && domain.CheckBlocks(blocks) == nil
	encoded, err := domain.EncodeBlocks(blocks)
	if err != nil {
		return d, c, false
	}
	c = domain.MessageContent{ReplyTo: addresses(m.ReplyTo), From: addresses([]*uplinkv1.EmailAddress{m.From})[0], To: addresses(m.To), Cc: addresses(m.Cc),
		Subject: m.Subject, BodyText: m.BodyText, Blocks: encoded, HasHTML: m.HasHtmlSource}
	auth := func(r uplinkv1.MailAuthResult) string {
		return strings.ToLower(strings.ReplaceAll(enumName[string](r, prefixAuth), "_", ""))
	}
	if a := m.AuthSignals; a != nil {
		c.SPF, c.DKIM, c.DMARC = auth(a.Spf), auth(a.Dkim), auth(a.Dmarc)
	}
	d = domain.Delivery{ID: m.Id, MailboxID: m.MailboxId, ThreadKey: m.ThreadKey, Direction: enumName[domain.Direction](m.Direction, prefixDirection),
		Folder: enumName[domain.Folder](m.Folder, prefixFolder), Read: m.GetIsRead(), Starred: m.GetIsStarred(), Important: m.GetIsImportant(), Labels: m.Labels, Revision: m.Revision,
		Bcc: addresses(m.Bcc), SubmissionID: m.SubmissionId}
	if m.ReceivedAt != nil {
		d.ReceivedAt = m.ReceivedAt.AsTime()
	}
	if m.SentAt != nil {
		c.SentAt = m.SentAt.AsTime()
	}
	for _, a := range m.Attachments {
		d.Attachments = append(d.Attachments, domain.Attachment{ID: a.Id, Removed: a.Removed,
			StoredObject: domain.StoredObject{Filename: a.Filename, MediaType: a.MediaType, SizeBytes: a.SizeBytes, SHA256: a.Sha256}})
	}
	return d, c, valid
}

func TestDeliveryBodies(t *testing.T) {
	v := loadMail(t)
	for _, c := range v.Deliveries {
		want := read(t, c.Body, &uplinkv1.Delivery{})
		d, content, valid := fromDelivery(want)
		got := toDelivery(d, content)
		if want.IsImportant == nil { // from before there was one; Uplink always says it
			want.IsImportant = proto.Bool(false)
		}
		if c.Valid {
			if !valid {
				t.Errorf("%s: it was refused", c.ID)
				continue
			}
			same(t, c.ID, got, want)
		} else if valid && proto.Equal(got, want) {
			t.Errorf("%s: it could be sent", c.ID)
		}
	}
}

// No message ever has a field that the contract keeps out.
func TestAbsentFields(t *testing.T) {
	v := loadMail(t)
	if len(v.AbsentFields) < 10 {
		t.Error("vectors are missing")
	}
	for name, fields := range v.AbsentFields {
		known := newMessage(t, name).ProtoReflect().Descriptor().Fields()
		for i := range known.Len() {
			if slices.Contains(fields, string(known.Get(i).Name())) {
				t.Errorf("%s has %s", name, known.Get(i).Name())
			}
		}
	}
}

func TestMessagesKeepTheirForm(t *testing.T) {
	for _, c := range loadMail(t).Messages {
		m := read(t, c.Body, newMessage(t, c.Type))
		body, err := wire.Marshal(m)
		check(t, err)
		var got, want any
		check(t, errors.Join(json.Unmarshal(body, &got), json.Unmarshal(c.Body, &want)))
		g, _ := json.Marshal(got)
		if w, _ := json.Marshal(want); string(g) != string(w) {
			t.Errorf("%s:\n got %s\nwant %s", c.ID, g, w)
		}
	}
}

func TestSubmissionStates(t *testing.T) {
	for _, c := range loadMail(t).Submissions {
		m := read(t, c.Body, &uplinkv1.Submission{})
		var rs []domain.Recipient
		var retry []string
		for _, r := range m.Recipients {
			one := domain.Recipient{Address: r.Address, State: enumName[domain.RecipientState](r.State, prefixRecipient)}
			if rs = append(rs, one); one.State == domain.RecipientQueued || one.State == domain.RecipientDeferred {
				retry = append(retry, one.Address)
			}
		}
		if !slices.Equal(retry, c.Retry) {
			t.Errorf("%s: retry %v, want %v", c.ID, retry, c.Retry)
		}
		// While it is dispatched, no aggregate counts yet.
		if want := enumName[domain.SubmissionState](m.State, prefixSubmission); want != domain.SubmissionDispatching && domain.StateOf(rs) != want {
			t.Errorf("%s: %s, want %s", c.ID, domain.StateOf(rs), want)
		}
	}
}

// ---- Isolation, through the store and the use cases

func TestIsolation(t *testing.T) {
	t.Parallel()
	v := loadMail(t)
	dbtest.Each(t, func(t *testing.T, db string) {
		ctx := t.Context()
		by := domain.Caller{Kind: domain.KindUser, ID: "sub_ann"}
		s := newScene(t, db, v, fixedAuthority{by: {Read: true, Draft: true}}, domain.Mailbox{Name: "Dev", Class: domain.MailboxHuman})
		for _, c := range v.Isolation {
			var to []domain.Delivery
			var content domain.MessageContent
			for _, one := range c.Deliveries {
				d, shared, _ := fromDelivery(read(t, one.Body, &uplinkv1.Delivery{}))
				m, err := s.CreateMailbox(ctx, domain.Mailbox{Name: d.MailboxID, Class: domain.MailboxHuman})
				check(t, err)
				s.ids[d.MailboxID] = m.ID
				d.MailboxID, d.Revision, d.ThreadKey, content = m.ID, 0, "", shared
				to = append(to, d)
			}
			made, err := s.Deliver(ctx, content, to)
			check(t, err)
			// What the store gave each of them is hidden from the others too.
			for i, one := range c.Deliveries {
				var hidden []string
				for _, h := range one.Hidden {
					if strings.Contains(h, "@") {
						hidden = append(hidden, h)
					}
				}
				for j, other := range made {
					if i != j {
						hidden = append(hidden, other.ID, other.MailboxID, other.ThreadKey)
					}
				}
				hidden = append(hidden, made[i].ContentID)
				full, body, err := s.mail.Delivery(ctx, by, made[i].MailboxID, made[i].ID)
				check(t, err)
				list, _, err := s.mail.Deliveries(ctx, by, domain.DeliveryFilter{MailboxID: made[i].MailboxID}, "", app.PageRequest{})
				check(t, err)
				if len(list) != 1 {
					t.Fatalf("%s: %d deliveries", c.ID, len(list))
				}
				for _, m := range []proto.Message{toDelivery(full, body), toSummary(list[0])} {
					raw, err := wire.Marshal(m)
					check(t, err)
					for _, h := range hidden {
						if h != "" && strings.Contains(string(raw), h) {
							t.Errorf("%s: %q is in %s", c.ID, h, raw)
						}
					}
				}
				for _, h := range hidden {
					found, _, err := s.mail.Deliveries(ctx, by, domain.DeliveryFilter{MailboxID: made[i].MailboxID}, h, app.PageRequest{})
					if check(t, err); len(found) != 0 {
						t.Errorf("%s: a search finds %q", c.ID, h)
					}
				}
				if found, _, err := s.mail.Deliveries(ctx, by, domain.DeliveryFilter{MailboxID: made[i].MailboxID}, "PLANS hello", app.PageRequest{}); err != nil || len(found) != 1 {
					t.Errorf("%s: a search for the text finds %d, %v", c.ID, len(found), err)
				}
				// Not by the ID of the other mailbox's delivery, either.
				if _, _, err := s.mail.Delivery(ctx, by, made[i].MailboxID, made[(i+1)%len(made)].ID); !errors.Is(err, domain.ErrNotFound) {
					t.Errorf("%s: another mailbox's delivery: %v", c.ID, err)
				}
			}
		}
	})
}

// ---- Storage usage

type storedObjects struct {
	Bytes   int64
	Buckets []string
}

type fakeStorage struct {
	objects []storedObjects
	garbage int64
}

func (f fakeStorage) StoredObjects(_ context.Context, each func(domain.StoredBytes)) error {
	for _, o := range f.objects {
		b := domain.StoredBytes{Bytes: o.Bytes}
		for _, id := range o.Buckets {
			b.Buckets = append(b.Buckets, domain.BucketRef{Kind: "repo", ID: id})
		}
		each(b)
	}
	return nil
}

func (f fakeStorage) PendingGarbage(context.Context, time.Time) (*int64, error) {
	return &f.garbage, nil
}

func TestStorageUsageVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/storage_usage.json")
	check(t, err)
	var v struct {
		Reports []struct {
			ID    string
			Valid bool
			Body  json.RawMessage
		}
		Views struct {
			Stores map[string]struct {
				PendingGC int64 `json:"pending_gc_bytes"`
				Buckets   []struct{ ID, Name string }
				Objects   []storedObjects
			}
			Cases []struct {
				ID     string
				Stores []string
				Caller struct {
					ReadTotals          bool `json:"read_totals"`
					SeeReferenceEffects bool `json:"see_reference_effects"`
					Read, Clean         []string
				}
				Body json.RawMessage
			}
		}
	}
	check(t, json.Unmarshal(raw, &v))
	for _, c := range v.Views.Cases {
		for _, name := range c.Stores {
			st := v.Views.Stores[name]
			var views []domain.BucketView
			for _, b := range st.Buckets {
				if slices.Contains(c.Caller.Read, b.ID) {
					views = append(views, domain.BucketView{BucketRef: domain.BucketRef{Kind: "repo", ID: b.ID}, Name: b.Name,
						Reclaim: c.Caller.SeeReferenceEffects && slices.Contains(c.Caller.Clean, b.ID)})
				}
			}
			f := fakeStorage{st.Objects, st.PendingGC}
			count := domain.NewStorageCount(views)
			check(t, f.StoredObjects(t.Context(), count.Add))
			report := app.StorageReport{StorageUsage: count.Usage(), Totals: c.Caller.ReadTotals}
			if report.Totals {
				report.PendingGC = &f.garbage
			}
			want := read(t, c.Body, &commonv1.StorageUsage{})
			got := toStorage(report)
			got.Service, got.AsOf = want.Service, want.AsOf // of another service
			same(t, c.ID+" with "+name, got, want)
		}
	}
	if len(v.Views.Cases) < 7 || len(v.Reports) < 25 {
		t.Error("vectors are missing")
	}
}
