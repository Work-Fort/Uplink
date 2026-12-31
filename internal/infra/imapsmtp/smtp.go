// SPDX-License-Identifier: Apache-2.0

package imapsmtp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailmime"
)

const (
	// maxFiles keeps a message below the 25 to 40 MB that servers usually take, which
	// are after Base64.
	maxFiles = 28 << 20
	// smtpBudget is far more than the replies to one message.
	smtpBudget = 1 << 20
	// tryAgain is when a server that didn't take a message is asked again.
	tryAgain = time.Minute
)

var (
	key       = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	errNoAuth = errors.New("the mail server offers no sign-in that Uplink knows")
	// errUnknown says that the server may have the message.
	errUnknown = errors.New("the mail server didn't say whether it took the message")
)

// IdempotencyWindow implements domain.Submitter. SMTP has no idempotency keys, so
// nothing that the server may have is ever sent again.
func (*Adapter) IdempotencyWindow() time.Duration { return 0 }

// code is the server's reply in an error, or 0 when there was none.
func code(err error) int {
	var p *textproto.Error
	if errors.As(err, &p) {
		return p.Code
	}
	return 0
}

// notSent says of an error from before the server had anything whether to try again.
// The cause can quote the server, so it isn't passed on.
func (a *Adapter) notSent(err error) error {
	if errors.Is(err, domain.ErrRejected) || code(err) >= 500 {
		return domain.ErrRejected
	}
	return &domain.ThrottledError{Until: a.now().Add(tryAgain)}
}

// Submit implements domain.Submitter.
func (a *Adapter) Submit(ctx context.Context, account domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error) {
	var none domain.SubmitResult
	p, err := readProfile(account.Credential)
	if err != nil || p.SMTP == nil {
		return none, fmt.Errorf("%w: the connection has no usable SMTP settings", domain.ErrRejected)
	}
	from, name, err := domain.NormalizeAddress("from", m.Content.From.Address)
	if err != nil || !key.MatchString(m.IdempotencyKey) || len(m.Recipients) == 0 {
		return none, domain.ErrRejected
	}
	// A later try for those who weren't taken is the same message, with the same ID.
	id := "<" + m.IdempotencyKey + "@" + name + ">"
	raw, err := mailmime.Compose(ctx, m, mailmime.Outgoing{Now: a.now(), MaxFiles: maxFiles, MessageID: id})
	if err != nil {
		return none, a.notSent(err)
	}
	c, under, err := a.signInSMTP(ctx, *p.SMTP)
	if err != nil {
		return none, a.notSent(err)
	}
	defer under.Close() //nolint:errcheck // the replies said all
	if err := c.Mail(from); err != nil {
		return none, a.notSent(err)
	}
	result := domain.SubmitResult{ProviderMessageID: id, Recipients: map[string]domain.RecipientState{}}
	for _, r := range m.Recipients {
		err := c.Rcpt(r.Address)
		switch n := code(err); {
		case err == nil:
		case n == 0 || n == 421: // the connection is over
			return none, a.notSent(err)
		case n >= 500:
			result.Recipients[r.Address] = domain.RecipientFailed
		default:
			result.NotTaken = append(result.NotTaken, r.Address)
		}
	}
	if refused := len(result.Recipients); refused+len(result.NotTaken) == len(m.Recipients) {
		_ = c.Reset() // nothing was sent, whatever it answers
		if refused == len(m.Recipients) {
			return none, domain.ErrRejected
		}
		return none, a.notSent(nil)
	}
	if err := a.data(c, raw); err != nil {
		return none, err
	}
	under.wait = ioTimeout / 15
	_ = c.Quit() // the server has the message already
	return result, nil
}

// VerifyDomain implements domain.DomainVerifier. Outbound it signs in to the SMTP
// server and sends nothing: what the account may send is up to that server. Inbound
// there is nothing to check, as a login doesn't prove that mail for a domain comes here.
func (a *Adapter) VerifyDomain(ctx context.Context, account domain.Account, _ string, dir domain.Direction) (domain.DomainCheck, error) {
	if dir != domain.Outbound {
		return domain.DomainCheck{}, domain.ErrUnsupported
	}
	failed := domain.DomainCheck{Status: domain.StatusFailed}
	p, err := readProfile(account.Credential)
	if err != nil || p.SMTP == nil {
		return failed, nil //nolint:nilerr // settings that can't be used are the answer
	}
	c, under, err := a.signInSMTP(ctx, *p.SMTP)
	if err != nil {
		return failed, nil //nolint:nilerr // so is a server that doesn't let Uplink in
	}
	defer under.Close() //nolint:errcheck // the sign-in said all
	under.wait = ioTimeout / 15
	_ = c.Quit()
	return domain.DomainCheck{Status: domain.StatusVerified}, nil
}

// data sends the message itself. From here on only a clear refusal means that the
// server doesn't have it: after anything else it may.
func (a *Adapter) data(c *smtp.Client, raw []byte) error {
	w, err := c.Data()
	if err == nil {
		if _, err := w.Write(raw); err != nil {
			return errUnknown
		}
		err = w.Close()
	}
	switch n := code(err); {
	case err == nil:
		return nil
	case n >= 400 && n < 600 && n != 421:
		return a.notSent(err)
	}
	return errUnknown
}

// signInSMTP sends the credential, which only ever goes over TLS.
func (a *Adapter) signInSMTP(ctx context.Context, s server) (c *smtp.Client, under *conn, err error) {
	open, err := a.dialer.connect(ctx, s, smtpBudget)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			_ = open.Close()
		}
	}()
	var wire net.Conn = open
	if s.TLSMode == tlsImplicit {
		if wire, err = a.dialer.secure(ctx, open, s); err != nil {
			return nil, nil, err
		}
	}
	if c, err = smtp.NewClient(wire, s.Host); err != nil {
		return nil, nil, err
	}
	if s.TLSMode == tlsStart {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return nil, nil, errStartTLS
		}
		if c.StartTLS(a.dialer.tls(s)) != nil {
			return nil, nil, errTLS // whatever the server said, it may be somebody else
		}
	}
	if state, ok := c.TLSConnectionState(); !ok || !state.HandshakeComplete {
		return nil, nil, errTLS
	}
	_, offered := c.Extension("AUTH")
	var auth smtp.Auth
	switch methods := strings.Fields(strings.ToUpper(offered)); {
	case slices.Contains(methods, "PLAIN"):
		auth = smtp.PlainAuth("", s.Username, s.Password, s.Host)
	case slices.Contains(methods, "LOGIN"):
		auth = &loginAuth{answers: []string{s.Username, s.Password}}
	default:
		return nil, nil, errNoAuth
	}
	if err := c.Auth(auth); err != nil {
		return nil, nil, err
	}
	return c, open, nil
}

// loginAuth is the LOGIN mechanism, which some servers have alone.
type loginAuth struct{ answers []string }

func (*loginAuth) Start(info *smtp.ServerInfo) (string, []byte, error) {
	if !info.TLS {
		return "", nil, errTLS
	}
	return "LOGIN", nil, nil
}

func (l *loginAuth) Next(_ []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if len(l.answers) == 0 {
		return nil, errReply
	}
	next := l.answers[0]
	l.answers = l.answers[1:]
	return []byte(next), nil
}
