// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/blobfs"
	"github.com/Work-Fort/Uplink/internal/infra/bloblink"
	"github.com/Work-Fort/Uplink/internal/infra/dbtest"
	"github.com/Work-Fort/Uplink/internal/infra/mailhtml"
	"github.com/Work-Fort/Uplink/internal/infra/resendtest"
	"github.com/Work-Fort/Uplink/internal/infra/sqlstore"
)

// access is a policy and a directory that a test changes as it goes.
type access struct {
	domain.PolicyStore
	domain.PolicyCodec
	mu       sync.Mutex
	revision int64
	grants   map[string][]domain.Grant // by principal
	stale    bool
	inactive bool // what the directory says of the agent
}

func (a *access) CurrentPolicy(context.Context) (domain.PolicyRevision, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return domain.PolicyRevision{Revision: a.revision}, nil
}

func (a *access) Decode(string) (p domain.Policy, _ error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for who, grants := range a.grants {
		p.Rules = append(p.Rules, domain.Rule{Principals: []string{who}, Grants: slices.Clone(grants)})
	}
	return p, nil
}

func (a *access) Directory() domain.Directory {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stale {
		return domain.Directory{}
	}
	agent := domain.Member{Kind: domain.KindAgent, ID: "agt_dev"}
	return domain.Directory{Principals: map[domain.Member]bool{agent: !a.inactive}, Teams: map[string][]domain.Member{}}
}

// allow gives permissions on one mailbox, or on the Fort when it is "".
func (a *access) allow(c domain.Caller, mailbox string, permissions ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.revision++
	for _, p := range permissions {
		g := domain.Grant{Permission: p}
		if mailbox != "" {
			g.Scope = map[string]string{"mailbox": mailbox}
		}
		who := string(c.Kind) + ":" + c.ID
		a.grants[who] = append(a.grants[who], g)
	}
}

func (a *access) revoke(c domain.Caller, permission string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.revision++
	who := string(c.Kind) + ":" + c.ID
	a.grants[who] = slices.DeleteFunc(a.grants[who], func(g domain.Grant) bool { return g.Permission == permission })
}

func (a *access) setStale(stale bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stale = stale
}

func (a *access) suspend(inactive bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.inactive = inactive
}

// provider answers as a test wants, and remembers what it was asked.
type provider struct {
	mu     sync.Mutex
	window time.Duration
	answer func(n int, a domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error)
	calls  []domain.OutgoingMessage
	by     []domain.Account
	files  []string
}

func (*provider) Adapter() domain.AdapterKind        { return domain.AdapterResend }
func (p *provider) IdempotencyWindow() time.Duration { return p.window }
func (p *provider) Submit(ctx context.Context, a domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls, p.by = append(p.calls, m), append(p.by, a)
	for _, o := range m.Content.Attachments {
		f, err := m.Open(ctx, o)
		if err != nil {
			return domain.SubmitResult{}, err
		}
		data, err := io.ReadAll(f)
		if err := errors.Join(err, f.Close()); err != nil {
			return domain.SubmitResult{}, err
		}
		p.files = append(p.files, string(data))
	}
	if p.answer != nil {
		return p.answer(len(p.calls), a, m)
	}
	return domain.SubmitResult{ProviderMessageID: "pm_" + m.IdempotencyKey}, nil
}

type secrets struct{}

func (secrets) Resolve(_ context.Context, ref string) (domain.Secret, error) {
	if strings.HasSuffix(ref, ".webhook") {
		return domain.NewSecret(resendtest.Secret(ref)), nil
	}
	return domain.NewSecret("synthetic " + ref), nil
}

// fort is one Fort, with a database, a clock and storage of its own.
type fort struct {
	*testing.T
	*sqlstore.Store
	access  *access
	auth    *app.Authorizer
	objects *blobfs.Store
	client  *http.Client
	out     *provider
	mail    *app.Mail
	send    *app.Dispatcher
	in      *app.Inbound
	events  *app.Events
	storage *app.Storage
	sweeper *app.Sweeper
	conn    domain.ProviderConnection
	domain  domain.MailDomain
	box     domain.Mailbox
	sender  domain.SenderIdentity

	mu  sync.Mutex
	off time.Duration
}

func (f *fort) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return time.Now().Add(f.off)
}

func (f *fort) later(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.off += d
}

var (
	ann = domain.Caller{Kind: domain.KindUser, ID: "ann"}
	ben = domain.Caller{Kind: domain.KindUser, ID: "ben"}
	dev = domain.Caller{Kind: domain.KindAgent, ID: "agt_dev"}
)

func ptr[T any](v T) *T { return &v }

