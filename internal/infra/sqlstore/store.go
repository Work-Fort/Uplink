// SPDX-License-Identifier: Apache-2.0

// Package sqlstore keeps Uplink's state in SQLite or PostgreSQL. Both run the
// same queries; only the migrations and the write lock differ.
package sqlstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver
	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // database/sql driver

	"github.com/Work-Fort/Uplink/internal/domain"
)

//go:embed migrations/*/*.sql
var migrations embed.FS

const (
	maxConns = 8
	// writeLock is the advisory lock that every write to PostgreSQL takes.
	writeLock = 0x75706c696e6b
)

// Store implements the storage ports.
//
// Writes run one at a time: SQLite allows no more, and on PostgreSQL an
// advisory lock does the same, so that a quota or a name can be checked and
// used in one transaction without another getting in between.
type Store struct {
	write    *sql.DB
	read     *sql.DB
	postgres bool
	path     string
	file     os.FileInfo // the SQLite file that was opened
}

var (
	_ domain.Pinger                 = (*Store)(nil)
	_ domain.ProviderStore          = (*Store)(nil)
	_ domain.DomainStore            = (*Store)(nil)
	_ domain.SenderStore            = (*Store)(nil)
	_ domain.SuppressionStore       = (*Store)(nil)
	_ domain.MailboxStore           = (*Store)(nil)
	_ domain.QuotaStore             = (*Store)(nil)
	_ domain.DeliveryStore          = (*Store)(nil)
	_ domain.DraftStore             = (*Store)(nil)
	_ domain.SubmissionStore        = (*Store)(nil)
	_ domain.SendAuthorizationStore = (*Store)(nil)
	_ domain.QuarantineStore        = (*Store)(nil)
	_ domain.EventStore             = (*Store)(nil)
	_ domain.IdempotencyStore       = (*Store)(nil)
	_ domain.PolicyStore            = (*Store)(nil)
	_ domain.RouteStore             = (*Store)(nil)
	_ domain.GarbageStore           = (*Store)(nil)
	_ domain.StorageStore           = (*Store)(nil)
	_ domain.WebhookStore           = (*Store)(nil)
	_ domain.PullStore              = (*Store)(nil)
	_ domain.InboxImportStore       = (*Store)(nil)
	_ domain.PreferencesStore       = (*Store)(nil)
)

// IsPostgres reports whether db is a PostgreSQL URL and not a file.
func IsPostgres(db string) bool {
	return strings.HasPrefix(db, "postgres://") || strings.HasPrefix(db, "postgresql://")
}

// Open opens a PostgreSQL URL or a SQLite file, which is created if needed,
// and brings its schema up to date.
func Open(ctx context.Context, db string) (*Store, error) {
	s := &Store{postgres: IsPostgres(db)}
	var err error
	if s.postgres {
		err = s.openPostgres(db)
	} else {
		err = s.openSQLite(db)
	}
	if err == nil {
		err = s.migrate(ctx)
	}
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

func (s *Store) openPostgres(dsn string) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return errors.New("open database: the PostgreSQL URL is malformed") // the cause may quote its password
	}
	db.SetMaxOpenConns(2 * maxConns)
	db.SetMaxIdleConns(maxConns)
	db.SetConnMaxIdleTime(5 * time.Minute)
	s.write, s.read = db, db
	return nil
}

func (s *Store) openSQLite(path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create database directory: %w", err)
	}
	// SQLite gives its sidecar files the mode of the database.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	s.path = path
	if s.file, err = os.Stat(path); err != nil {
		return err
	}
	if s.write, err = openPool(path, 1, "journal_mode(wal)", "synchronous(full)", "foreign_keys(on)"); err != nil {
		return err
	}
	s.read, err = openPool(path, maxConns, "query_only(on)")
	return err
}

func openPool(path string, conns int, pragmas ...string) (*sql.DB, error) {
	// busy_timeout comes first, so that it covers the other pragmas.
	q := url.Values{"_pragma": append([]string{"busy_timeout(5000)"}, pragmas...), "_txlock": {"immediate"}}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	return db, nil
}

