// SPDX-License-Identifier: Apache-2.0

package imapsmtp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// maxUIDL is how many messages an account may have, and how many are remembered.
const maxUIDL = 50_000

var (
	errNoUIDL = errors.New("the POP3 server has no usable UIDL, so new mail can't be told from old")
	errMany   = fmt.Errorf("the POP3 account has more than %d messages", maxUIDL)
)

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// popClient knows the part of POP3 (RFC 1939, 2449 and 2595) that reading needs. It
// has no command that removes anything.
type popClient struct{ *session }

// command returns what follows +OK. A refusal is errNo.
func (c popClient) command(command string) (string, error) {
	if command != "" {
		if err := c.send(command); err != nil {
			return "", err
		}
	}
	line, err := c.line()
	if err != nil {
		return "", err
	}
	status, rest, _ := strings.Cut(line, " ")
	switch status {
	case "+OK":
		return rest, nil
	case "-ERR":
		return "", errNo
	}
	return "", errReply
}

// lines reads the lines of a longer reply, up to the final dot.
func (c popClient) lines(command string, each func(string) error) error {
	if _, err := c.command(command); err != nil {
		return err
	}
	for {
		line, err := c.line()
		if err != nil {
			return err
		}
		if line == "." {
			return nil
		}
		if err := each(strings.TrimPrefix(line, ".")); err != nil {
			return err
		}
	}
}

func (a *Adapter) signInPOP3(ctx context.Context, s server) (c popClient, err error) {
	open, err := a.dialer.open(ctx, s)
	if err != nil {
		return c, err
	}
	c = popClient{open}
	defer func() {
		if err != nil {
			_ = open.under.Close()
		}
	}()
	if _, err := c.command(""); err != nil {
		return c, errReply
	}
	if s.TLSMode == tlsStart {
		offered := false
		err := c.lines("CAPA", func(line string) error {
			offered = offered || strings.EqualFold(strings.TrimSpace(line), "STLS")
			return nil
		})
		if err != nil && !errors.Is(err, errNo) {
			return c, err
		}
		if !offered {
			return c, errStartTLS
		}
		if _, err := c.command("STLS"); err != nil {
			return c, errStartTLS
		}
		if err := c.upgrade(ctx, &a.dialer, s); err != nil {
			return c, err
		}
	}
	for _, line := range []string{"USER " + s.Username, "PASS " + s.Password} {
		if _, err := c.command(line); errors.Is(err, errNo) {
			return c, errLogin
		} else if err != nil {
			return c, err
		}
	}
	return c, nil
}

// numbered lists what the server says of each message, by its number.
func (c popClient) numbered(command string, each func(n int, value string) error) error {
	count := 0
	return c.lines(command, func(line string) error {
		number, value, _ := strings.Cut(line, " ")
		n, err := strconv.Atoi(number)
		value, _, _ = strings.Cut(strings.TrimSpace(value), " ")
		if err != nil || n < 1 || value == "" {
			return errReply
		}
		if count++; count > maxUIDL {
			return errMany
		}
		return each(n, value)
	})
}

// short is what is kept of a UIDL.
func short(uidl string) string {
	sum := sha256.Sum256([]byte(uidl))
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

// pullPOP3 reads the messages with a new UIDL. The position is every UIDL that was
// there before, also of messages that are gone: a list that is short only for a
// while would otherwise bring in old mail.
func (a *Adapter) pullPOP3(ctx context.Context, s server, saved func(domain.PullScope) (string, bool, error)) (r domain.PullResult, err error) {
	c, err := a.signInPOP3(ctx, s)
	if err != nil {
		return r, err
	}
	defer c.under.Close() //nolint:errcheck // nothing is lost
	type message struct {
		n  int
		id string
	}
	var there []message
	listed := map[string]bool{}
	err = c.numbered("UIDL", func(n int, uidl string) error {
		id := short(uidl)
		if !listed[id] { // copies of one message may share it
			there = append(there, message{n, id})
		}
		listed[id] = true
		return nil
	})
	if errors.Is(err, errNo) {
		return r, errNoUIDL
	} else if err != nil {
		return r, err
	}
	r.Scope = domain.PullScope{AccountFingerprint: s.fingerprint("pop3"), Protocol: "pop3"}
	before, found, err := saved(r.Scope)
	if err != nil {
		return r, err
	}
	known := strings.Fields(before)
	if !found {
		for _, m := range there {
			known = append(known, m.id)
		}
		r.Checkpoint = strings.Join(known, " ")
		c.end("QUIT")
		return r, nil
	}
	seen := map[string]bool{}
	for _, id := range known {
		seen[id] = true
	}
	var fresh []message
	for _, m := range there {
		if !seen[m.id] {
			fresh = append(fresh, m)
		}
	}
	sizes := map[int]int64{}
	if len(fresh) > 0 {
		if err := c.numbered("LIST", func(n int, value string) error {
			size, err := strconv.ParseInt(value, 10, 64)
			if err != nil || size < 0 {
				return errReply
			}
			sizes[n] = size
			return nil
		}); err != nil {
			return r, err
		}
	}
	b := &batch{username: s.Username}
	for i, m := range fresh {
		stop, err := c.read(b, fmt.Sprintf("pop3:%.16s:%s", r.Scope.AccountFingerprint, m.id), m.n, sizes[m.n])
		if errors.Is(err, errNo) {
			continue // it holds up no other message, and is asked for again next time
		} else if err != nil && len(b.mail) == 0 {
			return r, err
		} else if err != nil {
			r.More = true
			break // what came before it is good
		}
		known = append(known, m.id)
		if stop || b.full() {
			r.More = i+1 < len(fresh)
			break
		}
	}
	r.Mail, r.Checkpoint = b.mail, strings.Join(forget(known, listed), " ")
	c.end("QUIT")
	return r, nil
}

// forget drops the oldest that are gone once there are too many.
func forget(known []string, listed map[string]bool) []string {
	extra := len(known) - maxUIDL
	if extra <= 0 {
		return known
	}
	out := known[:0:0]
	for _, id := range known {
		if extra > 0 && !listed[id] {
			extra--
			continue
		}
		out = append(out, id)
	}
	return out
}

// read fetches one message. After stop the connection is of no more use.
func (c popClient) read(b *batch, id string, n int, size int64) (stop bool, err error) {
	var raw bytes.Buffer
	most, command := maxRaw, fmt.Sprintf("RETR %d", n)
	if size > maxRaw {
		most, command = maxHeader, fmt.Sprintf("TOP %d 0", n)
	}
	err = c.lines(command, func(line string) error {
		if raw.Len()+len(line)+2 > most {
			return errTooMuch
		}
		raw.WriteString(line + "\r\n") // never fails
		return nil
	})
	if size > maxRaw && errors.Is(err, errNo) {
		err = nil // TOP is optional
	}
	stop = errors.Is(err, errTooMuch)
	if err != nil && !stop {
		return stop, err
	}
	b.add(id, raw.Bytes(), size, size <= maxRaw && !stop)
	return stop, nil
}
