// SPDX-License-Identifier: Apache-2.0

// Package cfworker is the adapter for mail that Cloudflare Email Routing hands to
// an Email Worker, which passes it on. contrib/cf-email-worker has that Worker.
package cfworker

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailmime"
)

const (
	// maxAge is how far the signed time may be from now, either way.
	maxAge = 5 * time.Minute
	// maxRaw is above the 25 MiB that Cloudflare takes.
	maxRaw = 26 << 20
	// minSecret is the shortest secret in bytes.
	minSecret = 32
	// version is the first line of what is signed.
	version = "uplink-email-v1"
	mxZone  = ".mx.cloudflare.net"
)

// The headers of a call. The body is the raw message.
const (
	headerID        = "X-Uplink-Id"
	headerTimestamp = "X-Uplink-Timestamp"
	headerFrom      = "X-Uplink-Mail-From" // percent-encoded, as is the next
	headerTo        = "X-Uplink-Rcpt-To"
	headerSignature = "X-Uplink-Signature"
)

// Config is for tests. The zero value asks the DNS.
type Config struct {
	LookupMX func(ctx context.Context, name string) ([]*net.MX, error)
}

// Adapter receives mail. It has nothing for sending.
type Adapter struct {
	lookupMX func(ctx context.Context, name string) ([]*net.MX, error)
}

var (
	_ domain.InboundWebhookHandler = (*Adapter)(nil)
	_ domain.WebhookOptioner       = (*Adapter)(nil)
	_ domain.DomainVerifier        = (*Adapter)(nil)
)

// New returns an Adapter.
func New(c Config) *Adapter {
	if c.LookupMX == nil {
		c.LookupMX = net.DefaultResolver.LookupMX
	}
	return &Adapter{c.LookupMX}
}

// Adapter implements domain.EmailProvider.
func (*Adapter) Adapter() domain.AdapterKind { return domain.AdapterCloudflare }

// WebhookOptions implements domain.WebhookOptioner. The connection's credential is
// the secret that it shares with the Worker, and calls have whole messages.
func (*Adapter) WebhookOptions() domain.WebhookOptions {
	return domain.WebhookOptions{MaxBytes: maxRaw, SameCredential: true}
}

var eventID = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

// one returns the only value of a header, or "".
func one(h map[string][]string, name string) string {
	if v := http.Header(h).Values(name); len(v) == 1 {
		return v[0]
	}
	return ""
}

// mac signs the envelope with the raw message. No header has a line break, so
// nothing can move from one line to another.
func mac(key, id, stamp, from, to string, body []byte) []byte {
	h := hmac.New(sha256.New, []byte(key))
	_, _ = h.Write([]byte(strings.Join([]string{version, stamp, id, from, to, ""}, "\n"))) // never fails
	_, _ = h.Write(body)
	return h.Sum(nil)
}

// delivery is what is kept of a call until it is processed.
type delivery struct {
	ID  string `json:"id"`
	To  string `json:"to"`
	Raw []byte `json:"raw"`
}

// ReadWebhook implements domain.WebhookReader. The secret can be several, one on
// each line, while one is replaced.
func (*Adapter) ReadWebhook(_ context.Context, secret domain.Secret, w domain.Webhook) (domain.WebhookEvent, error) {
	id, stamp, from, to := one(w.Headers, headerID), one(w.Headers, headerTimestamp), one(w.Headers, headerFrom), one(w.Headers, headerTo)
	given, err := hex.DecodeString(strings.TrimPrefix(one(w.Headers, headerSignature), "v1="))
	if err != nil || !eventID.MatchString(id) {
		return domain.WebhookEvent{}, domain.ErrUnauthenticated
	}
	valid := false
	for _, key := range strings.Fields(secret.Reveal()) {
		if len(key) >= minSecret {
			valid = hmac.Equal(given, mac(key, id, stamp, from, to, w.Body)) || valid
		}
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if !valid || err != nil {
		return domain.WebhookEvent{}, domain.ErrUnauthenticated
	}
	if signed := time.Unix(seconds, 0); signed.Before(w.Now.Add(-maxAge)) || signed.After(w.Now.Add(maxAge)) {
		return domain.WebhookEvent{}, domain.ErrUnauthenticated
	}
	// The sender can be empty, as that of a bounce is. The recipient can't.
	recipient, err := url.PathUnescape(to)
	if err != nil || recipient == "" {
		return domain.WebhookEvent{}, domain.Invalid("body", "it has no recipient")
	}
	payload, err := json.Marshal(delivery{id, recipient, w.Body})
	return domain.WebhookEvent{ID: id, Kind: domain.WebhookInbound, Payload: payload, Envelope: []string{recipient}}, err
}

// FetchInbound implements domain.InboundWebhookHandler. The event has the message
// already. Its recipient is the RCPT TO that Cloudflare had, and each call is for
// one: whatever the headers say, and without a word of any other recipient.
func (*Adapter) FetchInbound(_ context.Context, _ domain.Account, payload []byte) (domain.InboundMessage, error) {
	var d delivery
	if json.Unmarshal(payload, &d) != nil {
		return domain.InboundMessage{}, errors.New("a stored event can't be read")
	}
	bare := domain.InboundMessage{ProviderMessageID: d.ID, Provenance: domain.EnvelopeVerified, EnvelopeRecipients: []string{d.To}, SizeBytes: int64(len(d.Raw))}
	m := bare
	if mailmime.Parse(d.Raw, &m) != nil {
		bare.Unreadable = true
		return bare, nil
	}
	return m, nil
}

// VerifyDomain implements domain.DomainVerifier: the mail of the domain must go to
// Cloudflare, and nowhere else. Uplink itself wants a signed envelope besides.
func (a *Adapter) VerifyDomain(ctx context.Context, _ domain.Account, name string, direction domain.Direction) (domain.DomainCheck, error) {
	if direction != domain.Inbound {
		return domain.DomainCheck{}, domain.ErrUnsupported
	}
	found, err := a.lookupMX(ctx, name)
	var dns *net.DNSError
	if err != nil && (!errors.As(err, &dns) || !dns.IsNotFound) {
		return domain.DomainCheck{}, err
	}
	out := domain.DomainCheck{Status: domain.StatusVerified}
	for _, mx := range found {
		server := strings.ToLower(strings.TrimSuffix(mx.Host, "."))
		r := domain.DNSRecord{Type: "MX", Name: name, Value: server, Priority: new(int32), Status: domain.StatusVerified}
		*r.Priority = int32(mx.Pref)
		if !strings.HasSuffix(server, mxZone) {
			r.Status, out.Status = domain.StatusFailed, domain.StatusFailed
		}
		out.Records = append(out.Records, r)
	}
	if len(found) == 0 {
		out.Status = domain.StatusPending
		for _, server := range []string{"route1", "route2", "route3"} {
			out.Records = append(out.Records, domain.DNSRecord{Type: "MX", Name: name, Value: server + mxZone, Status: domain.StatusPending})
		}
	}
	return out, nil
}
