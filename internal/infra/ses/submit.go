// SPDX-License-Identifier: Apache-2.0

package ses

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/http/httptrace"
	"net/mail"
	"net/textproto"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	// maxFiles keeps a message below SES's 40 MB, which are after Base64.
	maxFiles = 28 << 20
	// maxRecipients is SES's limit for one message.
	maxRecipients = 50
	// tagKey is the tag with the IdempotencyKey. Events repeat it.
	tagKey = "uplink_submission"
)

var (
	messageID = regexp.MustCompile(`^<[^<>\s]{1,900}>$`)
	tagValue  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	sentID    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// IdempotencyWindow implements domain.Submitter. SES has no idempotency keys, so
// no call is ever repeated. The events of a message find a lost answer.
func (*Adapter) IdempotencyWindow() time.Duration { return 0 }

// Submit implements domain.Submitter.
func (a *Adapter) Submit(ctx context.Context, account domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error) {
	var none domain.SubmitResult
	c, err := read(account.Credential)
	if err != nil {
		return none, fmt.Errorf("%w: %w", domain.ErrRejected, err)
	}
	if !tagValue.MatchString(m.IdempotencyKey) || len(m.Recipients) == 0 || len(m.Recipients) > maxRecipients {
		return none, domain.ErrRejected
	}
	raw, err := compose(ctx, m, a.now())
	if err != nil {
		return none, a.notSent(err)
	}
	keys := a.keys(account, c)
	if _, err := keys.Retrieve(ctx); err != nil {
		return none, a.notSent(a.clean(err))
	}
	in := &sesv2.SendEmailInput{Content: &types.EmailContent{Raw: &types.RawMessage{Data: raw}}, Destination: &types.Destination{},
		EmailTags: []types.MessageTag{{Name: ptr(tagKey), Value: &m.IdempotencyKey}}}
	if c.ConfigurationSet != "" {
		in.ConfigurationSetName = &c.ConfigurationSet
	}
	for _, r := range m.Recipients {
		to := &in.Destination.BccAddresses
		switch r.Header {
		case domain.HeaderTo:
			to = &in.Destination.ToAddresses
		case domain.HeaderCc:
			to = &in.Destination.CcAddresses
		}
		*to = append(*to, r.Address)
	}
	// Without a connection SES surely has nothing. After that it may.
	var connected atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	out, err := a.api(keys, c).SendEmail(traced, in)
	if err != nil {
		err = a.clean(err)
		var p *problem
		switch {
		case errors.As(err, &p) && p.status >= 400 && p.status < 500 && p.status != http.StatusRequestTimeout, !connected.Load():
			return none, a.notSent(err)
		}
		return none, err
	}
	if out.MessageId == nil || !sentID.MatchString(*out.MessageId) {
		return none, errors.New("amazon's answer has no message ID")
	}
	return domain.SubmitResult{ProviderMessageID: *out.MessageId}, nil
}

func ptr[T any](v T) *T { return &v }

// notSent says of an error from before SES took anything whether to try again.
func (a *Adapter) notSent(err error) error {
	var p *problem
	var throttled *domain.ThrottledError
	switch {
	case errors.Is(err, domain.ErrRejected), errors.As(err, &throttled):
		return err
	case errors.As(err, &p) && p.status < 500:
		return fmt.Errorf("%w: %w", domain.ErrRejected, err)
	}
	return &domain.ThrottledError{Until: a.now().Add(unreachable)}
}

func address(a domain.EmailAddress) string {
	if a.DisplayName == "" {
		return a.Address
	}
	return (&mail.Address{Name: a.DisplayName, Address: a.Address}).String()
}

// subject encodes what a header line can't have, or what would be too long for one.
func subject(s string) string {
	simple := len(s) <= 200 && strings.TrimSpace(s) == s && !strings.Contains(s, "=?")
	for _, r := range s {
		simple = simple && r >= ' ' && r <= '~'
	}
	if simple {
		return s
	}
	var words []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			words = append(words, "=?utf-8?b?"+base64.StdEncoding.EncodeToString([]byte(word.String()))+"?=")
			word.Reset()
		}
	}
	for _, r := range s {
		if word.Len() >= 40 {
			flush()
		}
		word.WriteRune(r) // never fails
	}
	flush()
	return strings.Join(words, "\r\n ")
}

