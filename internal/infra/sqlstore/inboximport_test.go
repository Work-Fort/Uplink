// SPDX-License-Identifier: Apache-2.0

package sqlstore_test

import (
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/sqlstore"
)

var importer = domain.Actor{Kind: domain.KindUser, ID: "ann", Issuer: "https://id.example.com"}

func (f *fixture) raw() *sql.DB {
	f.Helper()
	driver, dsn := "sqlite", "file:"+f.db+"?_pragma=busy_timeout(5000)"
	if sqlstore.IsPostgres(f.db) {
		driver, dsn = "pgx", f.db
	}
	db, err := sql.Open(driver, dsn)
	f.fails(err, nil)
	f.Cleanup(func() { _ = db.Close() })
	return db
}

// audit is what the record has, in order.
func (f *fixture) audit() (out []string) {
	f.Helper()
	rows, err := f.raw().QueryContext(f.Context(), `SELECT action, reason, actor_id, mailbox_id FROM inbox_import_audit ORDER BY id`)
	f.fails(err, nil)
	defer rows.Close() //nolint:errcheck // only read
	for rows.Next() {
		var action, reason, actor, mailbox string
		f.fails(rows.Scan(&action, &reason, &actor, &mailbox), nil)
		f.equal(strings.HasPrefix(mailbox, "mbx_"), true)
		out = append(out, strings.TrimSpace(action+" "+reason+" "+actor))
	}
	f.fails(rows.Err(), nil)
	return out
}

func inboxSource() domain.InboxSource {
	return domain.InboxSource{Protocol: domain.InboxIMAP, Host: "mail.example.net", Port: 993, Username: "team@example.com", Folder: "INBOX", AccountFingerprint: "a"}
}

func consent(domain.InboxImportFacts) (domain.InboxImport, error) {
	return domain.InboxImport{Mode: domain.ImportNewOnly, Source: inboxSource(), ConsentDigest: "d", PolicyRevision: 3, BundlesVersion: "v", AuthorizedBy: importer}, nil
}

func (f *fixture) inbox() (domain.ProviderConnection, domain.Mailbox) {
	f.Helper()
	c := must(f.CreateConnection(f.Context(), domain.ProviderConnection{Name: "Own", Adapter: domain.AdapterIMAPSMTP, CredentialRef: "own", Enabled: true}))(f)
	return c, must(f.CreateMailbox(f.Context(), domain.Mailbox{Name: "Team", Class: domain.MailboxHuman}))(f)
}

func TestInboxImports(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		c, box := f.inbox()
		_, err := f.LastInboxImport(ctx, c.ID)
		f.fails(err, domain.ErrNotFound)
		_, err = f.RevokeInboxImport(ctx, c.ID, 1, importer)
		f.fails(err, domain.ErrNotFound)

		scope := domain.PullScope{AccountFingerprint: "a", Protocol: "imap", Folder: "INBOX", Epoch: "7"}
		one := must(f.SetInboxImport(ctx, c.ID, box.ID, &domain.InboxPosition{Scope: scope, Checkpoint: "41"}, consent))(f)
		f.equal(must(f.LastInboxImport(ctx, c.ID))(f), one)
		f.equal([]any{one.Revision, one.State, one.MailboxID, one.MailboxClass, one.Source}, []any{int64(1), domain.ImportActive, box.ID, domain.MailboxHuman, inboxSource()})

		// A refusal changes nothing.
		refused := errors.New("no")
		_, err = f.SetInboxImport(ctx, c.ID, box.ID, nil, func(got domain.InboxImportFacts) (domain.InboxImport, error) {
			f.equal([]any{*got.Last, got.Connection, got.Mailbox, got.PolicyRevision}, []any{one, c, box, int64(0)})
			return domain.InboxImport{}, refused
		})
		f.fails(err, refused)
		f.equal(must(f.LastInboxImport(ctx, c.ID))(f), one)

		// No domain is needed to be read.
		now := time.Now()
		l := must(f.ClaimPull(ctx, []domain.AdapterKind{domain.AdapterIMAPSMTP}, now, now.Add(time.Hour)))(f)
		f.equal(*l.Import, one)
		at, found, err := f.Checkpoint(ctx, l, scope)
		f.fails(err, nil)
		f.equal([]any{at, found}, []any{"41", true})

		two := must(f.SetInboxImport(ctx, c.ID, box.ID, nil, consent))(f)
		f.equal([]any{two.Revision, two.ID != one.ID}, []any{int64(3), true})
		_, found, err = f.Checkpoint(ctx, l, scope)
		f.fails(err, nil)
		f.equal(found, false) // the baseline ended with its import
		f.fails(f.SaveCheckpoint(ctx, l, scope, "42"), domain.ErrStateConflict)

		f.fails(f.EndInboxImport(ctx, one, domain.ImportAccountChanged), nil) // too late
		f.equal(must(f.LastInboxImport(ctx, c.ID))(f), two)
		f.fails(f.EndInboxImport(ctx, two, domain.ImportAccountChanged), nil)
		_, err = f.RevokeInboxImport(ctx, c.ID, 3, importer)
		f.fails(err, domain.ErrRevisionConflict)
		_, err = f.RevokeInboxImport(ctx, c.ID, 4, importer)
		f.fails(err, domain.ErrStateConflict)

		three := must(f.SetInboxImport(ctx, c.ID, box.ID, nil, consent))(f)
		got := must(f.RevokeInboxImport(ctx, c.ID, three.Revision, importer))(f)
		f.equal([]any{got.Revision, got.Reason, got.RevokedBy, got.RevokedAt.IsZero()}, []any{int64(6), domain.ImportUserRevoked, importer, false})

		must(f.SetInboxImport(ctx, c.ID, box.ID, nil, consent))(f)
		f.fails(f.DeleteConnection(ctx, importer, c.ID, c.Revision), nil)
		last := must(f.LastInboxImport(ctx, c.ID))(f)
		f.equal([]any{last.State, last.Reason, last.RevokedBy}, []any{domain.ImportRevoked, domain.ImportConnectionDeleted, importer})
		f.equal(f.audit(), []string{"ENABLED  ann", "REVOKED REMAPPED ann", "ENABLED  ann", "REVOKED ACCOUNT_CHANGED", "ENABLED  ann", "REVOKED USER_REVOKED ann",
			"ENABLED  ann", "REVOKED CONNECTION_DELETED ann"})

		_, err = f.SetInboxImport(ctx, c.ID, box.ID, nil, consent)
		f.fails(err, domain.ErrNotFound)
	})
}