func (f *fort) ok(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func (f *fort) fails(err, want error) {
	f.Helper()
	if !errors.Is(err, want) {
		f.Errorf("got %v, want %v", err, want)
	}
}

func newFort(t *testing.T, db string) *fort {
	t.Helper()
	store, err := sqlstore.Open(t.Context(), db)
	f := &fort{T: t, Store: store, out: &provider{window: 24 * time.Hour}, access: &access{grants: map[string][]domain.Grant{}}}
	f.ok(err)
	t.Cleanup(func() { f.ok(store.Close()) })
	var handler http.Handler
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(server.Close)
	f.client = server.Client()
	links, err := bloblink.New(server.URL, []byte(strings.Repeat("k", 32)), f.now)
	f.ok(err)
	f.objects, err = blobfs.New(t.TempDir(), links)
	f.ok(err)
	t.Cleanup(func() { f.ok(f.objects.Close()) })
	handler = f.objects.Handler()

	f.auth = app.NewAuthorizer(f.access, f.access, f.access)
	pages := app.NewPager([]byte("synthetic"), f.now)
	adapters := domain.ProviderRegistry{domain.AdapterResend: f.out}
	f.mail = app.NewMail(app.MailStores{Mailboxes: store, Deliveries: store, Drafts: store, Submissions: store, Garbage: store}, f.auth, f.objects, mailhtml.Reader{}, adapters, pages, f.now, func() {})
	f.send = app.NewDispatcher(store, f.auth, adapters, secrets{}, f.objects, mailhtml.Reader{}, f.now)
	f.in = app.NewInbound(app.InboundStores{Mailboxes: store, Deliveries: store, Routes: store, Quarantine: store, Requests: store, Garbage: store}, f.auth, f.objects, mailhtml.Reader{}, pages, f.now)
	f.events = app.NewEvents(store, store, f.auth, pages)
	f.storage = app.NewStorage(store, store, f.auth, pages, f.now)
	f.sweeper = app.NewSweeper(store, f.objects, f.now)

	f.conn = f.connection("mail-main")
	parsed, err := domain.NewMailDomain("example.com", f.conn.ID, f.conn.ID)
	f.ok(err)
	f.domain, err = store.CreateDomain(t.Context(), parsed)
	f.ok(err)
	f.verify()
	// An agent works only in the mailbox that it is assigned to.
	f.box, err = store.CreateMailbox(t.Context(), domain.Mailbox{Name: "Team", Class: domain.MailboxAgent, AssignedAgentID: dev.ID, Addresses: []string{"team@example.com"}})
	f.ok(err)
	f.sender, err = store.CreateSender(t.Context(), domain.SenderIdentity{DomainID: f.domain.ID, Address: "team@example.com", DisplayName: "Team", MailboxID: f.box.ID, Enabled: true})
	f.ok(err)
	f.access.allow(ann, f.box.ID, domain.PermMailboxRead, domain.PermMailboxDraft, domain.PermMailboxSend, domain.PermMailboxApproveSend)
	f.access.allow(dev, f.box.ID, domain.PermMailboxRead, domain.PermMailboxDraft)
	return f
}

func (f *fort) connection(ref string) domain.ProviderConnection {
	f.Helper()
	c, err := f.CreateConnection(f.Context(), domain.ProviderConnection{Name: ref, Adapter: domain.AdapterResend, CredentialRef: ref, Enabled: true})
	f.ok(err)
	return c
}

func (f *fort) verify() {
	f.Helper()
	_, err := f.UpdateDomain(f.Context(), f.domain.ID, func(d domain.MailDomain) (domain.MailDomain, error) {
		d = d.EnvelopeObserved(d.Inbound.ConnectionID, d.Inbound.Revision)
		for _, dir := range []domain.Direction{domain.Outbound, domain.Inbound} {
			b := d.Binding(dir)
			d = d.Checked(dir, b.ConnectionID, b.Revision, domain.DomainCheck{Status: domain.StatusVerified}, time.Now())
		}
		return d, nil
	})
	f.ok(err)
}

func (f *fort) mailbox(name string, addresses ...string) domain.Mailbox {
	f.Helper()
	m, err := f.CreateMailbox(f.Context(), domain.Mailbox{Name: name, Class: domain.MailboxHuman, Addresses: addresses})
	f.ok(err)
	return m
}

func (f *fort) draft(by domain.Caller, to ...string) domain.Draft {
	f.Helper()
	c := domain.DraftContent{SenderIdentityID: f.sender.ID, Subject: "Plans", BodyText: "Hello", Bcc: []domain.EmailAddress{{Address: "hidden@example.org"}}}
	for _, a := range to {
		c.To = append(c.To, domain.EmailAddress{Address: a})
	}
	d, err := f.mail.CreateDraft(f.Context(), by, f.box.ID, c)
	f.ok(err)
	return d
}

func (f *fort) submit(d domain.Draft, key string) (domain.Submission, error) {
	return f.mail.Submit(f.Context(), ann, f.box.ID, d.ID, app.SubmitDraft{ExpectedRevision: d.Revision, SnapshotHash: d.SnapshotHash(), IdempotencyKey: key})
}

func (f *fort) submitted(to ...string) domain.Submission {
	f.Helper()
	s, err := f.submit(f.draft(ann, to...), "key")
	f.ok(err)
	return s
}

func (f *fort) submission(id string) domain.Submission {
	f.Helper()
	s, err := f.mail.Submission(f.Context(), ann, f.box.ID, id)
	f.ok(err)
	return s
}

// dispatch runs the outbox once, and expects a state.
func (f *fort) dispatch(id string, want domain.SubmissionState, calls int) domain.Submission {
	f.Helper()
	f.ok(f.send.Once(f.Context()))
	s := f.submission(id)
	if s.State != want || len(f.out.calls) != calls {
		f.Fatalf("%s (%s) after %d calls, want %s after %d", s.State, s.FailureReason, len(f.out.calls), want, calls)
	}
	return s
}

func (f *fort) sent() []domain.DeliverySummary {
	f.Helper()
	found, _, err := f.mail.Deliveries(f.Context(), ann, domain.DeliveryFilter{MailboxID: f.box.ID, Folder: domain.FolderSent}, "", app.PageRequest{})
	f.ok(err)
	return found
}

func each(t *testing.T, test func(f *fort)) {
	t.Helper()
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) { test(newFort(t, db)) })
}

// ---- Files

