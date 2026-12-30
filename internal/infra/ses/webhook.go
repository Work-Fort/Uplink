// SPDX-License-Identifier: Apache-2.0

package ses

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // SignatureVersion 1, which is the default of SNS
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	// maxAge is how old a message may be. SNS keeps its first timestamp when it
	// tries again, which it does for an hour at most. A repeat within that time is
	// noticed by its ID.
	maxAge      = 65 * time.Minute
	maxAhead    = 5 * time.Minute
	certFor     = 24 * time.Hour
	maxCert     = 64 << 10
	maxCerts    = 16
	maxAnswer   = 64 << 10
	maxAffected = 200
)

type cert struct {
	*x509.Certificate
	until time.Time
}

// message is what SNS sends. Pointers tell a missing field from an empty one.
type message struct {
	Type, MessageID, TopicArn, Message, Timestamp string
	Subject                                       *string
	Token, SubscribeURL                           string
	SignatureVersion, Signature, SigningCertURL   string
}

// The types of messages.
const (
	notification = "Notification"
	subscription = "SubscriptionConfirmation"
	unsubscribed = "UnsubscribeConfirmation"
)

// signed is the text that SNS signs.
func (m message) signed() (string, bool) {
	fields := []string{"Message", m.Message, "MessageId", m.MessageID}
	switch m.Type {
	case notification:
		if m.Subject != nil {
			fields = append(fields, "Subject", *m.Subject)
		}
	case subscription, unsubscribed:
		fields = append(fields, "SubscribeURL", m.SubscribeURL)
	default:
		return "", false
	}
	fields = append(fields, "Timestamp", m.Timestamp)
	if m.Type != notification {
		fields = append(fields, "Token", m.Token)
	}
	fields = append(fields, "TopicArn", m.TopicArn, "Type", m.Type)
	return strings.Join(fields, "\n") + "\n", true
}

var (
	certPath = regexp.MustCompile(`^/SimpleNotificationService-[A-Za-z0-9]{1,128}\.pem$`)
	snsID    = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)
	snsToken = regexp.MustCompile(`^[A-Za-z0-9]+$`)
)

func host(topic string) string {
	return "sns." + topicARN.FindStringSubmatch(topic)[1] + ".amazonaws.com"
}

// certificate gets the certificate of SNS in the region of the topic, from there
// and nowhere else.
func (a *Adapter) certificate(ctx context.Context, topic, link string) (*x509.Certificate, error) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host != host(topic) || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || !certPath.MatchString(u.Path) {
		return nil, domain.ErrUnauthenticated
	}
	link, now := "https://"+u.Host+u.Path, a.now()
	a.mu.Lock()
	known, ok := a.certs[link]
	a.mu.Unlock()
	if ok && now.Before(known.until) {
		return known.Certificate, nil
	}
	raw, err := a.get(ctx, link, maxCert)
	var p *problem
	if errors.As(err, &p) && p.status < 500 && p.status != http.StatusTooManyRequests {
		return nil, domain.ErrUnauthenticated // there is none
	} else if err != nil {
		return nil, domain.ErrUnavailable
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, domain.ErrUnauthenticated
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, domain.ErrUnauthenticated
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.certs) >= maxCerts {
		clear(a.certs)
	}
	a.certs[link] = cert{c, now.Add(certFor)}
	return c, nil
}