// Each write checks for itself that the import still is what was leased.
func TestImportedWrites(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		c, box := f.inbox()
		other := must(f.CreateMailbox(ctx, domain.Mailbox{Name: "Other", Class: domain.MailboxHuman}))(f)
		must(f.SetInboxImport(ctx, c.ID, box.ID, nil, consent))(f)
		now := time.Now()
		l := must(f.ClaimPull(ctx, []domain.AdapterKind{domain.AdapterIMAPSMTP}, now, now.Add(time.Hour)))(f)
		scope := domain.PullScope{AccountFingerprint: "a", Protocol: "imap", Folder: "INBOX", Epoch: "1"}
		to := domain.Delivery{MailboxID: box.ID, Direction: domain.Inbound, Folder: domain.FolderInbox, Provenance: domain.InboxImported, Source: domain.InboundSource{ConnectionID: c.ID, MessageID: "1"},
			Import: &domain.ImportProvenance{BindingID: l.Import.ID, ConnectionID: c.ID, Protocol: domain.InboxIMAP, AccountLabel: "Own", Folder: "INBOX"}}
		stored := func(want int) {
			f.Helper()
			f.equal(len(must(f.Deliveries(ctx, domain.DeliveryFilter{MailboxID: box.ID}, domain.Page{Limit: 9}))(f)), want)
			f.equal(len(must(f.Deliveries(ctx, domain.DeliveryFilter{MailboxID: other.ID}, domain.Page{Limit: 9}))(f)), 0)
		}
		refused := func(l domain.PullLease) {
			f.Helper()
			next := to
			next.Source.MessageID = "2"
			f.fails(f.DeliverImported(ctx, l, domain.MessageContent{}, next), domain.ErrStateConflict)
			f.fails(f.QuarantineImported(ctx, l, domain.QuarantinedItem{ConnectionID: c.ID, Reason: domain.QuarantineLimit}), domain.ErrStateConflict)
			f.fails(f.SaveCheckpoint(ctx, l, scope, "9"), domain.ErrStateConflict)
			stored(1)
			f.equal(len(must(f.QuarantinedItems(ctx, domain.Page{Limit: 9}))(f)), 0)
		}
		f.fails(f.DeliverImported(ctx, l, domain.MessageContent{}, to), nil)
		f.fails(f.DeliverImported(ctx, l, domain.MessageContent{}, to), nil) // again, for nothing
		stored(1)
		found := must(f.Deliveries(ctx, domain.DeliveryFilter{MailboxID: box.ID}, domain.Page{Limit: 9}))(f)
		f.equal(found[0].Provenance, domain.InboxImported)
		d, _, err := f.Delivery(ctx, box.ID, found[0].ID)
		f.fails(err, nil)
		f.equal(d.Import, to.Import)

		elsewhere := to
		elsewhere.MailboxID = other.ID
		f.fails(f.DeliverImported(ctx, l, domain.MessageContent{}, elsewhere), domain.ErrStateConflict)
		for _, p := range []domain.PullScope{{AccountFingerprint: "b", Protocol: "imap", Folder: "INBOX"}, {AccountFingerprint: "a", Protocol: "pop3", Folder: "INBOX"}, {AccountFingerprint: "a", Protocol: "imap", Folder: "Other"}} {
			f.fails(f.SaveCheckpoint(ctx, l, p, "9"), domain.ErrStateConflict)
		}
		for _, change := range []func(*domain.PullLease){
			func(l *domain.PullLease) { l.Token = "x" }, func(l *domain.PullLease) { l.Import.Revision++ }, func(l *domain.PullLease) { l.Import.Source.Folder = "Other" },
			func(l *domain.PullLease) { l.Import.Source.AccountFingerprint = "b" }, func(l *domain.PullLease) { l.Import.Source.Protocol = domain.InboxPOP3 },
			func(l *domain.PullLease) { l.Connection.CredentialRef = "other" },
		} {
			bad, b := l, *l.Import
			bad.Import = &b
			change(&bad)
			refused(bad)
		}
		f.fails(f.SaveCheckpoint(ctx, l, scope, "1"), nil)
		must(f.RevokeInboxImport(ctx, c.ID, 1, importer))(f)
		refused = func(l domain.PullLease) {
			f.Helper()
			f.fails(f.DeliverImported(ctx, l, domain.MessageContent{}, to), domain.ErrStateConflict)
			f.fails(f.SaveCheckpoint(ctx, l, scope, "9"), domain.ErrStateConflict)
			at, _, err := f.Checkpoint(ctx, l, scope)
			f.fails(err, nil)
			f.equal(at, "1")
		}
		refused(l)
	})
}

