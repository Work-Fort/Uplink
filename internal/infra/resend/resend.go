// SPDX-License-Identifier: Apache-2.0

// Package resend is the adapter for Resend: its sending, domains and receiving
// APIs, and its webhooks. It doesn't use the paid Inboxes product.
package resend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	apiURL     = "https://api.resend.com"
	maxAnswer  = 4 << 20
	maxProblem = 64 << 10
	// quotaProbe is how soon a used-up quota is tried again at the latest, as a
	// larger plan can end it at any time.
	quotaProbe = time.Hour
)

// downloads are the hosts, with those below them, that Resend signs links to.
var downloads = []string{"resend.com", "resend.app", "cloudfront.net"}

// Config is for tests. The zero value is Resend itself.
type Config struct {
	BaseURL       string
	DownloadHosts []string
	Transport     http.RoundTripper
	Now           func() time.Time
}

// Adapter implements every port that Resend has something for.
type Adapter struct {
	base   string
	hosts  []string
	client *http.Client
	now    func() time.Time
}

var (
	_ domain.Submitter             = (*Adapter)(nil)
	_ domain.SubmissionFinder      = (*Adapter)(nil)
	_ domain.InboundWebhookHandler = (*Adapter)(nil)
	_ domain.DeliveryEventHandler  = (*Adapter)(nil)
	_ domain.DomainVerifier        = (*Adapter)(nil)
)

// New returns an Adapter. It keeps no account: each call brings its own.
func New(c Config) *Adapter {
	a := &Adapter{base: c.BaseURL, hosts: c.DownloadHosts, now: c.Now, client: &http.Client{
		Transport: c.Transport,
		// Resend doesn't redirect; whoever does must not get a key.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	if a.base == "" {
		a.base = apiURL
	}
	if a.hosts == nil {
		a.hosts = downloads
	}
	if a.now == nil {
		a.now = time.Now
	}
	return a
}

// Adapter implements domain.EmailProvider.
func (*Adapter) Adapter() domain.AdapterKind { return domain.AdapterResend }

// apiError is a refusal. It has the kind of the error and never its message, which
// can quote addresses.
type apiError struct {
	status int
	name   string
}

func (e *apiError) Error() string { return fmt.Sprintf("resend answered %d %s", e.status, e.name) }

var (
	errAnswer  = errors.New("resend's answer can't be read")
	errTooLong = errors.New("resend's answer is too long")
	errorName  = regexp.MustCompile(`^[a-z_]{1,64}$`)
)

// call sends a request to the fixed API. path has no input that isn't escaped.
func (a *Adapter) call(ctx context.Context, key domain.Secret, method, path string, headers map[string]string, in, out any, limit int64) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return errAnswer
	}
	req.Header.Set("Authorization", "Bearer "+key.Reveal())
	req.Header.Set("User-Agent", "uplink")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := a.client.Do(req)
	if err != nil {
		return unnamed(err)
	}
	defer res.Body.Close() //nolint:errcheck // only read
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return a.refusal(res)
	}
	data, err := readAll(res.Body, limit)
	if err != nil {
		return err
	}
	if json.Unmarshal(data, out) != nil {
		return errAnswer // the cause can quote it
	}
	return nil
}

// readAll fails with errTooLong instead of cutting something off.
func readAll(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, unnamed(err)
	}
	if int64(len(data)) > limit {
		return nil, errTooLong
	}
	return data, nil
}

// unnamed drops the URL from an error, which can be a signed one.
func unnamed(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

func (a *Adapter) refusal(res *http.Response) error {
	var p struct{ Name string }
	raw, _ := io.ReadAll(io.LimitReader(res.Body, maxProblem)) // without it the status counts
	if json.Unmarshal(raw, &p) != nil || !errorName.MatchString(p.Name) {
		p.Name = ""
	}
	if res.StatusCode != http.StatusTooManyRequests {
		return &apiError{res.StatusCode, p.Name}
	}
	now := a.now()
	t := &domain.ThrottledError{Until: retryAfter(res.Header.Get("Retry-After"), now)}
	utc := now.UTC()
	var reset time.Time
	switch p.Name {
	case "daily_quota_exceeded":
		reset = time.Date(utc.Year(), utc.Month(), utc.Day()+1, 0, 0, 0, 0, time.UTC)
	case "monthly_quota_exceeded":
		reset = time.Date(utc.Year(), utc.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	default:
		return t
	}
	t.Quota = true
	if probe := now.Add(quotaProbe); reset.After(probe) {
		reset = probe
	}
	if t.Until.Before(reset) {
		t.Until = reset
	}
	return t
}

// retryAfter reads seconds or a date. Without a usable one it is a second.
func retryAfter(v string, now time.Time) time.Time {
	const most = 24 * time.Hour
	wait := time.Second
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
		wait = time.Duration(min(n, int(most/time.Second))) * time.Second
	} else if at, err := http.ParseTime(v); err == nil {
		wait = at.Sub(now)
	}
	return now.Add(min(max(wait, time.Second), most))
}

// timestamp reads the forms that Resend writes, or returns zero.
func timestamp(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