// compose writes the message. Hidden recipients aren't in it.
func compose(ctx context.Context, m domain.OutgoingMessage, now time.Time) ([]byte, error) {
	c := m.Content
	size := int64(0)
	for _, o := range c.Attachments {
		if size += o.SizeBytes; size > maxFiles {
			return nil, domain.ErrRejected
		}
	}
	names := map[string]domain.EmailAddress{}
	for _, list := range [][]domain.EmailAddress{c.Cc, c.To} {
		for _, a := range list {
			names[a.Address] = a
		}
	}
	shown := map[domain.HeaderKind][]string{}
	for _, r := range m.Recipients {
		one := r.Address
		if a, ok := names[r.Address]; ok {
			one = address(a)
		}
		shown[r.Header] = append(shown[r.Header], one)
	}
	var out bytes.Buffer
	header := func(name string, values ...string) {
		if len(values) > 0 {
			fmt.Fprintf(&out, "%s: %s\r\n", name, strings.Join(values, ",\r\n "))
		}
	}
	header("From", address(c.From))
	var replies []string
	for _, a := range c.ReplyTo {
		replies = append(replies, address(a))
	}
	header("Reply-To", replies...)
	header("To", shown[domain.HeaderTo]...)
	header("Cc", shown[domain.HeaderCc]...)
	if len(shown[domain.HeaderTo])+len(shown[domain.HeaderCc]) == 0 {
		header("To", "undisclosed-recipients:;")
	}
	header("Subject", subject(c.Subject))
	header("Date", now.UTC().Format(time.RFC1123Z))
	if messageID.MatchString(m.InReplyTo) {
		header("In-Reply-To", m.InReplyTo)
		header("References", m.InReplyTo)
	}
	header("MIME-Version", "1.0")

	text := textproto.MIMEHeader{"Content-Type": {"text/plain; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}}
	if len(c.Attachments) == 0 {
		for name, v := range text {
			header(name, v...)
		}
		out.WriteString("\r\n")
		err := writeText(&out, c.BodyText)
		return out.Bytes(), err
	}
	w := multipart.NewWriter(&out)
	header("Content-Type", "multipart/mixed; boundary="+w.Boundary())
	out.WriteString("\r\n")
	p, err := w.CreatePart(text)
	if err == nil {
		err = writeText(p, c.BodyText)
	}
	for _, o := range c.Attachments {
		if err != nil {
			return nil, err
		}
		err = attach(ctx, w, m, o)
	}
	err = errors.Join(err, w.Close())
	return out.Bytes(), err
}

func writeText(to io.Writer, text string) error {
	w := quotedprintable.NewWriter(to)
	_, err := io.WriteString(w, text)
	return errors.Join(err, w.Close())
}

// attach adds a file as Base64, in lines.
func attach(ctx context.Context, w *multipart.Writer, m domain.OutgoingMessage, o domain.StoredObject) error {
	kind, _, err := mime.ParseMediaType(o.MediaType)
	if err != nil || strings.HasPrefix(kind, "multipart/") || strings.HasPrefix(kind, "message/") {
		kind = "application/octet-stream" // those two may not be Base64
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": o.Filename})
	if disposition == "" {
		disposition = "attachment"
	}
	p, err := w.CreatePart(textproto.MIMEHeader{"Content-Type": {kind}, "Content-Transfer-Encoding": {"base64"}, "Content-Disposition": {disposition}})
	if err != nil {
		return err
	}
	f, err := m.Open(ctx, o)
	if err != nil {
		return err
	}
	lines := &lineWriter{to: p}
	encoder := base64.NewEncoder(base64.StdEncoding, lines)
	n, err := io.Copy(encoder, io.LimitReader(f, o.SizeBytes+1))
	if err = errors.Join(err, encoder.Close(), f.Close()); err == nil && n != o.SizeBytes {
		err = errors.New("a stored file has another size")
	}
	return err
}

// lineWriter breaks Base64 into lines of 76.
type lineWriter struct {
	to  io.Writer
	col int
}

func (l *lineWriter) Write(b []byte) (n int, err error) {
	for len(b) > 0 {
		if l.col == 76 {
			if _, err := io.WriteString(l.to, "\r\n"); err != nil {
				return n, err
			}
			l.col = 0
		}
		k, err := l.to.Write(b[:min(len(b), 76-l.col)])
		n, l.col, b = n+k, l.col+k, b[k:]
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