// A mailbox that is gone gets nothing, even before anybody ended its import.
func TestImportIntoADeletedMailbox(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		c, box := f.inbox()
		must(f.SetInboxImport(ctx, c.ID, box.ID, nil, consent))(f)
		now := time.Now()
		l := must(f.ClaimPull(ctx, []domain.AdapterKind{domain.AdapterIMAPSMTP}, now, now.Add(time.Hour)))(f)
		if _, err := f.raw().ExecContext(ctx, `DELETE FROM mailboxes`); err != nil {
			f.Fatal(err)
		}
		f.fails(f.DeliverImported(ctx, l, domain.MessageContent{}, domain.Delivery{MailboxID: box.ID, Direction: domain.Inbound, Folder: domain.FolderInbox}), domain.ErrStateConflict)
		f.fails(f.SaveCheckpoint(ctx, l, domain.PullScope{AccountFingerprint: "a", Protocol: "imap", Folder: "INBOX", Epoch: "1"}, "1"), domain.ErrStateConflict)
	})
}

// Of several people who agree at the same time, each replaces the one before, and one
// import is left.
func TestOneImportAtATime(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		c, box := f.inbox()
		var people sync.WaitGroup
		var first atomic.Int32
		for range 8 {
			people.Go(func() {
				_, err := f.SetInboxImport(ctx, c.ID, box.ID, nil, func(got domain.InboxImportFacts) (domain.InboxImport, error) {
					if got.Last != nil { // as with a consent that knows of none
						return domain.InboxImport{}, domain.ErrRevisionConflict
					}
					return consent(got)
				})
				if err == nil {
					first.Add(1)
				} else {
					f.fails(err, domain.ErrRevisionConflict)
				}
			})
		}
		people.Wait()
		f.equal(first.Load(), int32(1))
		f.equal(must(f.LastInboxImport(ctx, c.ID))(f).Revision, int64(1))
	})
}

// Mail from before there were imports came by a proven envelope.
func TestProvenanceOfOldMail(t *testing.T) {
	each(t, func(f *fixture) {
		ctx := f.Context()
		_, box := f.inbox()
		for _, d := range []domain.Direction{domain.Inbound, domain.Outbound} {
			must(f.Deliver(ctx, domain.MessageContent{Subject: string(d)}, []domain.Delivery{{MailboxID: box.ID, Direction: d, Folder: domain.FolderInbox}}))(f)
		}
		db := f.raw()
		undo := []string{`DROP TABLE blob_objects`, `DROP TABLE user_preferences`, `DROP TABLE inbox_import_bindings`, `DROP TABLE inbox_import_audit`, `ALTER TABLE quarantine DROP COLUMN summary`,
			`ALTER TABLE drafts DROP COLUMN body_html`, `ALTER TABLE message_contents DROP COLUMN body_html`,
			`DROP TABLE sender_importance`, `DROP INDEX deliveries_important`, `DROP INDEX deliveries_thread`, `DROP INDEX message_contents_message_id`,
			`DROP INDEX submission_recipients_address`, `ALTER TABLE deliveries DROP COLUMN is_important`,
			`DELETE FROM goose_db_version WHERE version_id >= 7`}
		for _, column := range []string{"inbound_provenance", "import_binding_id", "import_connection_id", "import_protocol", "import_account_label", "import_folder"} {
			undo = append(undo, `ALTER TABLE deliveries DROP COLUMN `+column)
		}
		for _, q := range undo {
			if _, err := db.ExecContext(ctx, q); err != nil {
				f.Fatal(q, err)
			}
		}
		again, err := sqlstore.Open(ctx, f.db)
		f.fails(err, nil)
		defer again.Close() //nolint:errcheck // only read
		for _, d := range must(again.Deliveries(ctx, domain.DeliveryFilter{MailboxID: box.ID}, domain.Page{Limit: 9}))(f) {
			want := domain.RecipientProvenance("")
			if d.Direction == domain.Inbound {
				want = domain.EnvelopeVerified
			}
			f.equal(d.Provenance, want)
		}
	})
}
