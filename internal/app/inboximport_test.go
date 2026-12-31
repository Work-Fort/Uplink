// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailhtml"
	"github.com/Work-Fort/Uplink/internal/infra/mailservertest"
	"github.com/Work-Fort/Uplink/internal/infra/sqlstore"
)

// whole is the access of a test with all that Hive can say.
type whole struct{ *access }

func (w whole) Directory() domain.Directory {
	d := w.access.Directory()
	if d.PrincipalsFresh() {
		d.Bundles, d.BundlesFresh = &domain.Bundles{Version: "1"}, true
	}
	return d
}

// importing has the policy revision of the test's access, and calls a test between
// reading an inbox and each write.
type importing struct {
	*sqlstore.Store
	access *access

	mu      sync.Mutex
	deliver func(n int) error // before the nth
	save    func() error
	n       int
}

func (s *importing) SetInboxImport(ctx context.Context, connection, mailbox string, p *domain.InboxPosition, next func(domain.InboxImportFacts) (domain.InboxImport, error)) (domain.InboxImport, error) {
	return s.Store.SetInboxImport(ctx, connection, mailbox, p, func(f domain.InboxImportFacts) (domain.InboxImport, error) {
		now, _ := s.access.CurrentPolicy(ctx)
		f.PolicyRevision = now.Revision
		return next(f)
	})
}

func (s *importing) DeliverImported(ctx context.Context, l domain.PullLease, c domain.MessageContent, to domain.Delivery) error {
	s.mu.Lock()
	hook := s.deliver
	s.n++
	n := s.n
	s.mu.Unlock()
	if hook != nil {
		if err := hook(n); err != nil {
			return err
		}
	}
	return s.Store.DeliverImported(ctx, l, c, to)
}

func (s *importing) SaveCheckpoint(ctx context.Context, l domain.PullLease, p domain.PullScope, checkpoint string) error {
	s.mu.Lock()
	hook := s.save
	s.mu.Unlock()
	if hook != nil {
		if err := hook(); err != nil {
			return err
		}
	}
	return s.Store.SaveCheckpoint(ctx, l, p, checkpoint)
}

// hooks replaces both.
func (s *importing) hooks(deliver func(int) error, save func() error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deliver, s.save, s.n = deliver, save, 0
}

// importer is a Fort whose own server has an inbox to import. No domain receives
// through it, unless a test says so.
type importer struct {
	*own
	store   *importing
	imports *app.InboxImports
	admin   *app.Admin
	target  domain.Mailbox
	pops    []mailservertest.Stored
}

func eachImporter(t *testing.T, test func(f *importer)) {
	t.Helper()
	eachOwn(t, func(o *own) {
		o.bind(o.domain.ID, "")
		f := &importer{own: o, store: &importing{Store: o.Store, access: o.access}, target: o.mailbox("Books", "books@example.com")}
		f.auth = app.NewAuthorizer(f.access, f.access, whole{f.access})
		pages := app.NewPager([]byte("synthetic"), f.now)
		f.imports = app.NewInboxImports(app.InboxImportStores{Providers: f.Store, Mailboxes: f.Store, Imports: f.store}, f.auth, f.adapters, f.secret, pages)
		f.admin = app.NewAdmin(app.AdminStores{Providers: f.Store, Mailboxes: f.Store, Imports: f.Store}, f.auth, f.adapters, f.secret, pages, f.now)
		f.pull = app.NewPuller(f.store, f.adapters, f.secret, f.in, f.now)
		f.access.allow(ann, "", domain.PermProviderManage, domain.PermMailboxManage)
		test(f)
	})
}

// consent is what ann would send after a preview now.
func (f *importer) consent(box domain.Mailbox, mode domain.ImportMode) domain.SetInboxImport {
	f.Helper()
	p, err := f.imports.Preview(f.Context(), ann, f.conn.ID, box.ID, mode, app.PageRequest{})
	f.ok(err)
	r := domain.SetInboxImport{MailboxID: box.ID, Mode: mode, ExpectedConnectionRevision: p.Connection.Revision, ExpectedMailboxRevision: p.Mailbox.Revision,
		ExpectedFingerprint: p.Source.AccountFingerprint, ExpectedDigest: p.Digest, Confirm: true, AcknowledgesWholeInbox: true}
	if p.Existing != nil {
		r.ExpectedBindingRevision = &p.Existing.Revision
	}
	return r
}

