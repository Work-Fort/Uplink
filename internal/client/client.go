// SPDX-License-Identifier: Apache-2.0

// Package client calls Uplink's REST API with the types of its contract.
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	// callTimeout is a little more than what Uplink gives a request.
	callTimeout = 65 * time.Second
	// maxAnswer is far above any page or message.
	maxAnswer = 64 << 20
)

// Config says where Uplink is and how to sign in.
type Config struct {
	// URL is the base URL, without /v1.
	URL string
	// Token is a bearer token, or "".
	Token string
	// CACertFile has the only authorities to trust for URL. "" trusts the system's.
	CACertFile string
	// CertFile and KeyFile are a client certificate, or "".
	CertFile, KeyFile string
	// StorageCACertFile has more authorities to trust for the storage of files.
	StorageCACertFile string
}

// Client calls one Uplink.
type Client struct {
	base, token string
	api         *http.Client
	// storage has neither the token nor the client certificate.
	storage *http.Client
}

// APIError is a refusal by Uplink, or by a proxy before it.
type APIError struct {
	Status int
	// Problem is nil when the answer wasn't one.
	Problem *commonv1.Problem
	// Report says why a policy was not saved, or is nil.
	Report *policyv1.ValidationReport
	token  string
}

func (e *APIError) Error() string {
	text := http.StatusText(e.Status)
	code := ""
	if p := e.Problem; p != nil {
		if p.Detail != "" {
			text = p.Detail
		} else if p.Title != "" {
			text = p.Title
		}
		for _, one := range p.Errors {
			if one.GetMessage() == "" || strings.Contains(text, one.GetMessage()) {
				continue
			}
			text += "; "
			if one.GetLocation() != "" {
				text += one.GetLocation() + ": "
			}
			text += one.GetMessage()
		}
		if p.Code != "" {
			code = p.Code + ", "
		}
	}
	if e.Report != nil {
		text = strings.Join(append([]string{"the policy is not valid, so it was not saved"}, Findings(e.Report)...), "; ")
	}
	out := fmt.Sprintf("%s (%sHTTP %d)", text, code, e.Status)
	if e.token != "" { // a proxy could quote the request
		out = strings.ReplaceAll(out, e.token, "[hidden]")
	}
	return out
}

// Unanswered reports whether err leaves open if Uplink did what it was asked.
func Unanswered(err error) bool {
	var refused *APIError
	if errors.As(err, &refused) {
		return refused.Status >= 500
	}
	return err != nil
}

func pool(file string, base *x509.CertPool) (*x509.CertPool, error) {
	pem, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if !base.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s has no certificate", file)
	}
	return base, nil
}

func newHTTP(config *tls.Config) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment, TLSClientConfig: config, ForceAttemptHTTP2: true,
			DialContext:         (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
			TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: callTimeout, IdleConnTimeout: time.Minute,
		},
		// Neither API nor storage redirects, and a redirect could lead a token elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// New returns a client. It calls nothing yet.
func New(c Config) (*Client, error) {
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the URL of Uplink must be http:// or https://, without a user, query or fragment") // it may hold a password
	}
	if (c.CertFile == "") != (c.KeyFile == "") {
		return nil, errors.New("a client certificate needs its key, and the key its certificate")
	}
	api := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CACertFile != "" {
		if api.RootCAs, err = pool(c.CACertFile, x509.NewCertPool()); err != nil {
			return nil, fmt.Errorf("CA certificate: %w", err)
		}
	}
	if c.CertFile != "" {
		pair, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("client certificate: %w", err)
		}
		api.Certificates = []tls.Certificate{pair}
	}
	storage := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.StorageCACertFile != "" {
		system, err := x509.SystemCertPool()
		if err != nil {
			system = x509.NewCertPool()
		}
		if storage.RootCAs, err = pool(c.StorageCACertFile, system); err != nil {
			return nil, fmt.Errorf("CA certificate of the storage: %w", err)
		}
	}
	return &Client{base: strings.TrimRight(c.URL, "/"), token: c.Token, api: newHTTP(api), storage: newHTTP(storage)}, nil
}

// bare is err without the URL, which can have IDs, words of a search or the
// signature of a storage link.
func bare(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

// path joins escaped segments after /v1.
func path(segments ...string) string {
	var out strings.Builder
	out.WriteString("/v1")
	for _, s := range segments {
		out.WriteString("/" + url.PathEscape(s))
	}
	return out.String()
}

// named refuses IDs that would make another path.
func named(ids ...string) error {
	for _, id := range ids {
		if id == "" || id == "." || id == ".." {
			return fmt.Errorf("%q is not an ID", id)
		}
	}
	return nil
}

// query writes the fields that are set of a request without a body.
func query(m proto.Message) string {
	q := url.Values{}
	m.ProtoReflect().Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		value := v.String()
		if f.Enum() != nil {
			value = strconv.Itoa(int(v.Enum()))
			if known := f.Enum().Values().ByNumber(v.Enum()); known != nil {
				value = string(known.Name())
			}
		}
		q.Set(string(f.Name()), value)
		return true
	})
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

func (c *Client) sign(h http.Header) {
	if c.token != "" {
		h.Set("Authorization", "Bearer "+c.token)
	}
}

// refusal reads the Problem of an answer.
func (c *Client) refusal(status int, body []byte) error {
	out := &APIError{Status: status, token: c.token}
	var p commonv1.Problem
	if wire.Unmarshal(body, &p) == nil && (p.Code != "" || p.Detail != "" || p.Title != "") {
		out.Problem = &p
	} else if status == http.StatusUnprocessableEntity { // a rollback answers alike
		var saved policyv1.ReplacePolicyResponse
		if wire.Unmarshal(body, &saved) == nil {
			out.Report = saved.Report
		}
	}
	return out
}

// call sends in, unless it is nil, and reads the answer into out, unless that is.
func (c *Client) call(ctx context.Context, method, path string, in, out proto.Message) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		raw, err := wire.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return bare(err)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.sign(req.Header)
	res, err := c.api.Do(req)
	if err != nil {
		return fmt.Errorf("Uplink doesn't answer: %w", bare(err)) //nolint:staticcheck // a name
	}
	defer res.Body.Close() //nolint:errcheck // only read
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil {
		return fmt.Errorf("read the answer: %w", bare(err))
	}
	if len(raw) > maxAnswer {
		return errors.New("the answer is too large")
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return c.refusal(res.StatusCode, raw)
	}
	if out == nil {
		return nil
	}
	if wire.Unmarshal(raw, out) != nil { // the cause quotes the answer
		return fmt.Errorf("the answer is no %s; is this the URL of Uplink?", out.ProtoReflect().Descriptor().Name())
	}
	return nil
}
