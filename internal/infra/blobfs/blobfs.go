// SPDX-License-Identifier: Apache-2.0

// Package blobfs keeps objects in a directory, for a Fort that wants its files on
// its own disk. Uplink serves their signed links itself.
package blobfs

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/bloblink"
)

// Store implements domain.ObjectStore. Objects have no versions.
type Store struct {
	*bloblink.Links
	root *os.Root
}

var _ domain.ObjectStore = (*Store)(nil)

// New returns a store in dir, which is made if needed, whose links are those of
// links.
func New(dir string, links *bloblink.Links) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the directory for files: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open the directory for files: %w", err)
	}
	return &Store{links, root}, nil
}

// Close closes the directory.
func (s *Store) Close() error { return s.root.Close() }

// Handler serves the signed links.
func (s *Store) Handler() http.Handler { return s.Links.Handler(s) }

// Put implements domain.ObjectStore. A reader never sees a part of an object.
func (s *Store) Put(_ context.Context, key string, data []byte) (string, error) {
	return "", s.write(key, bytes.NewReader(data))
}

func (s *Store) write(key string, from io.Reader) error {
	if err := s.root.MkdirAll(path.Dir(key), 0o700); err != nil {
		return err
	}
	part := key + ".part-" + rand.Text()
	f, err := s.root.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = io.Copy(f, from); err == nil {
		err = f.Sync() // or the name could outlive a power failure without the bytes
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = s.root.Rename(part, key)
	}
	if err != nil {
		return errors.Join(err, s.root.Remove(part))
	}
	return nil
}

// Pin implements domain.ObjectStore.
func (s *Store) Pin(ctx context.Context, from, to string, size int64, want string) (string, error) {
	f, err := s.Open(ctx, from, "")
	if errors.Is(err, domain.ErrNotFound) {
		return "", fmt.Errorf("%w: nothing was uploaded", domain.ErrStateConflict)
	} else if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // only read
	sum := sha256.New()
	n := &counter{}
	if err := s.write(to, io.TeeReader(f, io.MultiWriter(sum, n))); err != nil {
		return "", err
	}
	if n.n != size || hex.EncodeToString(sum.Sum(nil)) != want {
		return "", errors.Join(fmt.Errorf("%w: the uploaded bytes are others", domain.ErrStateConflict), s.Delete(ctx, to, ""))
	}
	return "", nil
}

type counter struct{ n int64 }

func (c *counter) Write(b []byte) (int, error) {
	c.n += int64(len(b))
	return len(b), nil
}

// Read implements bloblink.Objects.
func (s *Store) Read(_ context.Context, key string) (io.ReadSeekCloser, error) {
	f, err := s.root.Open(key)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, domain.ErrNotFound
	} else if err != nil {
		return nil, err
	}
	return f, nil
}

// Open implements domain.ObjectStore.
func (s *Store) Open(ctx context.Context, key, _ string) (io.ReadCloser, error) {
	return s.Read(ctx, key)
}

// Delete implements domain.ObjectStore.
func (s *Store) Delete(_ context.Context, key, _ string) error {
	if err := s.root.Remove(key); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
