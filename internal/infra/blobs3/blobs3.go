// SPDX-License-Identifier: Apache-2.0

// Package blobs3 keeps objects in a bucket of an S3-compatible service, such as
// Amazon S3, Cloudflare R2 or MinIO.
package blobs3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// Config says where the bucket is.
type Config struct {
	Endpoint  string // an https URL without a path
	Region    string
	Bucket    string
	AccessKey domain.Secret
	SecretKey domain.Secret
	// PathStyle puts the bucket in the path instead of the host name.
	PathStyle bool
	// CACertFile has more authorities for the endpoint's HTTPS.
	CACertFile string
}

// Store implements domain.ObjectStore. Objects never change because each has a
// key of its own that no upload is signed for; if the bucket has versions too,
// they are pinned as well.
type Store struct {
	client *minio.Client
	bucket string
	now    func() time.Time
}

var _ domain.ObjectStore = (*Store)(nil)

// New returns a store. It doesn't connect yet.
func New(c Config, now func() time.Time) (*Store, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" && u.Path != "/" || u.User != nil || u.RawQuery != "" {
		return nil, errors.New("the S3 endpoint must be an https:// URL without a path")
	}
	lookup := minio.BucketLookupDNS
	if c.PathStyle {
		lookup = minio.BucketLookupPath
	}
	transport, err := minio.DefaultTransport(true)
	if err != nil {
		return nil, fmt.Errorf("S3 client: %w", err)
	}
	if c.CACertFile != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		pem, err := os.ReadFile(c.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("read the CA of the S3 endpoint: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates in %s", c.CACertFile)
		}
		transport.TLSClientConfig.RootCAs = pool
	}
	client, err := minio.New(u.Host, &minio.Options{Creds: credentials.NewStaticV4(c.AccessKey.Reveal(), c.SecretKey.Reveal(), ""),
		Secure: true, Region: c.Region, BucketLookup: lookup, Transport: transport})
	if err != nil {
		return nil, fmt.Errorf("S3 client: %w", err)
	}
	return &Store{client, c.Bucket, now}, nil
}

func (s *Store) lifetime(expires time.Time) time.Duration {
	return max(expires.Sub(s.now()).Truncate(time.Second), time.Second)
}

// SignUpload implements domain.ObjectStore. The signature covers the length,
// type and checksum, so storage itself refuses other bytes.
func (s *Store) SignUpload(ctx context.Context, key string, f domain.StoredObject, expires time.Time) (domain.SignedUpload, error) {
	sum, err := hex.DecodeString(f.SHA256)
	if err != nil {
		return domain.SignedUpload{}, err
	}
	headers := map[string]string{"content-type": f.MediaType, "x-amz-checksum-sha256": base64.StdEncoding.EncodeToString(sum)}
	// Every HTTP client sends the length by itself, and browsers let nobody set it.
	signed := http.Header{"Content-Length": {strconv.FormatInt(f.SizeBytes, 10)}}
	for name, value := range headers {
		signed.Set(name, value)
	}
	u, err := s.client.PresignHeader(ctx, http.MethodPut, s.bucket, key, s.lifetime(expires), nil, signed)
	if err != nil {
		return domain.SignedUpload{}, fmt.Errorf("sign an upload: %w", err)
	}
	return domain.SignedUpload{URL: u.String(), Headers: headers}, nil
}

// SignDownload implements domain.ObjectStore.
func (s *Store) SignDownload(ctx context.Context, o domain.StoredObject, expires time.Time) (string, error) {
	q := url.Values{"response-content-disposition": {domain.Disposition(o.Filename)}, "response-content-type": {domain.SafeMediaType(o.MediaType)},
		"response-cache-control": {"private, no-store"}}
	if o.ObjectVersion != "" {
		q.Set("versionId", o.ObjectVersion)
	}
	u, err := s.client.PresignedGetObject(ctx, s.bucket, o.ObjectKey, s.lifetime(expires), q)
	if err != nil {
		return "", fmt.Errorf("sign a download: %w", err)
	}
	return u.String(), nil
}

func missing(err error) bool {
	code := minio.ToErrorResponse(err).Code
	return code == minio.NoSuchKey || code == "NoSuchVersion" || code == "NotFound"
}

// Pin implements domain.ObjectStore. It checks the copy, which nobody can write
// to any more, and not the upload.
func (s *Store) Pin(ctx context.Context, from, to string, size int64, want string) (string, error) {
	copied, err := s.client.CopyObject(ctx, minio.CopyDestOptions{Bucket: s.bucket, Object: to}, minio.CopySrcOptions{Bucket: s.bucket, Object: from})
	if missing(err) {
		return "", fmt.Errorf("%w: nothing was uploaded", domain.ErrStateConflict)
	} else if err != nil {
		return "", fmt.Errorf("copy an upload: %w", err)
	}
	f, err := s.Open(ctx, to, copied.VersionID)
	if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // only read
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(f, size+1))
	if err != nil {
		return "", fmt.Errorf("read an upload: %w", err)
	}
	if n != size || hex.EncodeToString(sum.Sum(nil)) != want {
		return "", errors.Join(fmt.Errorf("%w: the uploaded bytes are others", domain.ErrStateConflict), s.Delete(ctx, to, copied.VersionID))
	}
	return copied.VersionID, nil
}

// Put implements domain.ObjectStore.
func (s *Store) Put(ctx context.Context, key string, data []byte) (string, error) {
	info, err := s.client.PutObject(ctx, s.bucket, key, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{ContentType: "application/octet-stream"})
	if err != nil {
		return "", fmt.Errorf("store an object: %w", err)
	}
	return info.VersionID, nil
}

// Open implements domain.ObjectStore.
func (s *Store) Open(ctx context.Context, key, version string) (io.ReadCloser, error) {
	f, _, _, err := (&minio.Core{Client: s.client}).GetObject(ctx, s.bucket, key, minio.GetObjectOptions{VersionID: version})
	if missing(err) {
		return nil, domain.ErrNotFound
	} else if err != nil {
		return nil, fmt.Errorf("read an object: %w", err)
	}
	return f, nil
}

// Delete implements domain.ObjectStore.
func (s *Store) Delete(ctx context.Context, key, version string) error {
	if err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{VersionID: version}); err != nil && !missing(err) {
		return fmt.Errorf("delete an object: %w", err)
	}
	return nil
}