func file(name, data string) domain.StoredObject {
	sum := sha256.Sum256([]byte(data))
	return domain.StoredObject{Filename: name, MediaType: "text/plain", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
}

func (f *fort) put(u domain.SignedUpload, data string) int {
	f.Helper()
	req, err := http.NewRequestWithContext(f.Context(), http.MethodPut, u.URL, strings.NewReader(data))
	f.ok(err)
	for k, v := range u.Headers {
		req.Header.Set(k, v)
	}
	res, err := f.client.Do(req)
	f.ok(err)
	f.ok(res.Body.Close())
	return res.StatusCode
}

func (f *fort) download(l app.Link) (string, http.Header, int) {
	f.Helper()
	req, err := http.NewRequestWithContext(f.Context(), http.MethodGet, l.URL, nil)
	f.ok(err)
	res, err := f.client.Do(req)
	f.ok(err)
	data, err := io.ReadAll(res.Body)
	f.ok(errors.Join(err, res.Body.Close()))
	return string(data), res.Header, res.StatusCode
}

func (f *fort) uploaded(by domain.Caller, d domain.Draft, name, data string) (domain.UploadIntent, domain.SignedUpload) {
	f.Helper()
	u, signed, err := f.mail.UploadIntent(f.Context(), by, f.box.ID, d.ID, d.Revision, file(name, data))
	f.ok(err)
	if code := f.put(signed, data); code != 200 {
		f.Fatalf("the upload got %d", code)
	}
	return u, signed
}

func (f *fort) attached(by domain.Caller, d domain.Draft, name, data string) domain.Draft {
	f.Helper()
	u, _ := f.uploaded(by, d, name, data)
	d, err := f.mail.Finalize(f.Context(), by, f.box.ID, d.ID, u.AttachmentID, d.Revision)
	f.ok(err)
	return d
}

func (f *fort) stored(key string) bool {
	f.Helper()
	r, err := f.objects.Open(f.Context(), key, "")
	if errors.Is(err, domain.ErrNotFound) {
		return false
	}
	f.ok(err)
	f.ok(r.Close())
	return true
}

func TestUploadIsPinned(t *testing.T) {
	each(t, func(f *fort) {
		ctx, d := f.Context(), f.draft(dev, "kim@example.org")
		u, signed := f.uploaded(dev, d, "plan \"é\".txt", "original")
		if code := f.put(signed, "replaced"); code == 200 {
			f.Error("storage took other bytes")
		}
		_, err := f.mail.Finalize(ctx, ann, f.box.ID, d.ID, u.AttachmentID, 1)
		f.fails(err, domain.ErrPermissionDenied) // the caller of the intent only
		done, err := f.mail.Finalize(ctx, dev, f.box.ID, d.ID, u.AttachmentID, 1)
		f.ok(err)
		again, err := f.mail.Finalize(ctx, dev, f.box.ID, d.ID, u.AttachmentID, 1)
		f.ok(err)
		if len(done.Attachments) != 1 || again.Revision != done.Revision || again.Attachments[0] != done.Attachments[0] {
			f.Errorf("a repeat made %+v of %+v", again, done)
		}
		// Even if someone gets other bytes to where the upload was.
		_, err = f.objects.Put(ctx, u.ObjectKey, []byte("replaced"))
		f.ok(err)
		l, err := f.mail.DraftLink(ctx, ann, f.box.ID, d.ID, u.AttachmentID)
		f.ok(err)
		body, header, _ := f.download(l)
		if body != "original" || !strings.HasPrefix(header.Get("Content-Disposition"), "attachment") || header.Get("X-Content-Type-Options") != "nosniff" {
			f.Errorf("%q, %v", body, header)
		}
		f.later(6 * time.Minute)
		if _, _, code := f.download(l); code != 403 {
			f.Errorf("an old link got %d", code)
		}
		// Nobody without rights, and nothing through another mailbox.
		_, err = f.mail.DraftLink(ctx, ben, f.box.ID, d.ID, u.AttachmentID)
		f.fails(err, domain.ErrNotFound)
	})
}

func TestStaleUploadsAndOrphans(t *testing.T) {
	each(t, func(f *fort) {
		ctx, d := f.Context(), f.draft(dev, "kim@example.org")
		u, _ := f.uploaded(dev, d, "a.txt", "a")
		c := domain.DraftContent{SenderIdentityID: f.sender.ID, Subject: "Edited"}
		d, err := f.mail.UpdateDraft(ctx, dev, f.box.ID, d.ID, 1, c)
		f.ok(err)
		_, err = f.mail.Finalize(ctx, dev, f.box.ID, d.ID, u.AttachmentID, 1)
		f.fails(err, domain.ErrRevisionConflict)
		_, err = f.mail.UpdateDraft(ctx, dev, f.box.ID, d.ID, 1, c)
		f.fails(err, domain.ErrRevisionConflict)

		kept := f.attached(dev, d, "b.txt", "shared bytes")
		other := f.attached(ann, f.draft(ann, "kim@example.org"), "b.txt", "shared bytes")
		late, _ := f.uploaded(dev, kept, "c.txt", "c")
		f.ok(f.sweeper.Sweep(ctx))
		if !f.stored(u.ObjectKey) || !f.stored(late.ObjectKey) {
			f.Fatal("an upload was removed before its time")
		}
		// The same bytes in another draft are not affected when one goes.
		_, err = f.mail.DeleteAttachment(ctx, dev, f.box.ID, d.ID, kept.Attachments[0].ID, kept.Revision)
		f.ok(err)
		f.later(3 * time.Hour)
		f.ok(f.sweeper.Sweep(ctx))
		if f.stored(u.ObjectKey) || f.stored(late.ObjectKey) || f.stored(kept.Attachments[0].ObjectKey) {
			f.Error("an orphan is still there")
		}
		if !f.stored(other.Attachments[0].ObjectKey) {
			f.Error("an object in use was removed")
		}
		if _, err = f.mail.Finalize(ctx, dev, f.box.ID, d.ID, late.AttachmentID, late.DraftRevision); err == nil {
			f.Error("an expired upload was finalized")
		}
	})
}

// ---- Sending

func TestConcurrentSubmits(t *testing.T) {
	each(t, func(f *fort) {
		_, err := f.UpdateMailbox(f.Context(), f.box.ID, func(m domain.Mailbox) (domain.Mailbox, error) {
			m.Limits.DailyCap, m.Revision = ptr[int64](5), m.Revision+1
			return m, nil
		})
		f.ok(err)
		drafts := make([]domain.Draft, 8)
		for i := range drafts {
			drafts[i] = f.draft(ann, "kim@example.org") // and one in Bcc
		}
		errs := make([]error, len(drafts))
		var wg sync.WaitGroup
		for i := range drafts {
			wg.Go(func() { _, errs[i] = f.submit(drafts[i], "key") })
		}
		wg.Wait()
		won := 0
		for i, err := range errs {
			d, readErr := f.mail.Draft(f.Context(), ann, f.box.ID, drafts[i].ID)
			f.ok(readErr)
			if err == nil {
				won++
			} else if f.fails(err, domain.ErrQuotaExhausted); d.Status != domain.DraftEditing {
				f.Errorf("a refused draft is %s", d.Status)
			}
		}
		usage, err := f.MailboxUsage(f.Context(), f.box.ID, f.now())
		if f.ok(err); won != 2 || usage.Day != 4 {
			f.Errorf("%d were queued with %d recipients, want 2 with 4", won, usage.Day)
		}
	})
}

func TestSubmitReplay(t *testing.T) {
	each(t, func(f *fort) {
		d := f.draft(ann, "kim@example.org")
		ids := make([]string, 6)
		var wg sync.WaitGroup
		for i := range ids {
			wg.Go(func() {
				s, err := f.submit(d, "one")
				if ids[i] = s.ID; err != nil {
					f.Error(err)
				}
			})
		}
		wg.Wait()
		if slices.Sort(ids); ids[0] == "" || ids[0] != ids[5] {
			f.Errorf("one key made %v", ids)
		}
		_, err := f.submit(d, "two")
		f.fails(err, domain.ErrStateConflict)
		_, err = f.mail.Submit(f.Context(), ann, f.box.ID, d.ID, app.SubmitDraft{ExpectedRevision: 9, SnapshotHash: d.SnapshotHash(), IdempotencyKey: "one"})
		f.fails(err, domain.ErrIdempotencyConflict)
		f.dispatch(ids[0], domain.SubmissionAccepted, 1)
		f.later(time.Hour)
		f.dispatch(ids[0], domain.SubmissionAccepted, 1)
	})
}

// The provider took the message, but nobody heard it say so.
func TestCrashAfterAcceptance(t *testing.T) {
	each(t, func(f *fort) {
		f.out.answer = func(n int, _ domain.Account, _ domain.OutgoingMessage) (domain.SubmitResult, error) {
			if n == 1 {
				return domain.SubmitResult{}, context.DeadlineExceeded
			}
			return domain.SubmitResult{ProviderMessageID: "pm_1"}, nil
		}
		s := f.submitted("kim@example.org")
		s = f.dispatch(s.ID, domain.SubmissionReconciling, 1)
		if len(f.sent()) != 0 || s.Recipients[0].State != domain.RecipientQueued {
			f.Errorf("it claims something: %+v", s)
		}
		f.dispatch(s.ID, domain.SubmissionReconciling, 1) // not before its time
		f.later(2 * time.Minute)
		f.dispatch(s.ID, domain.SubmissionAccepted, 2)
		if a, b := f.out.calls[0].IdempotencyKey, f.out.calls[1].IdempotencyKey; a == "" || a != b {
			f.Errorf("the keys are %q and %q", a, b)
		}
		if len(f.sent()) != 1 {
			f.Errorf("%d copies", len(f.sent()))
		}
	})
}

// lost forgets the first acceptance, as a crash right after the call does.
type lost struct {
	domain.SubmissionStore
	once sync.Once
}

func (l *lost) AcceptSubmission(ctx context.Context, id string, c domain.MessageContent, to domain.Delivery, retry time.Time, next func(domain.Submission) (domain.Submission, error)) (domain.Submission, error) {
	err := error(nil)
	if l.once.Do(func() { err = errors.New("the process ended") }); err != nil {
		return domain.Submission{}, err
	}
	return l.SubmissionStore.AcceptSubmission(ctx, id, c, to, retry, next)
}

func TestCrashBeforeTheAnswerIsStored(t *testing.T) {
	for name, window := range map[string]time.Duration{"repeatable": 24 * time.Hour, "never repeated": 0} {
		t.Run(name, func(t *testing.T) {
			each(t, func(f *fort) {
				f.out.window = window
				f.send = app.NewDispatcher(&lost{SubmissionStore: f.Store}, f.auth, domain.ProviderRegistry{domain.AdapterResend: f.out}, secrets{}, f.objects, mailhtml.Reader{}, f.now)
				s := f.submitted("kim@example.org")
				if err := f.send.Once(f.Context()); err == nil {
					f.Fatal("nothing was lost")
				}
				if got := f.submission(s.ID); got.State != domain.SubmissionDispatching {
					f.Fatalf("%s", got.State)
				}
				f.later(6 * time.Minute)
				if window == 0 {
					got := f.dispatch(s.ID, domain.SubmissionReconciling, 1)
					f.later(time.Hour)
					f.dispatch(s.ID, domain.SubmissionReconciling, 1)
					if got.FailureReason != domain.FailureTimedOut || got.Recipients[0].State != domain.RecipientQueued {
						f.Errorf("%+v", got)
					}
					return
				}
				f.dispatch(s.ID, domain.SubmissionAccepted, 2)
				if f.out.calls[0].IdempotencyKey != f.out.calls[1].IdempotencyKey || len(f.sent()) != 1 {
					f.Errorf("%d copies", len(f.sent()))
				}
			})
		})
	}
}

func TestRevokedWhileQueued(t *testing.T) {
	each(t, func(f *fort) {
		s := f.submitted("kim@example.org")
		f.access.setStale(true)
		f.access.revoke(ann, domain.PermMailboxSend)
		f.dispatch(s.ID, domain.SubmissionQueued, 0) // it may be a team that is unknown now
		f.access.setStale(false)
		f.later(time.Hour)
		got := f.dispatch(s.ID, domain.SubmissionRevoked, 0)
		if got.FailureReason != domain.FailureRevoked || got.Recipients[0].State != domain.RecipientFailed || len(f.sent()) != 0 {
			f.Errorf("%+v", got)
		}
	})
}

func TestRecipientOutcomes(t *testing.T) {
	each(t, func(f *fort) {
		ctx := f.Context()
		s := f.submitted("one@example.org", "two@example.org", "three@example.org", "four@example.org")
		_, err := f.CreateSuppression(ctx, domain.Suppression{Address: "four@example.org", Reason: "MANUAL"})
		f.ok(err)
		f.out.answer = func(_ int, _ domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error) {
			return domain.SubmitResult{ProviderMessageID: "pm_1", Recipients: map[string]domain.RecipientState{"two@example.org": domain.RecipientFailed}}, nil
		}
		s = f.dispatch(s.ID, domain.SubmissionPartiallyFailed, 1)
		var asked []string
		for _, r := range f.out.calls[0].Recipients {
			asked = append(asked, r.Address)
		}
		if want := []string{"one@example.org", "two@example.org", "three@example.org", "hidden@example.org"}; !slices.Equal(asked, want) {
			f.Errorf("sent to %v", asked)
		}
		if raw := fmt.Sprintf("%+v", f.out.calls[0].Content); strings.Contains(raw, "hidden@") {
			f.Errorf("the Bcc is in the message: %s", raw)
		}
		states := func(s domain.Submission) string {
			var out []string
			for _, r := range s.Recipients {
				out = append(out, string(r.State))
			}
			return strings.Join(out, " ")
		}
		if got := states(s); got != "ACCEPTED FAILED_PERMANENT ACCEPTED SUPPRESSED ACCEPTED" {
			f.Error(got)
		}
		news := domain.DeliveryEvent{ProviderMessageID: "pm_1", Recipients: []string{"One@example.org"}, State: domain.RecipientDelivered}
		observe := func(c domain.ProviderConnection, e domain.DeliveryEvent, want bool) {
			f.Helper()
			if known, err := f.send.Observe(ctx, c, e); err != nil || known != want {
				f.Errorf("known is %v, %v", known, err)
			}
		}
		observe(f.conn, news, true)
		observe(f.conn, domain.DeliveryEvent{ProviderMessageID: "pm_other", Recipients: []string{"three@example.org"}, State: domain.RecipientBounced}, false)
		observe(domain.ProviderConnection{ID: "con_other"}, domain.DeliveryEvent{ProviderMessageID: "pm_1", Recipients: []string{"three@example.org"}, State: domain.RecipientBounced}, false)
		if got := states(f.submission(s.ID)); got != "DELIVERED FAILED_PERMANENT ACCEPTED SUPPRESSED ACCEPTED" {
			f.Error(got)
		}
	})
}

func TestThrottled(t *testing.T) {
	each(t, func(f *fort) {
		f.out.answer = func(n int, _ domain.Account, _ domain.OutgoingMessage) (domain.SubmitResult, error) {
			if n == 1 {
				return domain.SubmitResult{}, &domain.ThrottledError{Until: f.now().Add(time.Hour)}
			}
			return domain.SubmitResult{ProviderMessageID: "pm_1"}, nil
		}
		s := f.submitted("kim@example.org")
		if got := f.dispatch(s.ID, domain.SubmissionQueued, 1); got.FailureReason != domain.FailureThrottled || got.RetryAfter.IsZero() {
			f.Errorf("%+v", got)
		}
		f.later(10 * time.Minute)
		f.dispatch(s.ID, domain.SubmissionQueued, 1)
		f.later(time.Hour)
		f.dispatch(s.ID, domain.SubmissionAccepted, 2)
	})
}

// Two Forts have their own connections. What one can't send, nobody else does.
func TestNoFallback(t *testing.T) {
	t.Parallel()
	dbtest.Each(t, func(t *testing.T, db string) {
		first := newFort(t, db)
		second := newFort(t, t.TempDir()+"/second.db")
		first.out.answer = func(int, domain.Account, domain.OutgoingMessage) (domain.SubmitResult, error) {
			return domain.SubmitResult{}, domain.ErrRejected
		}
		spare := first.connection("mail-spare")
		s := first.submitted("kim@example.org")
		other := second.submitted("kim@example.org")
		first.dispatch(s.ID, domain.SubmissionFailedPermanent, 1)
		first.later(time.Hour)
		first.dispatch(s.ID, domain.SubmissionFailedPermanent, 1)
		if a := first.out.by[0]; a.ConnectionID != first.conn.ID || a.Credential.Reveal() != "synthetic mail-main" {
			t.Errorf("it was sent through %s", a.ConnectionID)
		}
		if len(second.out.calls) != 0 {
			t.Error("the other Fort sent something")
		}
		second.dispatch(other.ID, domain.SubmissionAccepted, 1)

		// A queued message doesn't move along to the domain's next connection.
		queued, err := first.submit(first.draft(ann, "kim@example.org"), "key")
		first.ok(err)
		_, err = first.UpdateDomain(t.Context(), first.domain.ID, func(d domain.MailDomain) (domain.MailDomain, error) {
			return d.Patched(domain.DomainPatch{ExpectedRevision: d.Revision, OutboundID: &spare.ID})
		})
		first.ok(err)
		first.verify()
		if got := first.dispatch(queued.ID, domain.SubmissionFailedPermanent, 1); got.FailureReason != domain.FailureSender {
			t.Errorf("%+v", got)
		}
	})
}

func TestSentCopy(t *testing.T) {
	each(t, func(f *fort) {
		ctx := f.Context()
		d := f.attached(ann, f.draft(ann, "kim@example.org"), "a.txt", "the file")
		s, err := f.submit(d, "key")
		f.ok(err)
		s = f.dispatch(s.ID, domain.SubmissionAccepted, 1)
		if !slices.Equal(f.out.files, []string{"the file"}) {
			f.Errorf("the provider got %q", f.out.files)
		}
		copied, _, err := f.mail.Delivery(ctx, ann, f.box.ID, s.DeliveryID)
		f.ok(err)
		if len(copied.Bcc) != 1 || copied.SubmissionID != s.ID || copied.Direction != domain.Outbound {
			f.Errorf("%+v", copied)
		}
		l, err := f.mail.DeliveryLink(ctx, ann, f.box.ID, copied.ID, copied.Attachments[0].ID)
		f.ok(err)
		if body, _, _ := f.download(l); body != "the file" {
			f.Errorf("%q", body)
		}
		_, _, err = f.mail.UpdateDelivery(ctx, ann, f.box.ID, copied.ID, domain.DeliveryPatch{ExpectedRevision: 1, Folder: ptr(domain.FolderInbox)})
		f.fails(err, domain.ErrInvalid) // what was sent never came in
		_, _, err = f.mail.UpdateDelivery(ctx, ann, f.box.ID, copied.ID, domain.DeliveryPatch{ExpectedRevision: 1, AddLabels: []string{"a"}, RemoveLabels: []string{"a"}})
		f.fails(err, domain.ErrInvalid)
		f.access.revoke(ann, domain.PermMailboxRead)
		if _, err = f.mail.DeliveryLink(ctx, ann, f.box.ID, copied.ID, copied.Attachments[0].ID); !errors.Is(err, domain.ErrNotFound) {
			f.Errorf("a link after the right is gone: %v", err)
		}
	})
}

// ---- Arriving mail

func inbound(envelope ...string) domain.InboundMessage {
	return domain.InboundMessage{Provenance: domain.EnvelopeVerified, EnvelopeRecipients: envelope, SizeBytes: 100, HTML: `<p>Hi <a href="javascript:x()">there</a><script>secret()</script></p>`, ThreadID: "<t@example.org>",
		Content: domain.MessageContent{From: domain.EmailAddress{Address: "kim@example.org"}, To: []domain.EmailAddress{{Address: "list@example.org"}}, Subject: "Secret subject"},
		Files:   []domain.InboundFile{{Filename: "evil.html", MediaType: "text/html", Data: []byte("<b>x</b>")}}}
}

func TestReceive(t *testing.T) {
	each(t, func(f *fort) {
		ctx, books := f.Context(), f.mailbox("Books", "books@example.com")
		f.access.allow(ben, books.ID, domain.PermMailboxRead)
		f.ok(f.in.Receive(ctx, f.conn.ID, inbound("Team@example.com", "books@example.com", "someone@elsewhere.example")))
		mine, _, err := f.mail.Deliveries(ctx, ann, domain.DeliveryFilter{MailboxID: f.box.ID}, "secret SUBJECT", app.PageRequest{})
		f.ok(err)
		theirs, _, err := f.mail.Deliveries(ctx, ben, domain.DeliveryFilter{MailboxID: books.ID}, "", app.PageRequest{})
		f.ok(err)
		if len(mine) != 1 || len(theirs) != 1 || mine[0].ThreadKey == theirs[0].ThreadKey || mine[0].AttachmentCount != 1 {
			f.Fatalf("%+v and %+v", mine, theirs)
		}
		for _, q := range []string{"books", "team@example.com", "secret()", "javascript", books.ID} {
			if found, _, err := f.mail.Deliveries(ctx, ann, domain.DeliveryFilter{MailboxID: f.box.ID}, q, app.PageRequest{}); err != nil || len(found) != 0 {
				f.Errorf("a search for %q finds %d, %v", q, len(found), err)
			}
		}
		d, c, err := f.mail.Delivery(ctx, ann, f.box.ID, mine[0].ID)
		f.ok(err)
		if c.BodyText != "Hi there" || !c.HasHTML || strings.Contains(string(c.Blocks), "javascript") || strings.Contains(string(c.Blocks), "secret()") {
			f.Errorf("%q, %s", c.BodyText, c.Blocks)
		}
		l, err := f.mail.DeliveryLink(ctx, ann, f.box.ID, d.ID, d.Attachments[0].ID)
		f.ok(err)
		if _, h, _ := f.download(l); h.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") {
			f.Errorf("%v", h)
		}
		events, _, err := f.events.List(ctx, ann, f.box.ID, "", 0)
		f.ok(err)
		raw := fmt.Sprintf("%+v", events)
		if !strings.Contains(raw, d.ID) || strings.Contains(raw, books.ID) || strings.Contains(raw, theirs[0].ID) || strings.Contains(raw, "Secret") {
			f.Errorf("events: %s", raw)
		}
		_, _, err = f.events.List(ctx, ann, books.ID, "", 0)
		f.fails(err, domain.ErrNotFound)
	})
}

