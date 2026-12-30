// SPDX-License-Identifier: Apache-2.0

package mailgun

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	// maxAge is how far the signed time may be from now, either way.
	maxAge = 5 * time.Minute
	// maxWebhook is for a notice of store(), which has the texts of the message.
	maxWebhook = 28 << 20
	maxParts   = 1000
	maxField   = 4 << 10 // of those that are read
)

var (
	// A time of exactly ten digits, as the signature doesn't tell where the time ends
	// and the token starts.
	stamp      = regexp.MustCompile(`^[0-9]{10}$`)
	tokenText  = regexp.MustCompile(`^[A-Za-z0-9]{32,128}$`)
	eventID    = regexp.MustCompile(`^[A-Za-z0-9_+/=.-]{1,128}$`)
	storageKey = regexp.MustCompile(`^[A-Za-z0-9_=-]{16,512}$`)
)

// WebhookOptions implements domain.WebhookOptioner.
func (*Adapter) WebhookOptions() domain.WebhookOptions {
	return domain.WebhookOptions{MaxBytes: maxWebhook, SameCredential: true}
}

type signature struct{ Timestamp, Token, Signature string }

// verify checks the signature, which covers the time and the token alone.
func (s signature) verify(key string, now time.Time) error {
	given, err := hex.DecodeString(s.Signature)
	if err != nil || !stamp.MatchString(s.Timestamp) || !tokenText.MatchString(s.Token) {
		return domain.ErrUnauthenticated
	}
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(s.Timestamp + s.Token)) // never fails
	if !hmac.Equal(given, mac.Sum(nil)) {
		return domain.ErrUnauthenticated
	}
	seconds, err := strconv.ParseInt(s.Timestamp, 10, 64)
	if err != nil {
		return domain.ErrUnauthenticated
	}
	if signed := time.Unix(seconds, 0); signed.Before(now.Add(-maxAge)) || signed.After(now.Add(maxAge)) {
		return domain.ErrUnauthenticated
	}
	return nil
}

