// SPDX-License-Identifier: Apache-2.0

package imapsmtp

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	// uidWindow is how many UIDs one command asks for.
	uidWindow = 500
	// maxReplies bounds the replies to one command.
	maxReplies = 20_000
)

// imapClient knows the little of IMAP4rev1 (RFC 3501) that reading a folder needs.
// It opens the folder read-only, and has no command that changes anything.
type imapClient struct {
	*session
	tag  int
	caps map[string]bool
}

// token is a word of a reply: '(' or ')', or 's' for an atom, a string or a literal.
type token struct {
	kind byte
	text string
}

// reply is an untagged reply. One with a status has its text in rest, and any other
// one its tokens.
type reply struct {
	status string
	rest   string
	tokens []token
}

var statuses = []string{"OK", "NO", "BAD", "BYE", "PREAUTH"}

func statusOf(s string) (status, rest string) {
	word, rest, _ := strings.Cut(s, " ")
	if word = strings.ToUpper(word); slices.Contains(statuses, word) {
		return word, rest
	}
	return "", s
}

// split adds the tokens of a line, and returns the size of the literal that follows
// it, or -1.
func split(line string, out []token) ([]token, int64, error) {
	for line != "" {
		switch line[0] {
		case ' ':
			line = line[1:]
		case '(', ')':
			out, line = append(out, token{kind: line[0]}), line[1:]
		case '"':
			var text strings.Builder
			i := 1
			for ; i < len(line) && line[i] != '"'; i++ {
				if line[i] == '\\' {
					i++
				}
				if i < len(line) {
					text.WriteByte(line[i]) // never fails
				}
			}
			if i >= len(line) {
				return nil, 0, errReply
			}
			out, line = append(out, token{'s', text.String()}), line[i+1:]
		case '{':
			n, err := strconv.ParseInt(strings.TrimSuffix(line[1:], "}"), 10, 64)
			if err != nil || n < 0 || !strings.HasSuffix(line, "}") {
				return nil, 0, errReply
			}
			return out, n, nil
		default:
			end := strings.IndexAny(line, " ()\"")
			if end < 0 {
				end = len(line)
			}
			out, line = append(out, token{'s', line[:end]}), line[end:]
		}
	}
	return out, -1, nil
}

// untagged reads the rest of a reply, with its literals.
func (c *imapClient) untagged(line string) (r reply, err error) {
	if r.status, r.rest = statusOf(line); r.status != "" {
		return r, nil
	}
	for {
		var literal int64
		if r.tokens, literal, err = split(line, r.tokens); err != nil || literal < 0 {
			return r, err
		}
		if literal > maxRaw+1 {
			return r, errTooMuch
		}
		data, err := io.ReadAll(io.LimitReader(c.r, literal))
		if err != nil || int64(len(data)) != literal {
			return r, errReply
		}
		r.tokens = append(r.tokens, token{'s', string(data)})
		if line, err = c.line(); err != nil {
			return r, err
		}
	}
}

// errNo is a command that the server didn't carry out.
var errNo = errors.New("the mail server refused a command")

// command sends a command and returns the untagged replies to it. answer is for a
// server that asks for more, and may be "".
func (c *imapClient) command(command, answer string) (out []reply, err error) {
	c.tag++
	tag := fmt.Sprintf("u%d", c.tag)
	if err := c.send(tag + " " + command); err != nil {
		return nil, err
	}
	for range maxReplies {
		line, err := c.line()
		if err != nil {
			return nil, err
		}
		first, rest, _ := strings.Cut(line, " ")
		switch first {
		case tag:
			if status, _ := statusOf(rest); status != "OK" {
				return nil, errNo
			}
			return out, nil
		case "+":
			if answer == "" {
				return nil, errReply
			}
			if err := c.send(answer); err != nil {
				return nil, err
			}
			answer = ""
		case "*":
			r, err := c.untagged(rest)
			if err != nil {
				return nil, err
			}
			out = append(out, r)
		default:
			return nil, errReply
		}
	}
	return nil, errTooMuch
}

func (c *imapClient) capability() error {
	replies, err := c.command("CAPABILITY", "")
	c.caps = map[string]bool{}
	for _, r := range replies {
		if len(r.tokens) > 0 && strings.EqualFold(r.tokens[0].text, "CAPABILITY") {
			for _, t := range r.tokens[1:] {
				c.caps[strings.ToUpper(t.text)] = true
			}
		}
	}
	return err
}