func (s *Store) migrate(ctx context.Context) error {
	dir, dialect := "migrations/sqlite", goose.DialectSQLite3
	if s.postgres {
		dir, dialect = "migrations/postgres", goose.DialectPostgres
	}
	files, err := fs.Sub(migrations, dir)
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(dialect, s.write, files)
	if err != nil {
		return fmt.Errorf("prepare migrations: %w", err)
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	return nil
}

// Close closes every connection.
func (s *Store) Close() error {
	var errs []error
	if s.read != nil && s.read != s.write {
		errs = append(errs, s.read.Close())
	}
	if s.write != nil {
		errs = append(errs, s.write.Close())
	}
	return errors.Join(errs...)
}

// Ping implements domain.Pinger. A deleted SQLite file would go on answering,
// so it also checks that the file is still the one that was opened.
func (s *Store) Ping(ctx context.Context) error {
	if !s.postgres {
		file, err := os.Stat(s.path)
		if err != nil {
			return err
		}
		if !os.SameFile(file, s.file) {
			return errors.New("the database file was replaced")
		}
	}
	var n int
	return s.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM meta`).Scan(&n)
}

// newID returns an ID that sorts after those made before, so that lists are in
// the order in which things were made.
func newID(prefix string) string { return prefix + "_" + uuid.Must(uuid.NewV7()).String() }

func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func at(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// rebind writes the placeholders as PostgreSQL wants them. No query has a
// question mark of another kind.
func (s *Store) rebind(q string) string {
	if !s.postgres {
		return q
	}
	var b strings.Builder
	n := 0
	for _, c := range q {
		if c == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}

// querier is what reads need: the read pool, or a transaction.
type querier struct {
	s  *Store
	db interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
		QueryRowContext(context.Context, string, ...any) *sql.Row
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	}
}

func (s *Store) reader() querier { return querier{s, s.read} }

func (q querier) row(ctx context.Context, query string, args ...any) *sql.Row {
	return q.db.QueryRowContext(ctx, q.s.rebind(query), args...)
}

func (q querier) exec(ctx context.Context, query string, args ...any) error {
	_, err := q.db.ExecContext(ctx, q.s.rebind(query), args...)
	return err
}

// execOne fails with ErrNotFound when nothing was changed.
func (q querier) execOne(ctx context.Context, query string, args ...any) error {
	res, err := q.db.ExecContext(ctx, q.s.rebind(query), args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return domain.ErrNotFound
}

func (q querier) count(ctx context.Context, query string, args ...any) (n int64, err error) {
	err = q.row(ctx, `SELECT COUNT(*) FROM (`+query+`) AS found`, args...).Scan(&n)
	return n, err
}

func all[T any](ctx context.Context, q querier, scan func(func(...any) error) (T, error), query string, args ...any) (out []T, err error) {
	rows, err := q.db.QueryContext(ctx, q.s.rebind(query), args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		v, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrNotFound
	}
	return err
}

// tx runs fn in a write transaction, alone.
func (s *Store) tx(ctx context.Context, fn func(querier) error) (err error) {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback() // err says what went wrong
		}
	}()
	if s.postgres {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(writeLock)); err != nil {
			return err
		}
	}
	if err := fn(querier{s, tx}); err != nil {
		return err
	}
	return tx.Commit()
}

// metaOnce returns the value of key, which make gives it the first time.
func (s *Store) metaOnce(ctx context.Context, key string, make func() (string, error)) (value string, err error) {
	err = s.tx(ctx, func(q querier) error {
		err := q.row(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&value)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if value, err = make(); err != nil {
			return err
		}
		return q.exec(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)`, key, value)
	})
	return value, err
}

// PageKey returns the key that signs page tokens, which is made the first time.
func (s *Store) PageKey(ctx context.Context) ([]byte, error) {
	return s.keyOnce(ctx, "page_token_key")
}

// FileLinkKey returns the key that signs the links to files that Uplink serves
// itself, which is made the first time.
func (s *Store) FileLinkKey(ctx context.Context) ([]byte, error) {
	return s.keyOnce(ctx, "file_link_key")
}

func (s *Store) keyOnce(ctx context.Context, name string) ([]byte, error) {
	text, err := s.metaOnce(ctx, name, func() (string, error) {
		key := make([]byte, 32)
		_, _ = rand.Read(key) // never fails
		return hex.EncodeToString(key), nil
	})
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(text)
}