func (f *importer) set(box domain.Mailbox, mode domain.ImportMode) domain.InboxImport {
	f.Helper()
	v, err := f.imports.Set(f.Context(), ann, f.conn.ID, f.consent(box, mode))
	f.ok(err)
	return v.InboxImport
}

func (f *importer) last(want domain.ImportState, why domain.ImportEnd) domain.InboxImport {
	f.Helper()
	b, err := f.LastInboxImport(f.Context(), f.conn.ID)
	f.ok(err)
	if b.State != want || b.Reason != why {
		f.Errorf("the binding is %s (%s), want %s (%s)", b.State, b.Reason, want, why)
	}
	return b
}

// has compares the texts in a mailbox, the oldest first.
func (f *importer) has(box domain.Mailbox, want ...string) {
	f.Helper()
	found, err := f.Deliveries(f.Context(), domain.DeliveryFilter{MailboxID: box.ID}, domain.Page{Limit: 200})
	f.ok(err)
	var got []string
	for _, s := range slices.Backward(found) {
		d, c, err := f.Delivery(f.Context(), box.ID, s.ID)
		f.ok(err)
		got = append(got, strings.TrimSpace(c.BodyText))
		if s.Provenance != domain.InboxImported || d.Provenance != domain.InboxImported || d.Import == nil || d.Import.ConnectionID != f.conn.ID || len(d.Bcc) != 0 {
			f.Errorf("%+v by %+v", d, d.Import)
		}
	}
	if !slices.Equal(got, want) {
		f.Errorf("%s has %q, want %q", box.Name, got, want)
	}
}

func (f *importer) held(want ...domain.QuarantineReason) {
	f.Helper()
	items, err := f.QuarantinedItems(f.Context(), domain.Page{Limit: 100})
	f.ok(err)
	var got []domain.QuarantineReason
	for _, i := range items {
		got = append(got, i.Reason)
	}
	if !slices.Equal(got, want) {
		f.Errorf("quarantine has %v, want %v", got, want)
	}
}

// each protocol: arrive adds mail to the inbox that it reads.
func eachProtocol(t *testing.T, test func(f *importer, arrive func(raw ...string))) {
	t.Helper()
	for _, protocol := range []string{"imap", "pop3"} {
		t.Run(protocol, func(t *testing.T) {
			eachImporter(t, func(f *importer) {
				if protocol == "imap" {
					test(f, f.imap.Add)
					return
				}
				f.secret.set("pop3", 995)
				test(f, func(raw ...string) {
					for _, m := range raw {
						f.pops = append(f.pops, mailservertest.Stored{UIDL: fmt.Sprint("u", len(f.pops)), Raw: m})
					}
					f.pop.Set(slices.Clone(f.pops)...)
				})
			})
		})
	}
}

func mailOf(headers, text string) string {
	return "From: Kim <kim@example.org>\r\n" + headers + "Subject: Plans\r\nMessage-ID: <" + text + "@example.org>\r\n\r\n" + text + "\r\n"
}

// Everything goes to the one mailbox, whoever a header names, and nothing is changed
// on the server.
func TestImportTakesTheWholeInbox(t *testing.T) {
	eachProtocol(t, func(f *importer, arrive func(...string)) {
		arrive(mailOf("To: team@example.com\r\n", "old"))
		b := f.set(f.target, domain.ImportIncludeExisting)
		arrive(mailOf("To: team@example.com\r\nCc: team@example.com\r\nDelivered-To: team@example.com\r\nX-Original-To: team@example.com\r\n", "misleading"),
			mailOf("", "nobody"), mailOf("Bcc: team@example.com\r\n", "bcc"), mailOf("To: someone@example.net\r\n", "forwarded"))
		f.look()
		f.look()
		f.has(f.target, "old", "misleading", "nobody", "bcc", "forwarded")
		f.has(f.box)
		f.held()
		found, err := f.Deliveries(f.Context(), domain.DeliveryFilter{MailboxID: f.target.ID}, domain.Page{Limit: 1})
		f.ok(err)
		d, _, err := f.Delivery(f.Context(), f.target.ID, found[0].ID)
		f.ok(err)
		if want := (domain.ImportProvenance{BindingID: b.ID, ConnectionID: f.conn.ID, Protocol: b.Source.Protocol, AccountLabel: "Own", Folder: b.Source.Folder}); *d.Import != want {
			f.Errorf("%+v, want %+v", *d.Import, want)
		}
		if f.imap.Has("STORE", "EXPUNGE", "SELECT") || f.pop.Has("DELE") {
			f.Error("the account was changed")
		}
		// It proves nothing about any domain.
		now, err := f.Domain(f.Context(), f.domain.ID)
		f.ok(err)
		if now.Proven(domain.Inbound) || now.Inbound.EnvelopeProven {
			f.Errorf("%+v", now.Inbound)
		}
	})
}