// Mail that isn't addressed to the mailbox is important only when it wrote to the
// sender, or in the thread, before.
func TestImportanceOfCorrespondence(t *testing.T) {
	each(t, func(f *fort) {
		ctx, other := f.Context(), f.mailbox("Books", "books@example.com")
		n := 0
		arrives := func(mailbox domain.Mailbox, m domain.InboundMessage) domain.DeliverySummary {
			f.Helper()
			n++
			m.ProviderMessageID, m.Files = fmt.Sprint("msg-", n), nil
			f.ok(f.in.Receive(ctx, f.conn.ID, m))
			got, err := f.Deliveries(ctx, domain.DeliveryFilter{MailboxID: mailbox.ID}, domain.Page{Limit: 1})
			f.ok(err)
			return got[0]
		}
		is := func(what string, got domain.DeliverySummary, want bool) {
			f.Helper()
			if got.Important != want {
				f.Errorf("%s: important is %v, want %v", what, got.Important, want)
			}
		}
		from := func(sender, envelope, thread string, answers ...string) domain.InboundMessage {
			m := inbound(envelope)
			m.Content.From.Address, m.ThreadID, m.References = sender, thread, answers
			return m
		}
		first := from("kim@example.org", "team@example.com", "<start@example.org>")
		first.Content.MessageID = "<second@example.org>"
		asked := arrives(f.box, first)
		is("a stranger", asked, false)

		// The mailbox answers it.
		d, err := f.mail.CreateDraft(ctx, ann, f.box.ID, domain.DraftContent{SenderIdentityID: f.sender.ID, To: []domain.EmailAddress{{Address: "kim@example.org"}}, Subject: "Re", BodyText: "Yes", InReplyTo: asked.ID})
		f.ok(err)
		sub, err := f.submit(d, "answer")
		f.ok(err)
		is("before it was sent", arrives(f.box, from("kim@example.org", "team@example.com", "")), false)
		f.dispatch(sub.ID, domain.SubmissionAccepted, 1)

		is("who it wrote to", arrives(f.box, from("Kim@Example.org", "team@example.com", "")), true)
		is("someone else in the thread", arrives(f.box, from("lee@example.org", "team@example.com", "<start@example.org>")), true)
		is("an answer that names only the last message", arrives(f.box, from("lee@example.org", "team@example.com", "<second@example.org>", "<second@example.org>")), true)
		is("someone else in another thread", arrives(f.box, from("lee@example.org", "team@example.com", "<other@example.org>", "<other@example.org>")), false)
		bulk := from("kim@example.org", "team@example.com", "")
		bulk.Automated = true
		is("in bulk", arrives(f.box, bulk), false)
		is("in another mailbox", arrives(other, from("kim@example.org", "books@example.com", "<start@example.org>", "<second@example.org>")), false)
	})
}

