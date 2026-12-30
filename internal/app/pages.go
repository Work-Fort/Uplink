// SPDX-License-Identifier: Apache-2.0

package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	defaultPage   = 50
	maxPage       = 200
	tokenLifetime = 24 * time.Hour
	macSize       = sha256.Size
	timeSize      = 8
)

// PageRequest is which page a caller wants. Size 0 is the default.
type PageRequest struct {
	Size  int32
	Token string
}

func (r PageRequest) size() (int, error) {
	switch {
	case r.Size < 0:
		return 0, domain.Invalid("page_size", "it can't be negative")
	case r.Size == 0:
		return defaultPage, nil
	}
	return min(int(r.Size), maxPage), nil
}

// Pager makes page tokens. One is good only for the caller and the query that it
// was made for, for a day, and gives no rights.
type Pager struct {
	key []byte
	now func() time.Time
}

// NewPager returns a Pager with a secret key.
func NewPager(key []byte, now func() time.Time) *Pager { return &Pager{key, now} }

// binding is what a token is for: the caller, the route and every parameter.
type binding []string

func (p *Pager) bind(by domain.Caller, route string, size int32, params ...string) binding {
	return append(binding{string(by.Kind), by.ID, by.Issuer, route, fmt.Sprint(size)}, params...)
}

func (p *Pager) mac(b binding, body []byte) []byte {
	mac := hmac.New(sha256.New, p.key)
	for _, part := range b {
		_, _ = fmt.Fprintf(mac, "%d:%s", len(part), part) // never fails
	}
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(body)
	return mac.Sum(nil)
}

func (p *Pager) seal(b binding, cursor string) string {
	body := binary.BigEndian.AppendUint64(nil, uint64(p.now().Add(tokenLifetime).Unix())) //nolint:gosec // after 1970
	body = append(body, cursor...)
	return base64.RawURLEncoding.EncodeToString(append(p.mac(b, body), body...))
}

func (p *Pager) open(b binding, token string) (string, error) {
	if token == "" {
		return "", nil
	}
	bad := domain.Invalid("page_token", "it isn't one for this list; start again without it")
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) < macSize+timeSize {
		return "", bad
	}
	mac, body := raw[:macSize], raw[macSize:]
	if !hmac.Equal(mac, p.mac(b, body)) || p.now().Unix() >= int64(binary.BigEndian.Uint64(body)) { //nolint:gosec // was made by seal
		return "", bad
	}
	return string(body[timeSize:]), nil
}

// page reads one page, and one entry more to know whether there is another.
func page[T any](p *Pager, b binding, r PageRequest, id func(T) string, read func(domain.Page) ([]T, error)) ([]T, string, error) {
	size, err := r.size()
	if err != nil {
		return nil, "", err
	}
	after, err := p.open(b, r.Token)
	if err != nil {
		return nil, "", err
	}
	out, err := read(domain.Page{After: after, Limit: size + 1})
	if err != nil || len(out) <= size {
		return out, "", err
	}
	out = out[:size]
	return out, p.seal(b, id(out[size-1])), nil
}
