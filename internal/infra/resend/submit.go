// SPDX-License-Identifier: Apache-2.0

package resend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	// idempotencyWindow is for how long Resend remembers an Idempotency-Key.
	idempotencyWindow = 24 * time.Hour
	// maxFiles keeps the files below Resend's 40 MB, which are after Base64.
	maxFiles = 29 << 20
	// tagKey is the tag with the IdempotencyKey. Events and the API repeat it.
	tagKey = "uplink_submission"
)

type tag struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type attachment struct {
	Filename    string `json:"filename"`
	Content     string `json:"content"`
	ContentType string `json:"content_type,omitempty"`
}

type email struct {
	From        string            `json:"from"`
	To          []string          `json:"to"`
	Cc          []string          `json:"cc,omitempty"`
	Bcc         []string          `json:"bcc,omitempty"`
	ReplyTo     []string          `json:"reply_to,omitempty"`
	Subject     string            `json:"subject"`
	Text        string            `json:"text"`
	HTML        string            `json:"html,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Attachments []attachment      `json:"attachments,omitempty"`
	Tags        []tag             `json:"tags,omitempty"`
}

var (
	messageID = regexp.MustCompile(`^<[^<>\s]{1,900}>$`)
	tagValue  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	emailID   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// IdempotencyWindow implements domain.Submitter.
func (*Adapter) IdempotencyWindow() time.Duration { return idempotencyWindow }

func address(a domain.EmailAddress) string {
	if a.DisplayName == "" {
		return a.Address
	}
	return (&mail.Address{Name: a.DisplayName, Address: a.Address}).String()
}

// compose makes the same request for the same message each time, or Resend would
// refuse the repeat.
func compose(ctx context.Context, m domain.OutgoingMessage) (email, error) {
	c := m.Content
	e := email{From: address(c.From), Subject: c.Subject, Text: c.BodyText, HTML: c.BodyHTML}
	if e.Text == "" {
		e.Text = "\n" // a message needs a body
	}
	for _, a := range c.ReplyTo {
		e.ReplyTo = append(e.ReplyTo, address(a))
	}
	names := map[string]domain.EmailAddress{}
	for _, list := range [][]domain.EmailAddress{c.Cc, c.To} {
		for _, a := range list {
			names[a.Address] = a
		}
	}
	for _, r := range m.Recipients {
		shown := r.Address
		if a, ok := names[r.Address]; ok {
			shown = address(a)
		}
		switch r.Header {
		case domain.HeaderTo:
			e.To = append(e.To, shown)
		case domain.HeaderCc:
			e.Cc = append(e.Cc, shown)
		default:
			e.Bcc = append(e.Bcc, r.Address)
		}
	}
	// Resend needs somebody in To. One hidden recipient can be there, as only they
	// see it; more would see each other.
	if len(e.To) == 0 {
		switch {
		case len(e.Cc) > 0:
			e.To, e.Cc = e.Cc, nil
		case len(e.Bcc) == 1:
			e.To, e.Bcc = e.Bcc, nil
		default:
			return e, domain.ErrRejected
		}
	}
	if messageID.MatchString(m.InReplyTo) {
		e.Headers = map[string]string{"In-Reply-To": m.InReplyTo, "References": m.InReplyTo}
	}
	if tagValue.MatchString(m.IdempotencyKey) {
		e.Tags = []tag{{tagKey, m.IdempotencyKey}}
	}
	size := int64(0)
	for _, o := range c.Attachments {
		if size += o.SizeBytes; size > maxFiles {
			return e, domain.ErrRejected
		}
	}
	for _, o := range c.Attachments {
		data, err := read(ctx, m, o)
		if err != nil {
			return e, err
		}
		e.Attachments = append(e.Attachments, attachment{o.Filename, base64.StdEncoding.EncodeToString(data), o.MediaType})
	}
	return e, nil
}

func read(ctx context.Context, m domain.OutgoingMessage, o domain.StoredObject) ([]byte, error) {
	f, err := m.Open(ctx, o)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, o.SizeBytes+1))
	if err = errors.Join(err, f.Close()); err == nil && int64(len(data)) != o.SizeBytes {
		err = errors.New("a stored file has another size")
	}
	return data, err
}

// Submit implements domain.Submitter.
func (a *Adapter) Submit(ctx context.Context, account domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error) {
	if m.IdempotencyKey == "" || len(m.IdempotencyKey) > 256 {
		return domain.SubmitResult{}, domain.ErrRejected
	}
	e, err := compose(ctx, m)
	if err != nil {
		return domain.SubmitResult{}, err
	}
	var out struct{ ID string }
	err = a.call(ctx, account.Credential, http.MethodPost, "/emails", map[string]string{"Idempotency-Key": m.IdempotencyKey}, e, &out, maxAnswer)
	var refused *apiError
	if errors.As(err, &refused) {
		switch refused.status {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed,
			http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			return domain.SubmitResult{}, fmt.Errorf("%w: %w", domain.ErrRejected, err)
		}
		// 409 means that Resend has seen the key, and 5xx can be anything.
	}
	if err == nil && !emailID.MatchString(out.ID) {
		err = errAnswer
	}
	return domain.SubmitResult{ProviderMessageID: out.ID}, err
}

// FindSubmission implements domain.SubmissionFinder.
func (a *Adapter) FindSubmission(ctx context.Context, account domain.Account, id string) (domain.SubmitResult, string, error) {
	if !emailID.MatchString(id) {
		return domain.SubmitResult{}, "", nil
	}
	var out struct {
		ID        string
		CreatedAt string `json:"created_at"`
		Tags      tags
	}
	err := a.call(ctx, account.Credential, http.MethodGet, "/emails/"+url.PathEscape(id), nil, nil, &out, maxAnswer)
	var refused *apiError
	if errors.As(err, &refused) && refused.status == http.StatusNotFound {
		return domain.SubmitResult{}, "", nil
	}
	if err == nil && out.ID != id {
		err = errAnswer
	}
	if err != nil {
		return domain.SubmitResult{}, "", err
	}
	return domain.SubmitResult{ProviderMessageID: id, AcceptedAt: timestamp(out.CreatedAt)}, out.Tags[tagKey], nil
}

// tags are an object in events, and a list in the API.
type tags map[string]string

// UnmarshalJSON implements json.Unmarshaler. Tags of another form are none.
func (t *tags) UnmarshalJSON(raw []byte) error {
	*t = tags{}
	var object map[string]string
	if json.Unmarshal(raw, &object) == nil {
		for k, v := range object {
			(*t)[k] = v
		}
		return nil
	}
	var list []tag
	if json.Unmarshal(raw, &list) == nil {
		for _, one := range list {
			(*t)[one.Name] = one.Value
		}
	}
	return nil
}