// verify checks that SNS signed the message, for this topic and not long ago.
// Everybody can have a topic whose messages SNS signs, so the topic counts too.
func (a *Adapter) verify(ctx context.Context, topic string, m message, now time.Time) error {
	text, ok := m.signed()
	signature, err := base64.StdEncoding.DecodeString(m.Signature)
	if !ok || err != nil || m.TopicArn != topic || !snsID.MatchString(m.MessageID) {
		return domain.ErrUnauthenticated
	}
	var hash crypto.Hash
	var sum []byte
	switch m.SignatureVersion {
	case "1":
		s := sha1.Sum([]byte(text)) //nolint:gosec // see the import
		hash, sum = crypto.SHA1, s[:]
	case "2":
		s := sha256.Sum256([]byte(text))
		hash, sum = crypto.SHA256, s[:]
	default:
		return domain.ErrUnauthenticated
	}
	c, err := a.certificate(ctx, topic, m.SigningCertURL)
	if err != nil {
		return err
	}
	key, ok := c.PublicKey.(*rsa.PublicKey)
	if !ok || now.Before(c.NotBefore) || now.After(c.NotAfter) || rsa.VerifyPKCS1v15(key, hash, sum, signature) != nil {
		return domain.ErrUnauthenticated
	}
	sent, err := time.Parse(time.RFC3339, m.Timestamp)
	if err != nil || sent.Before(now.Add(-maxAge)) || sent.After(now.Add(maxAhead)) {
		return domain.ErrUnauthenticated
	}
	return nil
}

// WebhookOptions implements domain.WebhookOptioner. SNS has no shared secret; the
// credential names the topic.
func (*Adapter) WebhookOptions() domain.WebhookOptions {
	return domain.WebhookOptions{SameCredential: true}
}

// ReadWebhook implements domain.WebhookReader. SNS signs fields of the body, so
// that much is parsed first; what SES says in it only after that.
func (a *Adapter) ReadWebhook(ctx context.Context, secret domain.Secret, w domain.Webhook) (domain.WebhookEvent, error) {
	c, err := read(secret)
	if err != nil || c.TopicARN == "" {
		return domain.WebhookEvent{}, domain.ErrUnavailable
	}
	var m message
	if json.Unmarshal(w.Body, &m) != nil {
		return domain.WebhookEvent{}, domain.ErrUnauthenticated
	}
	if err := a.verify(ctx, c.TopicARN, m, w.Now); err != nil {
		return domain.WebhookEvent{}, err
	}
	out := domain.WebhookEvent{ID: m.MessageID, Kind: domain.WebhookOther}
	switch m.Type {
	case subscription:
		if !snsToken.MatchString(m.Token) {
			return domain.WebhookEvent{}, domain.Invalid("body", "it has no token")
		}
		out.Kind = domain.WebhookConfirm
		out.Payload, err = json.Marshal(confirmation{m.TopicArn, m.Token})
	case notification:
		if n, ok := parse(m.Message); ok {
			out.Kind = domain.WebhookDelivery
			out.Payload, err = json.Marshal(n)
		}
	}
	return out, err
}

type confirmation struct {
	Topic string `json:"topic"`
	Token string `json:"token"`
}

// ConfirmWebhook implements domain.WebhookConfirmer. The link in the message is not
// used: the same call is made to SNS in the region of the connection's own topic.
func (a *Adapter) ConfirmWebhook(ctx context.Context, account domain.Account, payload []byte) error {
	c, err := read(account.Credential)
	if err != nil {
		return err
	}
	var n confirmation
	if err := json.Unmarshal(payload, &n); err != nil {
		return err
	}
	if n.Topic != c.TopicARN {
		return nil // the connection has another topic by now
	}
	query := url.Values{"Action": {"ConfirmSubscription"}, "Version": {"2010-03-31"}, "TopicArn": {n.Topic}, "Token": {n.Token}}
	_, err = a.get(ctx, "https://"+host(n.Topic)+"/?"+query.Encode(), maxAnswer)
	return err
}

// notice is what is kept of an event: nothing of the content.
type notice struct {
	MessageID  string                   `json:"message_id"`
	Key        string                   `json:"key,omitempty"`
	AcceptedAt time.Time                `json:"accepted_at"`
	Recipients []string                 `json:"recipients"`
	State      domain.RecipientState    `json:"state"`
	Suppress   domain.SuppressionReason `json:"suppress,omitempty"`
	OccurredAt time.Time                `json:"occurred_at"`
}

type affected []struct {
	EmailAddress string `json:"emailAddress"`
}

func (a affected) addresses() (out []string) {
	for _, one := range a {
		out = append(out, one.EmailAddress)
	}
	return out
}