// hint is what is kept of a webhook. Nothing of it is signed.
type hint struct {
	EventID   string `json:"event_id,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	// Domain and Key are where a message is stored.
	Domain    string `json:"domain,omitempty"`
	Key       string `json:"key,omitempty"`
	Recipient string `json:"recipient,omitempty"`
}

var errBody = domain.Invalid("body", "it isn't an event, nor a notice of store()")

// ReadWebhook implements domain.WebhookReader. The event gets an ID of its own, made
// from the token: one in the body could be anybody's.
func (*Adapter) ReadWebhook(_ context.Context, secret domain.Secret, w domain.Webhook) (domain.WebhookEvent, error) {
	var none domain.WebhookEvent
	c, err := read(secret)
	if err != nil {
		return none, domain.ErrUnavailable
	}
	kind, params, err := mime.ParseMediaType(http.Header(w.Headers).Get("Content-Type"))
	if err != nil {
		return none, domain.ErrUnauthenticated
	}
	var signed signature
	var parse func(region string) (domain.WebhookKind, hint, error)
	switch kind {
	case "application/json":
		var e event
		if json.Unmarshal(w.Body, &e) != nil {
			return none, domain.ErrUnauthenticated
		}
		signed, parse = signature{e.Signature.Timestamp.String(), e.Signature.Token, e.Signature.Signature}, e.Data.hint
	case "application/x-www-form-urlencoded", "multipart/form-data":
		f, err := readForm(w.Body, kind, params["boundary"])
		if err != nil {
			return none, domain.ErrUnauthenticated
		}
		signed, parse = signature{f.one("timestamp"), f.one("token"), f.one("signature")}, f.hint
	default:
		return none, domain.ErrUnauthenticated
	}
	if err := signed.verify(c.SigningKey, w.Now); err != nil {
		return none, err
	}
	out := domain.WebhookEvent{}
	var h hint
	if out.Kind, h, err = parse(c.Region); err != nil {
		return none, err
	}
	key := sha256.Sum256([]byte(c.SigningKey))
	out.Once = domain.WebhookToken{KeyFingerprint: hex.EncodeToString(key[:]), Token: signed.Token}
	id := sha256.Sum256([]byte(signed.Token))
	out.ID = "token-" + hex.EncodeToString(id[:])
	if out.Kind != domain.WebhookOther {
		out.Payload, err = json.Marshal(h)
	}
	return out, err
}

// event is a webhook with JSON.
type event struct {
	Signature struct {
		Timestamp        json.Number // or a string with one
		Token, Signature string
	}
	Data eventData `json:"event-data"`
}

type eventData struct {
	ID, Event, Recipient string
	Domain               json.RawMessage
	Message              struct {
		Headers struct {
			ID string `json:"message-id"`
		}
	}
	Storage struct {
		Key string
		URL json.RawMessage
	}
}

func (d eventData) hint(region string) (domain.WebhookKind, hint, error) {
	switch d.Event {
	case "stored":
		var named struct{ Name string }
		if json.Unmarshal(d.Domain, &named) != nil {
			_ = json.Unmarshal(d.Domain, &named.Name) // stays empty when it isn't a text either
		}
		var links []string
		if len(d.Storage.URL) > 0 && json.Unmarshal(d.Storage.URL, &links) != nil {
			links = make([]string, 1)
			if json.Unmarshal(d.Storage.URL, &links[0]) != nil {
				return "", hint{}, errBody
			}
		}
		h, err := stored(region, links, d.Storage.Key, named.Name)
		h.Recipient = claimed(d.Recipient)
		return domain.WebhookInbound, h, err
	case evDelivered, evFailed, evComplained:
		h := hint{EventID: d.ID, MessageID: bare(d.Message.Headers.ID)}
		if !eventID.MatchString(h.EventID) || h.MessageID == "" {
			return "", hint{}, errBody
		}
		return domain.WebhookDelivery, h, nil
	case "":
		return "", hint{}, errBody
	}
	return domain.WebhookOther, hint{}, nil
}

// claimed is an address that a webhook names, or "".
func claimed(address string) string {
	normal, _, err := domain.NormalizeAddress("recipient", address)
	if err != nil {
		return ""
	}
	return normal
}

// ofRegion says whether a host is the API of the region, or a storage host under it.
func ofRegion(region, host string) bool {
	api := "api.mailgun.net"
	if region == "eu" {
		api = "api.eu.mailgun.net"
	}
	host = strings.ToLower(host)
	return host == api || strings.HasSuffix(host, "."+api)
}

// stored returns where a message is. All that says so has to agree, and links have to
// be of the region. A link is only read, and never followed.
func stored(region string, links []string, key, name string) (hint, error) {
	var h hint
	for _, link := range links {
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
			!ofRegion(region, u.Hostname()) {
			return hint{}, errBody
		}
		rest, ok := strings.CutPrefix(u.Path, "/v3/domains/")
		of, id, found := strings.Cut(rest, "/messages/")
		if !ok || !found || h.Key != "" && (h.Key != id || !strings.EqualFold(h.Domain, of)) {
			return hint{}, errBody
		}
		h.Domain, h.Key = of, id
	}
	if len(links) == 0 {
		h.Domain, h.Key = name, key
	} else if key != "" && key != h.Key || name != "" && !strings.EqualFold(name, h.Domain) {
		return hint{}, errBody
	}
	of, err := domain.NormalizeDomain("domain", h.Domain)
	if err != nil || !storageKey.MatchString(h.Key) {
		return hint{}, errBody
	}
	h.Domain = of
	return h, nil
}

// fields are those of a form that are of use here. The others are skipped.
type fields url.Values

func (f fields) one(name string) string {
	if v := f[name]; len(v) == 1 {
		return v[0]
	}
	return ""
}

// agreed returns the value that all fields with these names have, or "" without any.
// It isn't ok when they differ.
func (f fields) agreed(names ...string) (value string, ok bool) {
	for _, name := range names {
		for _, v := range f[name] {
			if value != "" && v != value {
				return "", false
			}
			value = v
		}
	}
	return value, true
}

func readForm(body []byte, kind, boundary string) (fields, error) {
	if kind != "multipart/form-data" {
		v, err := url.ParseQuery(string(body))
		return fields(v), err
	}
	out, r := fields{}, multipart.NewReader(bytes.NewReader(body), boundary)
	for range maxParts {
		p, err := r.NextPart()
		if errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		name := p.FormName()
		value, err := io.ReadAll(io.LimitReader(p, maxField))
		if err != nil {
			return nil, err
		}
		out[name] = append(out[name], string(value))
	}
	return nil, errBody
}

// hint takes a notice of store(notify=...). What forward() sends has the message
// itself, which nobody signed, and is refused.
func (f fields) hint(region string) (domain.WebhookKind, hint, error) {
	if len(f["body-mime"]) > 0 {
		return "", hint{}, errBody
	}
	var links []string
	for _, name := range []string{"message-url", "storage.url"} {
		links = append(links, f[name]...)
	}
	key, ok := f.agreed("storage-key", "storage.key")
	name, same := f.agreed("domain")
	if !ok || !same {
		return "", hint{}, errBody
	}
	h, err := stored(region, links, key, name)
	h.Recipient = claimed(f.one("recipient"))
	return domain.WebhookInbound, h, err
}
