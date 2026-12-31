// SPDX-License-Identifier: Apache-2.0

package mailmime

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
	"net/mail"
	"net/textproto"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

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

// Outgoing is how Compose writes a message.
type Outgoing struct {
	Now time.Time
	// MaxFiles is the most bytes of files, before Base64. More is ErrRejected.
	MaxFiles int64
	// MessageID is for the header, or "" to leave that to the provider.
	MessageID string
}

// Compose writes the raw message. Hidden recipients aren't in it.
func Compose(ctx context.Context, m domain.OutgoingMessage, with Outgoing) ([]byte, error) {
	c := m.Content
	size := int64(0)
	for _, o := range c.Attachments {
		if size += o.SizeBytes; size > with.MaxFiles {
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
	header("Date", with.Now.UTC().Format(time.RFC1123Z))
	if with.MessageID != "" {
		header("Message-ID", with.MessageID)
	}
	if messageID.MatchString(m.InReplyTo) {
		header("In-Reply-To", m.InReplyTo)
		header("References", m.InReplyTo)
	}
	header("MIME-Version", "1.0")

	if len(c.Attachments) == 0 {
		err := writeBody(c, func(is textproto.MIMEHeader) (io.Writer, error) {
			for _, name := range []string{"Content-Type", "Content-Transfer-Encoding"} {
				header(name, is[name]...)
			}
			out.WriteString("\r\n")
			return &out, nil
		})
		return out.Bytes(), err
	}
	w := multipart.NewWriter(&out)
	header("Content-Type", "multipart/mixed; boundary="+w.Boundary())
	out.WriteString("\r\n")
	err := writeBody(c, w.CreatePart)
	for _, o := range c.Attachments {
		if err != nil {
			return nil, err
		}
		err = attach(ctx, w, m, o)
	}
	err = errors.Join(err, w.Close())
	return out.Bytes(), err
}

// writeBody writes the text and, if there is any, the HTML as another form of it.
// start begins a part, or the message itself.
func writeBody(c domain.MessageContent, start func(textproto.MIMEHeader) (io.Writer, error)) error {
	if c.BodyHTML == "" {
		return writePart(start, "text/plain", c.BodyText)
	}
	var both bytes.Buffer
	w := multipart.NewWriter(&both)
	// The last form is the one to prefer.
	if err := errors.Join(writePart(w.CreatePart, "text/plain", c.BodyText), writePart(w.CreatePart, "text/html", c.BodyHTML), w.Close()); err != nil {
		return err
	}
	to, err := start(textproto.MIMEHeader{"Content-Type": {"multipart/alternative; boundary=" + w.Boundary()}})
	if err == nil {
		_, err = both.WriteTo(to)
	}
	return err
}

func writePart(start func(textproto.MIMEHeader) (io.Writer, error), kind, text string) error {
	to, err := start(textproto.MIMEHeader{"Content-Type": {kind + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
	if err != nil {
		return err
	}
	return writeText(to, text)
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
