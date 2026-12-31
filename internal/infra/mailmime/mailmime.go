// SPDX-License-Identifier: Apache-2.0

// Package mailmime reads raw messages (RFC 5322 and MIME), within limits, and writes
// them, for the adapters that have to do so themselves.
package mailmime

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html/charset"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// The limits of a message. Beyond any of them nothing of it is kept.
const (
	maxDepth   = 10 // multiparts in each other
	maxParts   = 500
	maxAttach  = 100
	maxDecoded = 40 << 20 // of all parts
	maxText    = 2 << 20  // of a body
)

// ErrMIME is a message that can't be read within the limits.
var ErrMIME = errors.New("the message is malformed or over a limit")

var messageID = regexp.MustCompile(`^<[^<>\s]{1,900}>$`)

var words = &mime.WordDecoder{CharsetReader: charset.NewReaderLabel}

func decoded(s string) string {
	if out, err := words.DecodeHeader(s); err == nil {
		return out
	}
	return s
}

func addresses(h mail.Header, name string) (out []domain.EmailAddress) {
	raw := h.Get(name)
	if raw == "" {
		return nil
	}
	list, err := (&mail.AddressParser{WordDecoder: words}).ParseList(raw)
	if err != nil {
		return []domain.EmailAddress{{Address: decoded(raw)}}
	}
	for _, a := range list {
		out = append(out, domain.EmailAddress{Address: a.Address, DisplayName: a.Name})
	}
	return out
}

// firstID returns the first Message-ID in a header, or "".
func firstID(s string) string {
	for _, f := range strings.Fields(s) {
		if messageID.MatchString(f) {
			return f
		}
	}
	return ""
}

// maxReferences bounds the Message-IDs that are looked for. The last are the nearest.
const maxReferences = 50

// references returns the Message-IDs that a message answers.
func references(h mail.Header) (out []string) {
	for _, f := range strings.Fields(h.Get("References") + " " + h.Get("In-Reply-To")) {
		if messageID.MatchString(f) && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out[max(0, len(out)-maxReferences):]
}

// automated tells the mail of lists and programs (RFC 2369, 2919 and 3834).
func automated(h mail.Header) bool {
	if len(h["List-Unsubscribe"])+len(h["List-Id"]) > 0 {
		return true
	}
	// The first word, before any parameter or comment.
	word := func(s string) string {
		s, _, _ = strings.Cut(s, ";")
		s, _, _ = strings.Cut(s, "(")
		return strings.ToLower(strings.TrimSpace(s))
	}
	return slices.ContainsFunc(h["Auto-Submitted"], func(s string) bool { return word(s) != "no" }) ||
		slices.ContainsFunc(h["Precedence"], func(s string) bool { return slices.Contains([]string{"bulk", "list", "junk"}, word(s)) })
}

// walker reads the parts of a message within the limits.
type walker struct {
	m              *domain.InboundMessage
	parts, decoded int
	text, html     strings.Builder
}

// header is what mail and parts have in common.
type header interface{ Get(string) string }

// Parse fills m from the raw message. It fails with ErrMIME.
func Parse(raw []byte, m *domain.InboundMessage) error {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ErrMIME
	}
	h, c := msg.Header, &m.Content
	if from := addresses(h, "From"); len(from) > 0 {
		c.From = from[0]
	}
	c.ReplyTo, c.To, c.Cc = addresses(h, "Reply-To"), addresses(h, "To"), addresses(h, "Cc")
	c.Subject, c.MessageID = decoded(h.Get("Subject")), firstID(h.Get("Message-Id"))
	if t, err := h.Date(); err == nil && t.Year() > 1970 && t.Year() < 10000 {
		c.SentAt = t.UTC()
	}
	for _, id := range []string{firstID(h.Get("References")), firstID(h.Get("In-Reply-To")), c.MessageID} {
		if m.ThreadID == "" {
			m.ThreadID = id
		}
	}
	m.References, m.Automated = references(h), automated(h)
	w := &walker{m: m}
	if err := w.part(h, msg.Body, 0); err != nil {
		return ErrMIME
	}
	c.BodyText, m.HTML = w.text.String(), w.html.String()
	return nil
}

func (w *walker) part(h header, body io.Reader, depth int) error {
	if w.parts++; w.parts > maxParts {
		return ErrMIME
	}
	kind, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if h.Get("Content-Type") == "" {
		kind = "text/plain"
	} else if err != nil {
		kind, params = "application/octet-stream", nil
	}
	if strings.HasPrefix(kind, "multipart/") {
		if depth++; depth > maxDepth || params["boundary"] == "" {
			return ErrMIME
		}
		r := multipart.NewReader(body, params["boundary"])
		for {
			p, err := r.NextRawPart()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if err := w.part(p.Header, p, depth); err != nil {
				return err
			}
		}
	}
	data, err := w.decode(h, body)
	if err != nil {
		return err
	}
	disposition, with, err := mime.ParseMediaType(h.Get("Content-Disposition"))
	if err != nil {
		with = nil
	}
	name := with["filename"]
	if name == "" {
		name = params["name"]
	}
	if disposition != "attachment" && name == "" && (kind == "text/plain" || kind == "text/html") {
		into := &w.text
		if kind == "text/html" {
			into = &w.html
		}
		text := unicode(data, params["charset"])
		if into.Len()+len(text) > maxText {
			return ErrMIME
		}
		into.WriteString(text) // never fails
		return nil
	}
	if len(w.m.Files) == maxAttach || len(data) > domain.MaxFileBytes {
		return ErrMIME
	}
	if name = decoded(name); name == "" {
		name = "attachment"
		if kind == "message/rfc822" {
			name = "message.eml"
		}
	}
	w.m.Files = append(w.m.Files, domain.InboundFile{Filename: name, MediaType: kind, Data: data})
	return nil
}

// decode undoes the transfer encoding. All parts together have one limit.
func (w *walker) decode(h header, r io.Reader) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(h.Get("Content-Transfer-Encoding"))) {
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, r)
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	}
	most := maxDecoded - w.decoded
	data, err := io.ReadAll(io.LimitReader(r, int64(most)+1))
	if err == nil && len(data) > most {
		err = ErrMIME
	}
	w.decoded += len(data)
	return data, err
}

func unicode(data []byte, label string) string {
	if label == "" {
		return string(data)
	}
	r, err := charset.NewReaderLabel(label, bytes.NewReader(data))
	if err != nil {
		return string(data)
	}
	out, err := io.ReadAll(io.LimitReader(r, maxText+1))
	if err != nil {
		return string(data)
	}
	return string(out)
}