func TestImportOfNewMail(t *testing.T) {
	eachProtocol(t, func(f *importer, arrive func(...string)) {
		arrive(mailOf("", "old"))
		r := f.consent(f.target, domain.ImportNewOnly)
		arrive(mailOf("", "before the set"))
		_, err := f.imports.Set(f.Context(), ann, f.conn.ID, r)
		f.ok(err)
		arrive(mailOf("", "before the poll"))
		f.look()
		f.has(f.target, "before the poll")
		arrive(mailOf("", "new"))
		f.look()
		f.has(f.target, "before the poll", "new")
		// Another one starts for itself, and leaves out what this one hadn't read.
		arrive(mailOf("", "missed"))
		f.set(f.box, domain.ImportNewOnly)
		arrive(mailOf("", "later"))
		f.look()
		f.has(f.target, "before the poll", "new")
		f.has(f.box, "later")
	})
}

func TestImportNeedsABaseline(t *testing.T) {
	eachProtocol(t, func(f *importer, arrive func(...string)) {
		arrive(mailOf("", "old"))
		first := f.set(f.target, domain.ImportNewOnly)
		r := f.consent(f.box, domain.ImportNewOnly)
		f.net.Name(mailservertest.Host, "127.0.0.1") // where nobody connects to
		if _, err := f.imports.Set(f.Context(), ann, f.conn.ID, r); !errors.Is(err, domain.ErrProviderUnavailable) {
			f.Errorf("got %v", err)
		}
		f.net.Name(mailservertest.Host, mailservertest.IP)
		if got := f.last(domain.ImportActive, ""); got != first {
			f.Errorf("the binding is %+v, was %+v", got, first)
		}
		arrive(mailOf("", "new"))
		f.look()
		f.has(f.target, "new")
		f.has(f.box)
	})
}

// One more batch than fits, and one that a failure cuts short.
func TestImportGoesOnAfterAFailure(t *testing.T) {
	eachProtocol(t, func(f *importer, arrive func(...string)) {
		var want []string
		for i := range 45 {
			want = append(want, fmt.Sprintf("m%02d", i))
			arrive(mailOf("", want[i]))
		}
		f.set(f.target, domain.ImportIncludeExisting)
		f.store.hooks(func(n int) error {
			if n == 30 {
				return errors.New("the disk is full")
			}
			return nil
		}, nil)
		f.later(2 * time.Minute)
		if f.pull.Once(f.Context()) == nil {
			f.Error("nobody noticed that a message wasn't stored")
		}
		f.has(f.target, want[:29]...)
		f.store.hooks(nil, nil)
		f.look()
		f.has(f.target, want...)
		f.look()
		f.has(f.target, want...)
	})
}

// What ends or replaces the import while mail is on its way.
func TestImportEndsDuringAPull(t *testing.T) {
	for name, c := range map[string]struct {
		change func(f *importer)
		state  domain.ImportState
		why    domain.ImportEnd
	}{
		"revoked": {func(f *importer) {
			_, err := f.imports.Revoke(f.Context(), ann, f.conn.ID, 1)
			f.ok(err)
		}, domain.ImportRevoked, domain.ImportUserRevoked},
		"replaced": {func(f *importer) { f.set(f.box, domain.ImportNewOnly) }, domain.ImportActive, ""},
		"off": {func(f *importer) {
			off := false
			_, err := f.admin.UpdateConnection(f.Context(), ann, f.conn.ID, domain.ConnectionPatch{ExpectedRevision: 1, Enabled: &off})
			f.ok(err)
		}, domain.ImportActive, ""},
	} {
		t.Run(name, func(t *testing.T) {
			eachProtocol(t, func(f *importer, arrive func(...string)) {
				arrive(mailOf("", "one"), mailOf("", "two"), mailOf("", "three"))
				f.set(f.target, domain.ImportIncludeExisting)
				f.store.hooks(func(n int) error {
					if n == 2 {
						c.change(f)
					}
					return nil
				}, nil)
				f.look()
				f.has(f.target, "one") // which was stored before
				f.has(f.box)
				f.last(c.state, c.why)
				f.held()
			})
		})
		// Everything is stored, but the position isn't. A new consent for the same
		// mailbox reads it again, without a second copy.
		t.Run(name+" before the position", func(t *testing.T) {
			eachImporter(t, func(f *importer) {
				f.imap.Add(mailOf("", "one"), mailOf("", "two"))
				b := f.set(f.target, domain.ImportIncludeExisting)
				once := sync.OnceFunc(func() { c.change(f) })
				f.store.hooks(nil, func() error { once(); return nil })
				f.look()
				f.has(f.target, "one", "two")
				f.last(c.state, c.why)
				started, err := f.PullStarted(f.Context(), domain.PullLease{Connection: f.conn, Bindings: fmt.Sprintf("import %s %d", b.ID, b.Revision)})
				f.ok(err)
				if started {
					f.Error("the position was stored")
				}
			})
		})
	}
}

