// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"context"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// MaxFileBytes is the largest attachment.
const MaxFileBytes = 25 << 20

// SignedUpload is where a client sends a file to, with exactly these headers.
type SignedUpload struct {
	URL     string
	Headers map[string]string // by lowercase name
}

// ObjectStore keeps files outside of the database. Clients read and write them
// by signed HTTPS links, never through Uplink. Nothing changes the bytes of a
// key that no upload was signed for.
type ObjectStore interface {
	// SignUpload lets anyone with the answer write key until expires: only bytes
	// with this size, type and SHA-256.
	SignUpload(ctx context.Context, key string, f StoredObject, expires time.Time) (SignedUpload, error)
	// Pin copies what is stored at from now to the unused key to, and then checks
	// the copy. It fails with ErrStateConflict when the bytes are missing or have
	// another size or SHA-256.
	Pin(ctx context.Context, from, to string, size int64, sha256 string) (version string, err error)
	// SignDownload lets anyone with the link read that version until expires, as a
	// download with a safe type.
	SignDownload(ctx context.Context, o StoredObject, expires time.Time) (string, error)
	Put(ctx context.Context, key string, data []byte) (version string, err error)
	// Open fails with ErrNotFound when there is no such version.
	Open(ctx context.Context, key, version string) (io.ReadCloser, error)
	// Delete succeeds when there is nothing to delete.
	Delete(ctx context.Context, key, version string) error
}

// safeTypes are sent as they are; a browser that ignores that a file is a
// download runs none of them.
var safeTypes = map[string]bool{
	"application/pdf": true, "application/zip": true, "application/gzip": true, "image/png": true, "image/jpeg": true, "image/gif": true,
	"image/webp": true, "text/plain": true, "text/csv": true, "audio/mpeg": true, "video/mp4": true,
}

// SafeMediaType is the type that storage sends a file with.
func SafeMediaType(claimed string) string {
	kind, _, _ := strings.Cut(strings.ToLower(claimed), ";")
	if kind = strings.TrimSpace(kind); safeTypes[kind] {
		return kind
	}
	return "application/octet-stream"
}

// Disposition is the Content-Disposition of a download, for any file name.
func Disposition(filename string) string {
	var ascii, encoded strings.Builder
	for _, r := range filename {
		if r < ' ' || r > '~' || strings.ContainsRune(`"\%/`, r) {
			r = '_'
		}
		ascii.WriteRune(r)
	}
	const hex, plain = "0123456789ABCDEF", "!#$&+-.^_`|~"
	for i := range len(filename) {
		c := filename[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(plain, c) >= 0 {
			encoded.WriteByte(c)
			continue
		}
		encoded.WriteByte('%')
		encoded.WriteByte(hex[c>>4])
		encoded.WriteByte(hex[c&15])
	}
	return `attachment; filename="` + ascii.String() + `"; filename*=UTF-8''` + encoded.String()
}

var (
	mediaType = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}/[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}$`)
	hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// CheckUpload checks what a client says of a file that it wants to upload.
func CheckUpload(f StoredObject) error {
	switch {
	case f.Filename == "" || f.Filename == "." || f.Filename == "..":
		return Invalid("filename", "it is required")
	case len(f.Filename) > 255:
		return Invalid("filename", "it is longer than 255 bytes")
	case strings.ContainsAny(f.Filename, `/\`) || strings.ContainsFunc(f.Filename, unicode.IsControl):
		return Invalid("filename", "it must be a name without a path")
	case !mediaType.MatchString(f.MediaType):
		return Invalid("media_type", "it must be a type such as application/pdf")
	case f.SizeBytes < 1 || f.SizeBytes > MaxFileBytes:
		return Invalid("size_bytes", "it must be between 1 and %d", MaxFileBytes)
	case !hexSHA256.MatchString(f.SHA256):
		return Invalid("sha256", "it must be 64 lowercase hex characters")
	}
	return nil
}

// Garbage is a stored object that nothing refers to.
type Garbage struct{ ObjectKey, ObjectVersion string }

// GarbageStore keeps the objects to delete.
type GarbageStore interface {
	// ExpectObject names an object that is about to be written. Unless something
	// refers to it by then, it is garbage from notBefore on.
	ExpectObject(ctx context.Context, key string, notBefore time.Time) error
	Garbage(ctx context.Context, now time.Time, limit int) ([]Garbage, error)
	// Collected forgets an object that was deleted.
	Collected(ctx context.Context, key string) error
	// Expire removes what is past its time: upload intents, quarantined mail and
	// the events before eventsBefore. Their objects become garbage.
	Expire(ctx context.Context, now, eventsBefore time.Time) error
}