func TestQuarantine(t *testing.T) {
	each(t, func(f *fort) {
		ctx := f.Context()
		_, _, err := f.in.Quarantined(ctx, ann, app.PageRequest{})
		f.fails(err, domain.ErrPermissionDenied)
		f.access.allow(ann, "", domain.PermQuarantineManage)
		for _, a := range []string{"later@example.com", "agent@example.com", "private@example.com", "gone@example.com"} {
			f.ok(f.in.Receive(ctx, f.conn.ID, inbound(a)))
		}
		f.ok(f.in.Receive(ctx, f.conn.ID, inbound())) // it may be another Fort's, so nobody learns of it
		claims := inbound()
		claims.Content.To = []domain.EmailAddress{{Address: "team@example.com"}}
		f.ok(f.in.Receive(ctx, f.conn.ID, claims)) // the headers' "to" doesn't count
		large := inbound("team@example.com")
		large.SizeBytes = 1 << 40
		f.ok(f.in.Receive(ctx, f.conn.ID, large))
		items, _, err := f.in.Quarantined(ctx, ann, app.PageRequest{})
		f.ok(err)
		if len(items) != 6 {
			f.Fatalf("%d items", len(items))
		}
		reprocess := func(i int, key string, want app.ReprocessOutcome) {
			f.Helper()
			if got, err := f.in.Reprocess(ctx, ann, items[i].ID, 1, key); err != nil || got != want {
				f.Errorf("item %d: %q, %v; want %q", i, got, err, want)
			}
		}
		for i := range 5 {
			reprocess(i, "before", app.StillUnroutable)
		}
		reprocess(5, "before", app.Rejected)

		later := f.mailbox("Later", "later@example.com")
		f.access.allow(ann, later.ID, domain.PermMailboxRead)
		agent, err := f.CreateMailbox(ctx, domain.Mailbox{Name: "Agent", Class: domain.MailboxAgent, AssignedAgentID: "agt_dev", Addresses: []string{"agent@example.com"}})
		f.ok(err)
		f.access.allow(ann, agent.ID, domain.PermMailboxRead)
		private := f.mailbox("Private", "private@example.com")
		reprocess(0, "before", app.StillUnroutable) // the recorded answer
		reprocess(0, "after", app.Reprocessed)
		reprocess(0, "after", app.Reprocessed)
		reprocess(1, "after", app.StillUnroutable) // an agent never gets it this way
		reprocess(2, "after", app.StillUnroutable) // nor does this say that there is such a mailbox
		_, err = f.in.Reprocess(ctx, ann, items[0].ID, 2, "after")
		f.fails(err, domain.ErrIdempotencyConflict)
		for m, want := range map[string]int64{later.ID: 1, agent.ID: 0, private.ID: 0} {
			if n, err := f.UnreadCount(ctx, m); err != nil || n != want {
				f.Errorf("%s has %d, want %d", m, n, want)
			}
		}
		f.fails(f.in.Discard(ctx, ann, items[1].ID, 7), domain.ErrRevisionConflict)
		f.ok(f.in.Discard(ctx, ann, items[1].ID, 1))
		f.fails(f.in.Discard(ctx, ann, items[1].ID, 1), domain.ErrNotFound)
		f.fails(f.in.Discard(ctx, ben, items[2].ID, 1), domain.ErrPermissionDenied)
		f.later(31 * 24 * time.Hour)
		f.ok(f.sweeper.Sweep(ctx))
		if left, _, err := f.in.Quarantined(ctx, ann, app.PageRequest{}); err != nil || len(left) != 0 {
			f.Errorf("%d are left, %v", len(left), err)
		}
		for _, i := range items[:5] {
			if f.stored(i.ObjectKey) {
				f.Error("the content of a quarantined message is left")
			}
		}
	})
}