// A new consent for the same mailbox reads all again, without second copies.
func TestImportAgain(t *testing.T) {
	eachProtocol(t, func(f *importer, arrive func(...string)) {
		arrive(mailOf("", "one"), mailOf("", "two"))
		b := f.set(f.target, domain.ImportIncludeExisting)
		f.look()
		_, err := f.imports.Revoke(f.Context(), ann, f.conn.ID, b.Revision)
		f.ok(err)
		arrive(mailOf("", "three"))
		f.look()
		f.has(f.target, "one", "two")
		f.set(f.target, domain.ImportIncludeExisting)
		f.look()
		f.has(f.target, "one", "two", "three")
	})
}

// without has lost a mailbox.
type without struct {
	domain.MailboxStore
	id string
}

func (w without) Mailbox(ctx context.Context, id string) (domain.Mailbox, error) {
	if id == w.id {
		return domain.Mailbox{}, domain.ErrNotFound
	}
	return w.MailboxStore.Mailbox(ctx, id)
}

func TestImportEndsWithTheMailbox(t *testing.T) {
	eachImporter(t, func(f *importer) {
		f.imap.Add(mailOf("", "one"))
		f.set(f.target, domain.ImportIncludeExisting)
		in := app.NewInbound(app.InboundStores{Mailboxes: without{f.Store, f.target.ID}, Deliveries: f.Store, Routes: f.Store, Quarantine: f.Store, Requests: f.Store, Garbage: f.Store},
			f.auth, f.objects, mailhtml.Reader{}, app.NewPager([]byte("synthetic"), f.now), f.now)
		f.pull = app.NewPuller(f.store, f.adapters, f.secret, in, f.now)
		before := len(f.imap.Lines())
		f.look()
		f.last(domain.ImportRevoked, domain.ImportMailboxDeleted)
		f.has(f.target)
		if len(f.imap.Lines()) != before {
			f.Error("read an inbox for a mailbox that is gone")
		}
	})
}

func TestImportEndsWithTheAccount(t *testing.T) {
	folder := func(name string) string {
		s := mailservertest.Section(993, "implicit")
		s["folder"] = name
		return mailservertest.Secret(object{"imap": s})
	}
	for name, change := range map[string]func(f *importer){
		"protocol": func(f *importer) { f.secret.set("pop3", 995) },
		"folder":   func(f *importer) { f.secret.value.Store(folder("Archive")) },
		"port":     func(f *importer) { f.secret.set("imap", 994) },
	} {
		for _, during := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, during a pull: %v", name, during), func(t *testing.T) {
				eachImporter(t, func(f *importer) {
					f.pop.Set(mailservertest.Stored{UIDL: "1", Raw: mailOf("", "other")})
					f.imap.Add(mailOf("", "one"), mailOf("", "two"))
					old := f.consent(f.target, domain.ImportIncludeExisting)
					_, err := f.imports.Set(f.Context(), ann, f.conn.ID, old)
					f.ok(err)
					var want []string
					if during {
						want = []string{"one"}
						f.store.hooks(func(n int) error {
							if n == 1 {
								change(f)
							}
							return nil
						}, nil)
					} else {
						change(f)
					}
					f.look()
					f.has(f.target, want...)
					if b := f.last(domain.ImportRevoked, domain.ImportAccountChanged); b.RevokedBy != (domain.Actor{}) {
						f.Errorf("%+v ended it", b.RevokedBy)
					}
					// The way back is a new consent.
					f.secret.set("imap", 993)
					f.look()
					f.has(f.target, want...)
					_, err = f.imports.Set(f.Context(), ann, f.conn.ID, old)
					f.fails(err, domain.ErrConsentConflict)
				})
			})
		}
	}
}

