// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
}

type vectorIdentity struct {
	Address     string
	DisplayName string `json:"display_name"`
	ReplyTo     string `json:"reply_to_address"`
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
			Actor                      json.RawMessage
			Read, Draft, Send, Approve bool
		}
		Scenarios []struct {
			ID    string
			Draft json.RawMessage
			Steps []step
		}
	}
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

// accepts is a provider that takes everything.
type accepts struct{}

func (accepts) Adapter() domain.AdapterKind      { return domain.AdapterResend }
func (accepts) IdempotencyWindow() time.Duration { return time.Hour }
func (accepts) Submit(context.Context, domain.Account, domain.OutgoingMessage) (domain.SubmitResult, error) {
	return domain.SubmitResult{ProviderMessageID: "synthetic"}, nil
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

func newScene(t *testing.T, db string, v mailVectors, auth fixedAuthority) *scene {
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
	m, err := store.CreateMailbox(ctx, domain.Mailbox{Name: "Dev", Class: domain.MailboxHuman})
	check(t, err)
	s := &scene{T: t, Store: store, objects: &claims{objects: map[string]domain.StoredObject{}}, ids: map[string]string{"mbx_dev": m.ID}, uploads: map[string]string{}, connID: c.ID}
	for id, i := range v.Drafts.Identities {
		made, err := store.CreateSender(ctx, domain.SenderIdentity{DomainID: d.ID, Address: i.Address, DisplayName: i.DisplayName, ReplyToAddress: i.ReplyTo, MailboxID: m.ID, Enabled: true})
		check(t, err)
		s.ids[id] = made.ID
	}
	adapters := domain.ProviderRegistry{domain.AdapterResend: accepts{}}
	s.mail = app.NewMail(app.MailStores{Mailboxes: store, Deliveries: store, Drafts: store, Submissions: store, Garbage: store}, auth, s.objects, adapters,
		app.NewPager([]byte("synthetic"), time.Now), time.Now, func() {})
	s.sender = app.NewDispatcher(store, auth, adapters, anySecret{}, s.objects, time.Now)
	return s
}

func (s *scene) do(id string, st step, auth fixedAuthority, callers map[string]domain.Caller) {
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
		m := read(s.T, request, &uplinkv1.SubmitDraftRequest{})
		sub, err = s.mail.Submit(ctx, by, box, draft, app.SubmitDraft{ExpectedRevision: m.ExpectedRevision, SnapshotHash: m.ExpectedSnapshotHash, Confirm: m.Confirm, IdempotencyKey: m.IdempotencyKey})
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
		r := auth[by]
		*map[string]*bool{"read": &r.Read, "draft": &r.Draft, "send": &r.Send, "approve": &r.Approve}[st.Right] = false
	case "dispatch":
		check(s.T, s.sender.Once(ctx))
		var all []domain.Submission
		all, err = s.Submissions(ctx, box, "", domain.Page{Limit: 9})
		if len(all) != 1 {
			s.Fatalf("%s: %d submissions", id, len(all))
		}
		s.sameSubmission(id, all[0], st.Submission)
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
			dbtest.Each(t, func(t *testing.T, db string) {
				auth, callers := fixedAuthority{}, map[string]domain.Caller{}
				for name, who := range v.Drafts.Callers {
					callers[name] = domain.Caller(fromActor(read(t, who.Actor, &commonv1.ActorRef{})))
					auth[callers[name]] = &domain.Rights{Read: who.Read, Draft: who.Draft, Send: who.Send, Approve: who.Approve}
				}
				s := newScene(t, db, v, auth)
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
	if len(v.Drafts.Scenarios) < 19 {
		t.Error("scenarios are missing")
	}
}

// fixedToken signs everyone in as one caller.
type fixedToken struct{ domain.Caller }

func (f fixedToken) Verify(string) (domain.Caller, error) { return f.Caller, nil }

func TestSubmitAnswers(t *testing.T) {
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		by := domain.Caller{Kind: domain.KindUser, ID: "sub_ann", Issuer: "https://id.example.com"}
		s := newScene(t, db, loadMail(t), fixedAuthority{by: {Read: true, Draft: true, Send: true}})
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

func TestDeliveryRoutes(t *testing.T) {
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		by := domain.Caller{Kind: domain.KindUser, ID: "sub_ann"}
		auth := fixedAuthority{by: {Read: true}}
		s := newScene(t, db, loadMail(t), auth)
		check(t, s.ExpectObject(t.Context(), "objects/a", time.Now().Add(time.Hour)))
		made, err := s.Deliver(t.Context(), domain.MessageContent{Subject: "Plans", BodyText: "Hello", SPF: "softfail",
			Attachments: []domain.StoredObject{{ObjectKey: "objects/a", Filename: "a.txt", MediaType: "text/plain", SizeBytes: 1, SHA256: strings.Repeat("a", 64)}}},
			[]domain.Delivery{{MailboxID: s.ids["mbx_dev"], Direction: domain.Inbound, Folder: domain.FolderInbox}})
		check(t, err)
		path := "/v1/mailboxes/" + s.ids["mbx_dev"] + "/deliveries"
		one := path + "/" + made[0].ID
		link := one + "/attachments/" + made[0].Attachments[0].ID + "/download-link"
		h := (&API{Mail: s.mail, Tokens: fixedToken{by}, MaxBody: 1 << 16, UI: fstest.MapFS{}}).Server("", nil).Handler
		call := func(want int, method, path, body string, has ...string) {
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
				if !strings.Contains(w.Body.String(), part) {
					t.Errorf("%s %s: %s isn't in %s", method, path, part, w.Body)
				}
			}
		}
		call(200, "GET", path+"?q=plans&folder=DELIVERY_FOLDER_INBOX&unread_only=true", "", made[0].ID)
		call(200, "GET", one, "", "MAIL_AUTH_RESULT_SOFT_FAIL")
		call(200, "PATCH", one, `{"expected_revision":"1","is_read":true,"folder":"DELIVERY_FOLDER_ARCHIVE","add_labels":["later"]}`, `"later"`, "DELIVERY_FOLDER_ARCHIVE")
		call(409, "PATCH", one, `{"expected_revision":"1","is_read":false}`, "revision_conflict")
		call(400, "PATCH", one, `{"expected_revision":"2","folder":"DELIVERY_FOLDER_SENT"}`, "invalid_request")
		call(400, "PATCH", one, `{"expected_revision":"2","folder":"DELIVERY_FOLDER_UNSPECIFIED"}`, "invalid_request")
		call(400, "PATCH", one, `{"expected_revision":"2","subject":"Other"}`, "invalid_request")
		call(400, "GET", path+"?mailbox=x", "", "invalid_request")
		call(200, "POST", link, "", "https://objects.example/objects/a", "expires_at")
		auth[by].Read = false
		call(404, "POST", link, "", "not_found")
		call(404, "PATCH", one, `{"expected_revision":"2","is_read":false}`, "not_found")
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
		Folder: enumName[domain.Folder](m.Folder, prefixFolder), Read: m.GetIsRead(), Starred: m.GetIsStarred(), Labels: m.Labels, Revision: m.Revision,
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
		s := newScene(t, db, v, fixedAuthority{by: {Read: true, Draft: true}})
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