// ---- Events

func TestEventCursors(t *testing.T) {
	each(t, func(f *fort) {
		ctx, other := f.Context(), f.mailbox("Other", "other@example.com")
		f.access.allow(ann, other.ID, domain.PermMailboxRead)
		f.access.allow(ben, f.box.ID, domain.PermMailboxRead)
		_, empty, err := f.events.List(ctx, ann, other.ID, "", 0)
		f.ok(err)
		if _, _, err := f.events.List(ctx, ann, other.ID, empty, 0); err != nil {
			f.Errorf("the cursor of a mailbox where nothing happened: %v", err)
		}
		f.draft(ann, "kim@example.org")
		f.ok(f.in.Receive(ctx, f.conn.ID, inbound("team@example.com")))
		all, next, err := f.events.List(ctx, ann, f.box.ID, "", 0)
		f.ok(err)
		kinds := func(l []app.EventView) (out []domain.EventKind) {
			for _, e := range l {
				out = append(out, e.Kind)
			}
			return out
		}
		if got := kinds(all); !slices.Contains(got, domain.EventDraftCreated) || !slices.Contains(got, domain.EventDeliveryCreated) {
			f.Errorf("%v", got)
		}
		seen, _, err := f.events.List(ctx, ben, f.box.ID, "", 0)
		if f.ok(err); slices.Contains(kinds(seen), domain.EventDraftCreated) || len(seen) != len(all)-1 {
			f.Errorf("who can't see drafts gets %v", kinds(seen))
		}
		if more, _, err := f.events.List(ctx, ann, f.box.ID, next, 0); err != nil || len(more) != 0 {
			f.Errorf("%v, %v", more, err)
		}
		if rest, _, err := f.events.List(ctx, ann, f.box.ID, all[0].Cursor, 0); err != nil || len(rest) != len(all)-1 {
			f.Errorf("%v, %v", rest, err)
		}
		for _, bad := range []string{"x", next + "A"} {
			_, _, err = f.events.List(ctx, ann, f.box.ID, bad, 0)
			f.fails(err, domain.ErrInvalid)
		}
		_, _, err = f.events.List(ctx, ann, other.ID, next, 0)
		f.fails(err, domain.ErrInvalid)
		f.later(40 * 24 * time.Hour)
		f.ok(f.sweeper.Sweep(ctx))
		_, _, err = f.events.List(ctx, ann, f.box.ID, all[0].Cursor, 0)
		f.fails(err, domain.ErrCursorExpired)
		_, err = f.events.Open(ctx, ann, f.box.ID, all[0].Cursor)
		f.fails(err, domain.ErrCursorExpired)
		if _, _, err := f.events.List(ctx, ann, f.box.ID, next, 0); err != nil {
			f.Errorf("the newest cursor: %v", err)
		}
	})
}