// parse reads an event of a configuration set, or a notification of an identity,
// which has another name for its type and no tags. Anything else is of no use.
func parse(text string) (n notice, ok bool) {
	var e struct {
		EventType        string `json:"eventType"`
		NotificationType string `json:"notificationType"`
		Mail             struct {
			Timestamp   string              `json:"timestamp"`
			MessageID   string              `json:"messageId"`
			Destination []string            `json:"destination"`
			Tags        map[string][]string `json:"tags"`
		} `json:"mail"`
		Delivery struct {
			Timestamp  string   `json:"timestamp"`
			Recipients []string `json:"recipients"`
		} `json:"delivery"`
		Delay struct {
			Timestamp  string   `json:"timestamp"`
			Recipients affected `json:"delayedRecipients"`
		} `json:"deliveryDelay"`
		Bounce struct {
			Timestamp  string   `json:"timestamp"`
			Type       string   `json:"bounceType"`
			Recipients affected `json:"bouncedRecipients"`
		} `json:"bounce"`
		Complaint struct {
			Timestamp  string   `json:"timestamp"`
			Feedback   string   `json:"complaintFeedbackType"`
			Recipients affected `json:"complainedRecipients"`
		} `json:"complaint"`
	}
	if json.Unmarshal([]byte(text), &e) != nil || !sentID.MatchString(e.Mail.MessageID) {
		return n, false // such as the greeting that SES sends to a new topic
	}
	n.MessageID = e.Mail.MessageID
	at := e.Mail.Timestamp
	kind := e.EventType
	if kind == "" {
		kind = e.NotificationType
	}
	switch kind {
	case "Delivery":
		n.State, n.Recipients, at = domain.RecipientDelivered, e.Delivery.Recipients, e.Delivery.Timestamp
	case "DeliveryDelay":
		n.State, n.Recipients, at = domain.RecipientDeferred, e.Delay.Recipients.addresses(), e.Delay.Timestamp
	case "Bounce":
		n.State, n.Recipients, at = domain.RecipientBounced, e.Bounce.Recipients.addresses(), e.Bounce.Timestamp
		if e.Bounce.Type == "Permanent" {
			n.Suppress = domain.SuppressedHardBounce
		}
	case "Complaint":
		if e.Complaint.Feedback == "not-spam" {
			return n, false // the opposite of a complaint
		}
		// Mailbox providers often hide who complained. SES then names all who can have
		// done so, and wants none of them to get more mail.
		n.State, n.Suppress = domain.RecipientComplained, domain.SuppressedComplaint
		n.Recipients, at = e.Complaint.Recipients.addresses(), e.Complaint.Timestamp
	case "Reject": // SES took it, found a virus, and sent it to nobody
		n.State, n.Recipients = domain.RecipientFailed, e.Mail.Destination
	default:
		return n, false
	}
	n.Recipients = n.Recipients[:min(len(n.Recipients), maxAffected)]
	for i, r := range n.Recipients {
		if a, err := mail.ParseAddress(r); err == nil {
			n.Recipients[i] = a.Address
		}
	}
	n.OccurredAt = timestamp(at)
	// Only who has the keys of the account can set tags.
	if key := e.Mail.Tags[tagKey]; len(key) == 1 {
		n.Key, n.AcceptedAt = key[0], timestamp(e.Mail.Timestamp)
	}
	return n, len(n.Recipients) > 0
}

func timestamp(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// DeliveryEvents implements domain.DeliveryEventHandler.
func (*Adapter) DeliveryEvents(payload []byte) ([]domain.DeliveryEvent, error) {
	var n notice
	if err := json.Unmarshal(payload, &n); err != nil {
		return nil, err
	}
	return []domain.DeliveryEvent{{ProviderMessageID: n.MessageID, IdempotencyKey: n.Key, AcceptedAt: n.AcceptedAt,
		Recipients: n.Recipients, State: n.State, Suppress: n.Suppress, OccurredAt: n.OccurredAt}}, nil
}
