// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// These are for the files of an Uplink that keeps them in its database. Each is one
// statement that depends on no other, so none waits for the lock of tx: a large
// file would hold up every other write to PostgreSQL.

func (s *Store) writer() querier { return querier{s, s.write} }

// PutBlob stores an object, or replaces it.
func (s *Store) PutBlob(ctx context.Context, key string, data []byte) error {
	sum := sha256.Sum256(data)
	if data == nil {
		data = []byte{} // nil is NULL
	}
	err := s.writer().exec(ctx, `INSERT INTO blob_objects (object_key, size_bytes, sha256, data) VALUES (?, ?, ?, ?)
		ON CONFLICT (object_key) DO UPDATE SET size_bytes = excluded.size_bytes, sha256 = excluded.sha256, data = excluded.data`,
		key, len(data), hex.EncodeToString(sum[:]), data)
	if err != nil {
		return fmt.Errorf("store an object: %w", err)
	}
	return nil
}

// CopyBlob copies an object that has this size and SHA-256. It fails with
// ErrStateConflict when it has others or is missing.
func (s *Store) CopyBlob(ctx context.Context, from, to string, size int64, sha256 string) error {
	res, err := s.write.ExecContext(ctx, s.rebind(`INSERT INTO blob_objects (object_key, size_bytes, sha256, data)
		SELECT CAST(? AS TEXT), size_bytes, sha256, data FROM blob_objects WHERE object_key = ? AND size_bytes = ? AND sha256 = ?
		ON CONFLICT (object_key) DO UPDATE SET size_bytes = excluded.size_bytes, sha256 = excluded.sha256, data = excluded.data`), to, from, size, sha256)
	if err != nil {
		return fmt.Errorf("copy an object: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return fmt.Errorf("%w: nothing was uploaded, or other bytes", domain.ErrStateConflict)
}

// Blob returns an object.
func (s *Store) Blob(ctx context.Context, key string) (data []byte, err error) {
	err = s.reader().row(ctx, `SELECT data FROM blob_objects WHERE object_key = ?`, key).Scan(&data)
	return data, notFound(err)
}

// DeleteBlob deletes an object, if it is there.
func (s *Store) DeleteBlob(ctx context.Context, key string) error {
	return s.writer().exec(ctx, `DELETE FROM blob_objects WHERE object_key = ?`, key)
}
