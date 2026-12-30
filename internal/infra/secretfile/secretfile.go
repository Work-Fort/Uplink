// SPDX-License-Identifier: Apache-2.0

// Package secretfile resolves credential references to files of a directory, as
// secret managers mount them: the reference is the file's name.
package secretfile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const maxSize = 64 << 10

// Resolver implements domain.SecretResolver. Files are read each time, so that a
// rotated secret is used without a restart.
type Resolver struct {
	// Dir is where the files are. Without it there are no secrets.
	Dir string
}

var _ domain.SecretResolver = Resolver{}

// Resolve implements domain.SecretResolver. Its errors have neither the secret
// nor where it is.
func (r Resolver) Resolve(ctx context.Context, ref string) (domain.Secret, error) {
	if err := domain.CheckCredentialRef(ref); err != nil {
		return domain.Secret{}, err
	}
	if err := ctx.Err(); err != nil {
		return domain.Secret{}, err
	}
	if r.Dir == "" {
		return domain.Secret{}, domain.ErrNotFound
	}
	root, err := os.OpenRoot(r.Dir)
	if err != nil {
		return domain.Secret{}, fmt.Errorf("the secrets directory: %w", unnamed(err))
	}
	defer root.Close() //nolint:errcheck // only read from
	// Secret managers mount files as links within the directory, which Root allows.
	f, err := root.Open(ref)
	if errors.Is(err, fs.ErrNotExist) {
		return domain.Secret{}, domain.ErrNotFound
	} else if err != nil {
		return domain.Secret{}, fmt.Errorf("read a secret: %w", unnamed(err))
	}
	defer f.Close() //nolint:errcheck // only read from
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return domain.Secret{}, domain.ErrNotFound
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return domain.Secret{}, fmt.Errorf("read a secret: %w", unnamed(err))
	}
	value := strings.TrimSpace(string(raw))
	if value == "" || len(raw) > maxSize {
		return domain.Secret{}, domain.ErrNotFound
	}
	return domain.NewSecret(value), nil
}

// unnamed drops the path from an error.
func unnamed(err error) error {
	var path *fs.PathError
	if errors.As(err, &path) {
		return path.Err
	}
	return err
}
