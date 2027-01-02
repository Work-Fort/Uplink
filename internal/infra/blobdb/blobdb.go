// SPDX-License-Identifier: Apache-2.0

// Package blobdb keeps objects in Uplink's own database, for a Fort that wants
// one thing to run and to back up. Uplink serves their signed links itself.
package blobdb

import (
	"bytes"
	"context"
	"io"
	"net/http"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/bloblink"
)

// Table is where the database keeps the objects.
type Table interface {
	PutBlob(ctx context.Context, key string, data []byte) error
	// CopyBlob copies an object if it has this size and SHA-256, and fails with
	// domain.ErrStateConflict if it doesn't or is missing.
	CopyBlob(ctx context.Context, from, to string, size int64, sha256 string) error
	// Blob fails with domain.ErrNotFound when there is no such object.
	Blob(ctx context.Context, key string) ([]byte, error)
	DeleteBlob(ctx context.Context, key string) error
}

// Store implements domain.ObjectStore. Objects have no versions.
type Store struct {
	*bloblink.Links
	table Table
}

var _ domain.ObjectStore = (*Store)(nil)

// New returns a store in table, whose links are those of links.
func New(table Table, links *bloblink.Links) *Store { return &Store{links, table} }

// Handler serves the signed links.
func (s *Store) Handler() http.Handler { return s.Links.Handler(s) }

// Put implements domain.ObjectStore.
func (s *Store) Put(ctx context.Context, key string, data []byte) (string, error) {
	return "", s.table.PutBlob(ctx, key, data)
}

// Pin implements domain.ObjectStore. Checking and copying are one step.
func (s *Store) Pin(ctx context.Context, from, to string, size int64, want string) (string, error) {
	return "", s.table.CopyBlob(ctx, from, to, size, want)
}

type object struct{ *bytes.Reader }

func (object) Close() error { return nil }

// Read implements bloblink.Objects.
func (s *Store) Read(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	data, err := s.table.Blob(ctx, key)
	if err != nil {
		return nil, err
	}
	return object{bytes.NewReader(data)}, nil
}

// Open implements domain.ObjectStore.
func (s *Store) Open(ctx context.Context, key, _ string) (io.ReadCloser, error) {
	return s.Read(ctx, key)
}

// Delete implements domain.ObjectStore.
func (s *Store) Delete(ctx context.Context, key, _ string) error { return s.table.DeleteBlob(ctx, key) }
