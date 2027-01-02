// SPDX-License-Identifier: Apache-2.0

// Package dbtest gives tests a database of their own. Only tests import it.
package dbtest

import (
	"crypto/rand"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver
)

// Each runs test on a new SQLite file, and on a new PostgreSQL database if
// UPLINK_TEST_POSTGRES_DSN names a server where it may create one.
func Each(t *testing.T, test func(t *testing.T, db string)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		test(t, filepath.Join(t.TempDir(), "uplink.db"))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		test(t, Postgres(t))
	})
}

// Postgres makes a new PostgreSQL database that ends with the test. Without
// UPLINK_TEST_POSTGRES_DSN it skips the test.
func Postgres(t *testing.T) string {
	t.Helper()
	server := os.Getenv("UPLINK_TEST_POSTGRES_DSN")
	if server == "" {
		t.Skip("set UPLINK_TEST_POSTGRES_DSN to run this on PostgreSQL, as CI does")
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal("UPLINK_TEST_POSTGRES_DSN is not a URL")
	}
	db, err := sql.Open("pgx", server)
	if err != nil {
		t.Fatal(err)
	}
	name := "uplink_test_" + strings.ToLower(rand.Text())
	if _, err := db.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	u.Path = "/" + name
	return u.String()
}
