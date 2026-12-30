// SPDX-License-Identifier: Apache-2.0

// Package mailgun is the adapter for Mailgun: its sending, domains, stored messages
// and logs APIs, and its webhooks. Mailgun signs a token with each webhook and never
// the body, so a webhook only says where to look: the API has the facts.
package mailgun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	usURL     = "https://api.mailgun.net"
	euURL     = "https://api.eu.mailgun.net"
	maxAnswer = 8 << 20
	// callTimeout is more than any caller here waits.
	callTimeout = 3 * time.Minute
	mostWait    = 24 * time.Hour
)

// Config is for tests. The zero value is Mailgun itself.
type Config struct {
	// BaseURL is used instead of the API of both regions.
	BaseURL   string
	Transport http.RoundTripper
	Now       func() time.Time
}

// Adapter implements every port that Mailgun has something for.
type Adapter struct {
	base   string
	client *http.Client
	now    func() time.Time
}

var (
	_ domain.Submitter       = (*Adapter)(nil)
	_ domain.InboundHinter   = (*Adapter)(nil)
	_ domain.DeliveryProver  = (*Adapter)(nil)
	_ domain.WebhookOptioner = (*Adapter)(nil)
	_ domain.DomainVerifier  = (*Adapter)(nil)
)

var (
	errAnswer   = errors.New("mailgun's answer can't be read")
	errTooLong  = errors.New("mailgun's answer is too long")
	errRedirect = errors.New("mailgun's API doesn't redirect")
)

// New returns an Adapter. It keeps no account: each call brings its own.
func New(c Config) *Adapter {
	a := &Adapter{base: c.BaseURL, now: c.Now, client: &http.Client{Transport: c.Transport, Timeout: callTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect }}}
	if a.now == nil {
		a.now = time.Now
	}
	return a
}

// Adapter implements domain.EmailProvider.
func (*Adapter) Adapter() domain.AdapterKind { return domain.AdapterMailgun }

// credential is the secret of a connection, as JSON.
type credential struct {
	APIKey     string `json:"api_key"`
	SigningKey string `json:"webhook_signing_key"`
	Region     string `json:"region"`
}

// errCredential never says what is wrong, as it could quote it.
var errCredential = errors.New("the credential of the connection isn't one for Mailgun")

func read(s domain.Secret) (c credential, err error) {
	d := json.NewDecoder(strings.NewReader(s.Reveal()))
	d.DisallowUnknownFields() // a misspelled setting must not be left out silently
	if d.Decode(&c) != nil || strings.TrimSpace(c.APIKey) == "" || strings.TrimSpace(c.SigningKey) == "" || c.Region != "us" && c.Region != "eu" {
		return credential{}, errCredential
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return credential{}, errCredential
	}
	return c, nil
}

// request makes a call of the fixed API of the region. path has no input that isn't
// checked or escaped.
func (a *Adapter) request(ctx context.Context, c credential, method, path string, body io.Reader) (*http.Request, error) {
	base := a.base
	switch {
	case base != "":
	case c.Region == "eu":
		base = euURL
	default:
		base = usURL
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return nil, errAnswer
	}
	req.SetBasicAuth("api", c.APIKey)
	req.Header.Set("User-Agent", "uplink")
	return req, nil
}

// apiError is a refusal. It has nothing of Mailgun's text, which can quote addresses.
type apiError struct{ status int }

func (e *apiError) Error() string { return fmt.Sprintf("mailgun answered %d", e.status) }

// do sends a request and reads the JSON of its answer, up to limit bytes.
func (a *Adapter) do(req *http.Request, out any, limit int64) error {
	res, err := a.client.Do(req)
	if err != nil {
		return unnamed(err)
	}
	defer res.Body.Close() //nolint:errcheck // only read
	if res.StatusCode == http.StatusTooManyRequests {
		return &domain.ThrottledError{Until: retryAfter(res.Header.Get("Retry-After"), a.now())}
	}
	if res.StatusCode != http.StatusOK {
		return &apiError{res.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	switch {
	case err != nil:
		return unnamed(err)
	case int64(len(data)) > limit:
		return errTooLong
	case json.Unmarshal(data, out) != nil:
		return errAnswer // the cause can quote it
	}
	return nil
}

// unnamed drops the URL from an error.
func unnamed(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

// retryAfter reads seconds or a date. Without a usable one it is a second.
func retryAfter(v string, now time.Time) time.Time {
	wait := time.Second
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
		wait = time.Duration(min(n, int(mostWait/time.Second))) * time.Second
	} else if at, err := http.ParseTime(v); err == nil {
		wait = at.Sub(now)
	}
	return now.Add(min(max(wait, time.Second), mostWait))
}