func quoted(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func ascii(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > '~' })
}

func plainAuth(s server) string {
	return base64.StdEncoding.EncodeToString([]byte("\x00" + s.Username + "\x00" + s.Password))
}

// signIn sends the credential, which only ever goes over TLS.
func (a *Adapter) signInIMAP(ctx context.Context, s server) (c *imapClient, err error) {
	open, err := a.dialer.open(ctx, s)
	if err != nil {
		return nil, err
	}
	c = &imapClient{session: open}
	defer func() {
		if err != nil {
			_ = open.under.Close()
		}
	}()
	greeting, err := c.line()
	if err != nil {
		return nil, err
	}
	// A PREAUTH in the clear would keep STARTTLS from being used.
	if status, _ := statusOf(strings.TrimPrefix(greeting, "* ")); status != "OK" {
		return nil, errReply
	}
	if s.TLSMode == tlsStart {
		if err := c.capability(); err != nil {
			return nil, err
		}
		if !c.caps["STARTTLS"] {
			return nil, errStartTLS
		}
		if _, err := c.command("STARTTLS", ""); err != nil {
			return nil, errStartTLS
		}
		if err := c.upgrade(ctx, &a.dialer, s); err != nil {
			return nil, err
		}
	}
	if err := c.capability(); err != nil { // what was said before TLS doesn't count
		return nil, err
	}
	switch {
	case c.caps["AUTH=PLAIN"]:
		_, err = c.command("AUTHENTICATE PLAIN", plainAuth(s))
	case c.caps["LOGINDISABLED"] || !ascii(s.Username+s.Password):
		err = errNo
	default:
		_, err = c.command("LOGIN "+quoted(s.Username)+" "+quoted(s.Password), "")
	}
	if errors.Is(err, errNo) {
		err = errLogin
	}
	return c, err
}

// folderName encodes a name as IMAP does (RFC 3501, 5.1.3).
func folderName(s string) string {
	var out strings.Builder
	var other []rune
	flush := func() {
		if len(other) == 0 {
			return
		}
		var b []byte
		for _, u := range utf16.Encode(other) {
			b = binary.BigEndian.AppendUint16(b, u)
		}
		out.WriteString("&" + strings.ReplaceAll(base64.RawStdEncoding.EncodeToString(b), "/", ",") + "-")
		other = nil
	}
	for _, r := range s {
		switch {
		case r > '~':
			other = append(other, r)
			continue
		case r == '&':
			flush()
			out.WriteString("&-")
			continue
		}
		flush()
		out.WriteRune(r) // never fails
	}
	flush()
	return out.String()
}

// examine opens a folder read-only.
func (c *imapClient) examine(folder string) (validity, next uint32, err error) {
	replies, err := c.command("EXAMINE "+quoted(folderName(folder)), "")
	if errors.Is(err, errNo) {
		err = errFolder
	}
	if err != nil {
		return 0, 0, err
	}
	for _, r := range replies {
		code, _, _ := strings.Cut(strings.TrimPrefix(r.rest, "["), "]")
		name, value, _ := strings.Cut(code, " ")
		n, err := strconv.ParseUint(value, 10, 32)
		if r.status != "OK" || !strings.HasPrefix(r.rest, "[") || err != nil {
			continue
		}
		switch strings.ToUpper(name) {
		case "UIDVALIDITY":
			validity = uint32(n)
		case "UIDNEXT":
			next = uint32(n)
		}
	}
	if validity == 0 || next == 0 {
		return 0, 0, errReply // without both there is no telling old mail from new
	}
	return validity, next, nil
}