// A new password, or a new name of the same secret, is still the same inbox. Another
// inbox under a new name ends the import at once, also when the connection is off.
func TestImportAndANewCredential(t *testing.T) {
	eachImporter(t, func(f *importer) {
		f.set(f.target, domain.ImportNewOnly)
		off, ref, other := false, "own-2", "own-3"
		_, err := f.admin.UpdateConnection(f.Context(), ann, f.conn.ID, domain.ConnectionPatch{ExpectedRevision: 1, CredentialRef: &ref})
		f.ok(err)
		f.imap.Add(mailOf("", "one"))
		f.look()
		f.has(f.target, "one")
		f.last(domain.ImportActive, "")
		f.secret.set("pop3", 995)
		_, err = f.admin.UpdateConnection(f.Context(), ann, f.conn.ID, domain.ConnectionPatch{ExpectedRevision: 2, CredentialRef: &other, Enabled: &off})
		f.ok(err)
		f.last(domain.ImportRevoked, domain.ImportAccountChanged)
	})
}

// Old mail comes in only at the start.
func TestImportAndAnotherEpoch(t *testing.T) {
	for _, mode := range []domain.ImportMode{domain.ImportNewOnly, domain.ImportIncludeExisting} {
		t.Run(string(mode), func(t *testing.T) {
			eachImporter(t, func(f *importer) {
				f.set(f.target, mode)
				f.look() // an empty inbox is a start, too
				f.imap.Add(mailOf("", "one"))
				f.look()
				f.imap.Reset(2)
				f.imap.Add(mailOf("", "again"), mailOf("", "again"))
				f.look()
				f.has(f.target, "one")
				f.imap.Add(mailOf("", "new"))
				f.look()
				f.has(f.target, "one", "new")
			})
		})
	}
	t.Run("before the first poll", func(t *testing.T) {
		eachImporter(t, func(f *importer) {
			f.imap.Reset(2)
			f.imap.Add(mailOf("", "old"))
			f.set(f.target, domain.ImportIncludeExisting)
			f.imap.Reset(3)
			f.imap.Add(mailOf("", "one"))
			f.look()
			f.has(f.target, "one")
		})
	})
}

func TestImportAndUIDLs(t *testing.T) {
	eachImporter(t, func(f *importer) {
		f.secret.set("pop3", 995)
		m := func(id, text string) mailservertest.Stored {
			return mailservertest.Stored{UIDL: id, Raw: mailOf("", text)}
		}
		f.pop.Set(m("a", "old"), m("b", "old"))
		f.set(f.target, domain.ImportNewOnly)
		f.pop.Set(m("c", "new"), m("b", "old")) // in any order, and one is gone
		f.look()
		f.pop.Set(m("c", "new"))
		f.look()
		f.pop.Set(m("a", "old"), m("b", "old"), m("c", "new"), m("d", "newer")) // a short list was only for a while
		f.look()
		f.has(f.target, "new", "newer")
	})
}

// The quarantine stays as it is, limits hold, and without a consent all is as before.
func TestImportAndTheQuarantine(t *testing.T) {
	eachImporter(t, func(f *importer) {
		f.bind(f.domain.ID, f.conn.ID)
		f.verify()
		f.look()
		f.imap.Add(pulled("before"))
		f.look()
		f.held(unproven)
		b := f.set(f.target, domain.ImportNewOnly)
		f.imap.Add("broken", mailOf("", "good"))
		f.look()
		f.has(f.target, "good")
		f.has(f.box)
		f.held(unproven, limit) // the broken one names nobody, and isn't lost
		_, err := f.imports.Revoke(f.Context(), ann, f.conn.ID, b.Revision)
		f.ok(err)
		f.look()
		f.imap.Add(pulled("after"))
		f.look()
		f.has(f.target, "good")
		f.has(f.box)
		f.held(unproven, limit, unproven)
	})
}