func TestStreamEndsWithTheRight(t *testing.T) {
	each(t, func(f *fort) {
		ctx, cancel := context.WithTimeout(f.Context(), 20*time.Second)
		defer cancel()
		s, err := f.events.Open(ctx, ann, f.box.ID, "")
		f.ok(err)
		f.draft(ann, "kim@example.org")
		f.draft(ann, "kim@example.org")
		got := 0
		err = s.Run(ctx, func() (domain.Caller, error) { return ann, nil }, func(app.EventView) error {
			got++
			f.access.revoke(ann, domain.PermMailboxRead) // the next event is already there
			return nil
		})
		if f.fails(err, domain.ErrNotFound); got != 1 {
			f.Errorf("%d events", got)
		}
	})
}

// ---- Storage usage

func TestStorageUsage(t *testing.T) {
	each(t, func(f *fort) {
		ctx, hidden := f.Context(), f.mailbox("Hidden", "hidden@example.com")
		m := inbound("team@example.com", "hidden@example.com")
		m.HTML, m.Content.BodyText = "", "Hi"
		m.Files[0].Data = bytes.Repeat([]byte("x"), 1000)
		f.ok(f.in.Receive(ctx, f.conn.ID, m))
		alone, err := f.storage.Usage(ctx, ann, "", app.PageRequest{})
		f.ok(err)
		if len(alone.Buckets) != 1 || alone.Buckets[0].ID != f.box.ID || alone.Totals || alone.Total != nil || alone.PendingGC != nil ||
			alone.Buckets[0].Live == nil || *alone.Buckets[0].Live < 1000 || *alone.VisibleLive != *alone.Buckets[0].Live || alone.Buckets[0].Reclaimable != nil {
			f.Fatalf("%+v", alone)
		}
		f.access.allow(ann, "", domain.PermStorageReadTotals)
		f.access.allow(ann, f.box.ID, domain.PermStoragePrune)
		if got, err := f.storage.Usage(ctx, ann, "", app.PageRequest{}); err != nil || !got.Totals || got.Buckets[0].Reclaimable != nil || *got.Total != *alone.VisibleLive {
			f.Errorf("%+v, %v", got, err)
		}
		// With both permissions; what the hidden mailbox shares can't be freed.
		f.access.allow(ann, "", domain.PermStorageReadReclaim)
		if got, err := f.storage.Usage(ctx, ann, "", app.PageRequest{}); err != nil || got.Buckets[0].Reclaimable == nil || *got.Buckets[0].Reclaimable != 0 {
			f.Errorf("%+v, %v", got, err)
		}
		f.access.allow(ann, hidden.ID, domain.PermMailboxRead)
		one, err := f.storage.Usage(ctx, ann, domain.BucketMailbox, app.PageRequest{Size: 1})
		f.ok(err)
		if len(one.Buckets) != 1 || one.Next == "" || *one.VisibleLive != *alone.VisibleLive {
			f.Fatalf("shared bytes count twice: %+v", one)
		}
		two, err := f.storage.Usage(ctx, ann, domain.BucketMailbox, app.PageRequest{Size: 1, Token: one.Next})
		if f.ok(err); len(two.Buckets) != 1 || two.Next != "" || two.Buckets[0].ID == one.Buckets[0].ID {
			f.Errorf("%+v", two)
		}
		_, err = f.storage.Usage(ctx, ann, domain.BucketQuarantine, app.PageRequest{Size: 1, Token: one.Next})
		f.fails(err, domain.ErrInvalid)
		_, err = f.storage.Usage(ctx, ben, domain.BucketMailbox, app.PageRequest{Size: 1, Token: one.Next})
		f.fails(err, domain.ErrInvalid)
		if none, err := f.storage.Usage(ctx, ben, "", app.PageRequest{}); err != nil || none.VisibleLive == nil || *none.VisibleLive != 0 || len(none.Buckets) != 0 {
			f.Errorf("%+v, %v", none, err)
		}
	})
}

