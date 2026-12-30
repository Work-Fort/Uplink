// SPDX-License-Identifier: Apache-2.0

package imapsmtp

import (
	"bufio"
	"context"
	"errors"
	"net"
)

// maxLine bounds a line of a reply.
const maxLine = 64 << 10

var (
	errReply    = errors.New("the mail server broke off or sent an unexpected reply")
	errStartTLS = errors.New("the mail server doesn't offer STARTTLS, so nobody signed in")
	errLogin    = errors.New("the mail server refused the sign-in")
	errFolder   = errors.New("the mail server didn't open the folder for reading")
)

// session is a connection whose protocol has lines.
type session struct {
	under *conn
	net.Conn
	r *bufio.Reader
}

// open connects, with TLS at once if that is the mode.
func (d *dialer) open(ctx context.Context, s server) (*session, error) {
	c, err := d.connect(ctx, s, pullBudget)
	if err != nil {
		return nil, err
	}
	out := &session{under: c, Conn: c}
	if s.TLSMode == tlsImplicit {
		if out.Conn, err = d.secure(ctx, c, s); err != nil {
			_ = c.Close()
			return nil, err
		}
	}
	out.r = bufio.NewReaderSize(out.Conn, maxLine)
	return out, nil
}

// upgrade starts TLS after the server agreed to. Whatever came before it in the
// clear can be anyone's, so there must be nothing left of it.
func (s *session) upgrade(ctx context.Context, d *dialer, to server) error {
	if s.r.Buffered() > 0 {
		return errTLS
	}
	c, err := d.secure(ctx, s.Conn, to)
	if err != nil {
		return err
	}
	s.Conn, s.r = c, bufio.NewReaderSize(c, maxLine)
	return nil
}

// end says goodbye, without waiting long for an answer.
func (s *session) end(goodbye string) {
	s.under.wait = ioTimeout / 15
	if s.send(goodbye) == nil {
		_, _ = s.line()
	}
}

func (s *session) send(line string) error {
	if _, err := s.Write([]byte(line + "\r\n")); err != nil {
		return errReply
	}
	return nil
}

// line reads a line, without its end.
func (s *session) line() (string, error) {
	b, err := s.r.ReadSlice('\n')
	if err != nil {
		return "", errReply
	}
	b = b[:len(b)-1]
	if n := len(b); n > 0 && b[n-1] == '\r' {
		b = b[:n-1]
	}
	return string(b), nil
}
