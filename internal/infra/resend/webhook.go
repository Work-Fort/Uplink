// SPDX-License-Identifier: Apache-2.0

package resend

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	// maxAge is how far the signed time may be from now, either way.
	maxAge       = 5 * time.Minute
	secretPrefix = "whsec_"
	maxSigned    = 16 // signatures looked at
	maxClaimed   = 200
)

var eventID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// one returns the only value of a header, or "".
func one(h map[string][]string, name string) string {
	if v := http.Header(h).Values(name); len(v) == 1 {
		return v[0]
	}
	return ""
}

// verify checks a signature of Svix, which Resend signs with, over the raw bytes.
// The secret can be several, for more than one endpoint or while one is replaced.
func verify(secret domain.Secret, w domain.Webhook) (id string, err error) {
	id, stamp, given := one(w.Headers, "Svix-Id"), one(w.Headers, "Svix-Timestamp"), one(w.Headers, "Svix-Signature")
	if !eventID.MatchString(id) || stamp == "" || given == "" {
		return "", domain.ErrUnauthenticated
	}
	var signatures [][]byte
	for _, s := range strings.Fields(given) {
		version, value, _ := strings.Cut(s, ",")
		if raw, err := base64.StdEncoding.DecodeString(value); err == nil && version == "v1" && len(signatures) < maxSigned {
			signatures = append(signatures, raw)
		}
	}
	valid := false
	for _, s := range strings.Fields(secret.Reveal()) {
		encoded, ok := strings.CutPrefix(s, secretPrefix)
		key, err := base64.StdEncoding.DecodeString(encoded)
		if !ok || err != nil || len(key) < 16 {
			continue
		}
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(id + "." + stamp + ".")) // never fails
		_, _ = mac.Write(w.Body)
		want := mac.Sum(nil)
		for _, got := range signatures {
			valid = hmac.Equal(got, want) || valid
		}
	}
	if !valid {
		return "", domain.ErrUnauthenticated
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return "", domain.ErrUnauthenticated
	}
	if signed := time.Unix(seconds, 0); signed.Before(w.Now.Add(-maxAge)) || signed.After(w.Now.Add(maxAge)) {
		return "", domain.ErrUnauthenticated
	}
	return id, nil
}

// notice is what is kept of an event: no subject, and nothing of the content.
type notice struct {
	EmailID    string                   `json:"email_id"`
	Claimed    []string                 `json:"claimed,omitempty"`
	Recipients []string                 `json:"recipients,omitempty"`
	State      domain.RecipientState    `json:"state,omitempty"`
	Suppress   domain.SuppressionReason `json:"suppress,omitempty"`
	Key        string                   `json:"key,omitempty"`
	OccurredAt time.Time                `json:"occurred_at"`
}

// ReadWebhook implements domain.WebhookReader.
func (*Adapter) ReadWebhook(_ context.Context, secret domain.Secret, w domain.Webhook) (domain.WebhookEvent, error) {
	id, err := verify(secret, w)
	if err != nil {
		return domain.WebhookEvent{}, err
	}
	unreadable := domain.Invalid("body", "it isn't an event")
	var kind struct{ Type string }
	if json.Unmarshal(w.Body, &kind) != nil {
		return domain.WebhookEvent{}, unreadable
	}
	out := domain.WebhookEvent{ID: id, Kind: domain.WebhookDelivery}
	var n notice
	switch kind.Type {
	case "email.received":
		out.Kind = domain.WebhookInbound
	case "email.delivered":
		n.State = domain.RecipientDelivered
	case "email.delivery_delayed":
		n.State = domain.RecipientDeferred
	case "email.bounced":
		n.State = domain.RecipientBounced
	case "email.complained":
		n.State, n.Suppress = domain.RecipientComplained, domain.SuppressedComplaint
	default:
		out.Kind = domain.WebhookOther
		return out, nil
	}
	var e struct {
		CreatedAt string `json:"created_at"`
		Data      struct {
			EmailID string `json:"email_id"`
			named
			Tags   tags
			Bounce struct{ Type string }
		}
	}
	if json.Unmarshal(w.Body, &e) != nil || !emailID.MatchString(e.Data.EmailID) {
		return domain.WebhookEvent{}, unreadable
	}
	n.EmailID, n.OccurredAt = e.Data.EmailID, timestamp(e.CreatedAt)
	if out.Kind == domain.WebhookInbound {
		n.Claimed = e.Data.claims()
	} else {
		n.Key = e.Data.Tags[tagKey]
		n.Recipients = e.Data.To[:min(len(e.Data.To), maxClaimed)]
		if n.State == domain.RecipientBounced && strings.EqualFold(e.Data.Bounce.Type, "Permanent") {
			n.Suppress = domain.SuppressedHardBounce
		}
	}
	out.Payload, err = json.Marshal(n)
	return out, err
}

// named are the addresses that Resend shows of a message. It documents none of
// them as the recipients of the SMTP envelope, and received_for as taken from
// Received headers, which a sender can write.
type named struct {
	To          []string
	Cc          []string
	Bcc         []string
	ReceivedFor []string `json:"received_for"`
}

func (n named) claims() (out []string) {
	for _, list := range [][]string{n.To, n.Cc, n.Bcc, n.ReceivedFor} {
		for _, a := range list {
			if len(out) < maxClaimed {
				out = append(out, bare(a))
			}
		}
	}
	return out
}

// DeliveryEvents implements domain.DeliveryEventHandler. An event is about one
// recipient. One that names several doesn't say whose outcome it has, so it
// changes nothing.
func (*Adapter) DeliveryEvents(payload []byte) ([]domain.DeliveryEvent, error) {
	var n notice
	if json.Unmarshal(payload, &n) != nil {
		return nil, errAnswer
	}
	if len(n.Recipients) != 1 {
		return nil, nil
	}
	return []domain.DeliveryEvent{{ProviderMessageID: n.EmailID, IdempotencyKey: n.Key, Recipients: []string{bare(n.Recipients[0])},
		State: n.State, Suppress: n.Suppress, OccurredAt: n.OccurredAt}}, nil
}