// unsummarized has items as they were before their summary was stored with them.
type unsummarized struct{ domain.QuarantineStore }

func (s unsummarized) QuarantinedItems(ctx context.Context, p domain.Page) ([]domain.QuarantinedItem, error) {
	items, err := s.QuarantineStore.QuarantinedItems(ctx, p)
	for n := range items {
		items[n].Summary = nil
	}
	return items, err
}

func TestQuarantineListsItemsFromBeforeTheirSummary(t *testing.T) {
	each(t, func(f *fort) {
		ctx := f.Context()
		f.access.allow(ann, "", domain.PermQuarantineManage)
		in := app.NewInbound(app.InboundStores{Mailboxes: f.Store, Deliveries: f.Store, Routes: f.Store, Quarantine: unsummarized{f.Store}, Requests: f.Store, Garbage: f.Store},
			f.auth, f.objects, mailhtml.Reader{}, app.NewPager([]byte("synthetic"), f.now), f.now)
		f.ok(in.Receive(ctx, f.conn.ID, inbound("nobody@example.com")))
		large := inbound("nobody@example.com")
		large.SizeBytes = 1 << 40
		f.ok(in.Receive(ctx, f.conn.ID, large))
		items, _, err := in.Quarantined(ctx, ann, app.PageRequest{})
		f.ok(err)
		if len(items) != 2 || items[0].Summary == nil || items[0].Summary.From.Address != "kim@example.org" || items[0].Summary.Subject != "Secret subject" || items[1].Summary != nil {
			f.Fatalf("%+v", items)
		}
		// Of one over a limit there is nothing to show, nor to release.
		m, err := in.QuarantinedMessage(ctx, ann, items[1].ID)
		f.ok(err)
		if m.Content.BodyText != "" || m.Item.Reason != domain.QuarantineLimit {
			f.Errorf("%+v", m)
		}
		f.access.allow(ann, f.box.ID, domain.PermMailboxRead)
		if o, err := in.Release(ctx, ann, items[1].ID, f.box.ID, 1, "key"); err != nil || o != app.Rejected {
			f.Errorf("%s, %v", o, err)
		}
	})
}