// fetch returns the items of each message, by UID.
func (c *imapClient) fetch(set, items string) (map[uint32]map[string]string, error) {
	replies, err := c.command("UID FETCH "+set+" ("+items+")", "")
	if err != nil {
		return nil, err
	}
	out := map[uint32]map[string]string{}
	for _, r := range replies {
		t := r.tokens
		if len(t) < 3 || !strings.EqualFold(t[1].text, "FETCH") || t[2].kind != '(' {
			continue
		}
		found := map[string]string{}
		for i := 3; i+1 < len(t) && t[i].kind == 's'; i++ {
			key := strings.ToUpper(t[i].text)
			key, _, _ = strings.Cut(key, "<") // where a part of the body begins
			if i++; t[i].kind == 's' {
				found[key] = t[i].text
				continue
			}
			for depth := 0; i < len(t); i++ { // a list, such as the flags
				switch t[i].kind {
				case '(':
					depth++
				case ')':
					depth--
				}
				if depth == 0 {
					break
				}
			}
		}
		uid, err := strconv.ParseUint(found["UID"], 10, 32)
		if err != nil {
			continue // news about flags
		}
		if out[uint32(uid)] == nil {
			out[uint32(uid)] = map[string]string{}
		}
		for k, v := range found {
			out[uint32(uid)][k] = v
		}
	}
	return out, nil
}

// pullIMAP reads the messages after the last UID. The position is that UID.
func (a *Adapter) pullIMAP(ctx context.Context, s imapServer, saved func(domain.PullScope) (string, bool, error)) (r domain.PullResult, err error) {
	c, err := a.signInIMAP(ctx, s.server)
	if err != nil {
		return r, err
	}
	defer c.under.Close() //nolint:errcheck // nothing is lost
	validity, next, err := c.examine(s.Folder)
	if err != nil {
		return r, err
	}
	r.Scope = domain.PullScope{AccountFingerprint: s.fingerprint("imap"), Protocol: "imap", Folder: s.Folder, Epoch: strconv.FormatUint(uint64(validity), 10)}
	r.Checkpoint = strconv.FormatUint(uint64(next-1), 10)
	before, found, err := saved(r.Scope)
	if err != nil {
		return r, err
	}
	if !found {
		c.end("u0 LOGOUT")
		return r, nil
	}
	if before == "" {
		before = "0" // below every UID
	}
	read, err := strconv.ParseUint(before, 10, 32)
	if err != nil {
		return r, errors.New("a stored position can't be read")
	}
	last, newest := uint32(read), next-1
	r.Checkpoint = before
	if newest <= last {
		c.end("u0 LOGOUT")
		return r, nil
	}
	end := newest
	if newest-last > uidWindow {
		end = last + uidWindow
	}
	listed, err := c.fetch(fmt.Sprintf("%d:%d", last+1, end), "UID RFC822.SIZE")
	if err != nil {
		return r, err
	}
	var uids []uint32
	for uid := range listed {
		if uid > last && uid <= end {
			uids = append(uids, uid)
		}
	}
	slices.Sort(uids)
	b := &batch{username: s.Username}
	prefix := fmt.Sprintf("imap:%.16s:%.16s:%d:", r.Scope.AccountFingerprint, hash(s.Folder), validity)
	for i, uid := range uids {
		if err := c.read(b, prefix, uid, listed[uid]["RFC822.SIZE"]); err != nil {
			if i == 0 {
				return r, err
			}
			end = uids[i-1] // what came before it is good
			break
		}
		if b.full() {
			end = uid
			break
		}
	}
	r.Mail, r.Checkpoint, r.More = b.mail, strconv.FormatUint(uint64(end), 10), end < newest
	c.end("u0 LOGOUT")
	return r, nil
}

// read fetches one message. PEEK leaves it unseen.
func (c *imapClient) read(b *batch, prefix string, uid uint32, size string) error {
	set := strconv.FormatUint(uint64(uid), 10)
	bytes, err := strconv.ParseInt(size, 10, 64)
	if err != nil || bytes < 0 {
		return errReply
	}
	key, item := "BODY[]", fmt.Sprintf("BODY.PEEK[]<0.%d>", maxRaw+1)
	if bytes > maxRaw {
		key, item = "BODY[HEADER]", fmt.Sprintf("BODY.PEEK[HEADER]<0.%d>", maxHeader)
	}
	got, err := c.fetch(set, "UID "+item)
	if err != nil {
		return err
	}
	m, ok := got[uid]
	if !ok {
		return nil // it was removed meanwhile
	}
	raw, ok := m[key]
	if !ok {
		return errReply
	}
	b.add(prefix+set, []byte(raw), bytes, bytes <= maxRaw && len(raw) <= maxRaw)
	return nil
}