// A pull for the domains that was under way can't take the new import's position.
func TestImportStartsDuringAnotherPull(t *testing.T) {
	eachImporter(t, func(f *importer) {
		f.bind(f.domain.ID, f.conn.ID)
		f.look()
		f.imap.Add(pulled("before"))
		f.store.hooks(nil, sync.OnceValue(func() error {
			f.set(f.target, domain.ImportNewOnly)
			f.imap.Add(mailOf("", "after"))
			return nil
		}))
		f.look()
		f.look()
		f.has(f.target, "after")
	})
}

func TestWhoMayConsent(t *testing.T) {
	eachImporter(t, func(f *importer) {
		ctx := f.Context()
		r := f.consent(f.target, domain.ImportNewOnly)
		cat, service := domain.Caller{Kind: domain.KindUser, ID: "cat"}, domain.Caller{Kind: "service", ID: "ann"}
		try := func(by domain.Caller, preview, revoke error) {
			f.Helper()
			_, err := f.imports.Preview(ctx, by, f.conn.ID, f.target.ID, domain.ImportNewOnly, app.PageRequest{})
			f.fails(err, preview)
			_, err = f.imports.Set(ctx, by, f.conn.ID, r)
			f.fails(err, preview)
			_, err = f.imports.Revoke(ctx, by, f.conn.ID, 1)
			f.fails(err, revoke)
		}
		_, err := f.imports.Set(ctx, ann, f.conn.ID, r)
		f.ok(err)
		f.access.allow(ben, "", domain.PermMailboxManage) // but no connections
		f.access.allow(dev, "", domain.PermProviderManage, domain.PermMailboxManage)
		f.access.allow(cat, "", domain.PermProviderManage)
		denied := domain.ErrPermissionDenied
		try(ben, denied, denied)
		try(dev, denied, denied)
		try(service, denied, denied)
		try(cat, domain.ErrNotFound, denied)
		v, err := f.imports.Import(ctx, cat, f.conn.ID)
		f.ok(err)
		if v.MailboxName != "" || v.MailboxID != f.target.ID {
			f.Errorf("%+v", v)
		}
		f.access.allow(cat, f.target.ID, domain.PermMailboxRead)
		try(cat, denied, denied)
		if v, err = f.imports.Import(ctx, cat, f.conn.ID); err != nil || v.MailboxName != "Books" {
			f.Errorf("%+v, %v", v, err)
		}
		_, err = f.imports.Import(ctx, ben, f.conn.ID)
		f.fails(err, denied)
		f.last(domain.ImportActive, "")
	})
}

// Readers of a sensitive mailbox are only those with a direct right to just that, and
// without the whole directory nobody is told of any.
func TestReadersOfASensitiveMailbox(t *testing.T) {
	eachImporter(t, func(f *importer) {
		ctx := f.Context()
		box, err := f.CreateMailbox(ctx, domain.Mailbox{Name: "Payroll", Class: domain.MailboxHuman, Sensitive: true})
		f.ok(err)
		f.access.allow(ben, box.ID, domain.PermMailboxReadSens)
		f.access.allow(domain.Caller{Kind: domain.KindUser, ID: "cat"}, box.ID, domain.PermMailboxRead)
		f.access.allow(dev, box.ID, domain.PermMailboxRead, domain.PermMailboxReadSens)
		p, err := f.imports.Preview(ctx, ann, f.conn.ID, box.ID, domain.ImportNewOnly, app.PageRequest{})
		f.ok(err)
		if !slices.Equal(p.Readers, []domain.Reader{{Principal: "agent:agt_dev", Kind: domain.ReaderAgent}, {Principal: "user:ben", Kind: domain.ReaderUser}}) || p.Total != 2 || !p.Agents || p.Groups || p.Everyone {
			f.Errorf("%+v", p)
		}
		r := f.consent(box, domain.ImportNewOnly)
		f.access.setStale(true)
		_, err = f.imports.Preview(ctx, ann, f.conn.ID, box.ID, domain.ImportNewOnly, app.PageRequest{})
		f.fails(err, domain.ErrDirectoryUnavailable)
		_, err = f.imports.Set(ctx, ann, f.conn.ID, r)
		f.fails(err, domain.ErrDirectoryUnavailable)
		f.access.setStale(false)
		f.access.allow(domain.Caller{Kind: domain.KindUser, ID: "eve"}, box.ID, domain.PermMailboxDraft)
		_, err = f.imports.Set(ctx, ann, f.conn.ID, r)
		f.fails(err, domain.ErrConsentConflict) // the policy is another one, whatever it changed
	})
}
