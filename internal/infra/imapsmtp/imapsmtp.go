// SPDX-License-Identifier: Apache-2.0

// Package imapsmtp is the adapter for a Fort's own mail server, or an account at any
// other: it sends over SMTP and reads over IMAP or POP3, always with verified TLS.
package imapsmtp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/netip"
	"net/textproto"
	"strings"
	"time"
	"unicode"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailmime"
)

// Config is which private networks servers may be in. The rest is for tests: the
// zero value uses the DNS, the network and the authorities of the system.
type Config struct {
	PrivateNetworks []netip.Prefix
	Lookup          func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial gets an address and never a name.
	Dial  func(ctx context.Context, address string) (net.Conn, error)
	Roots *x509.CertPool
	Now   func() time.Time
}

// Adapter implements the ports. It has no DomainVerifier: a login proves neither
// that mail for a domain comes here nor that the account may send for it.
type Adapter struct {
	dialer dialer
	now    func() time.Time
}

var (
	_ domain.Submitter   = (*Adapter)(nil)
	_ domain.InboxReader = (*Adapter)(nil)
)

// New returns an Adapter.
func New(c Config) *Adapter {
	if c.Lookup == nil {
		c.Lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if c.Dial == nil {
		c.Dial = func(ctx context.Context, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", address)
		}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return &Adapter{dialer{c.PrivateNetworks, c.Lookup, c.Dial, c.Roots}, c.Now}
}

// Adapter implements domain.EmailProvider.
func (*Adapter) Adapter() domain.AdapterKind { return domain.AdapterIMAPSMTP }

// ---- The secret

// server is a section of the secret.
type server struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	TLSMode  string `json:"tls_mode"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// The modes. There is none without TLS.
const (
	tlsImplicit = "implicit"
	tlsStart    = "starttls"
)

type imapServer struct {
	server
	Folder string `json:"folder"`
}

// profile is the secret of a connection.
type profile struct {
	SMTP *server     `json:"smtp"`
	IMAP *imapServer `json:"imap"`
	POP3 *server     `json:"pop3"`
}

// errProfile has nothing of the secret, and neither has what wraps it.
var errProfile = errors.New("the secret must be JSON with smtp and/or one of imap and pop3, each with host, port, tls_mode (implicit or starttls), username and password")

func (s *server) valid() bool {
	s.Host = strings.ToLower(strings.TrimSuffix(s.Host, "."))
	bad := func(r rune) bool { return unicode.IsControl(r) }
	return s.Host != "" && !strings.ContainsFunc(s.Host, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune("/%@[]", r) }) &&
		s.Port > 0 && s.Port < 1<<16 && (s.TLSMode == tlsImplicit || s.TLSMode == tlsStart) &&
		s.Username != "" && s.Password != "" && !strings.ContainsFunc(s.Username+s.Password, bad)
}

func readProfile(secret domain.Secret) (p profile, err error) {
	d := json.NewDecoder(strings.NewReader(secret.Reveal()))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF {
		return profile{}, errProfile
	}
	if p.SMTP == nil && p.IMAP == nil && p.POP3 == nil || p.IMAP != nil && p.POP3 != nil {
		return profile{}, errProfile
	}
	for _, s := range []*server{p.SMTP, p.POP3} {
		if s != nil && !s.valid() {
			return profile{}, errProfile
		}
	}
	if m := p.IMAP; m != nil {
		if m.Folder == "" || strings.EqualFold(m.Folder, "INBOX") {
			m.Folder = "INBOX"
		}
		if !m.valid() || len(m.Folder) > 500 || strings.ContainsFunc(m.Folder, unicode.IsControl) {
			return profile{}, errProfile
		}
	}
	return p, nil
}

// fingerprint tells accounts apart. The password isn't in it, so that a new one
// changes nothing.
func (s server) fingerprint(protocol string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\n%s\n%d\n%s", protocol, s.Host, s.Port, s.Username))
	return hex.EncodeToString(sum[:])
}

// ---- Reading

const (
	// maxRaw is the largest message that is read; of a larger one only the header is.
	maxRaw    = 40 << 20
	maxHeader = 256 << 10
	// A batch ends after so many messages, or bytes.
	maxBatch      = 20
	maxBatchBytes = 16 << 20
	// pullBudget is what a server may send for one batch.
	pullBudget = 128 << 20
	maxClaimed = 100
)

var errNoPull = errors.New("the secret has no imap or pop3 section to read mail with")

// Pull implements domain.CheckpointPuller.
func (a *Adapter) Pull(ctx context.Context, account domain.Account, saved func(domain.PullScope) (string, bool, error)) (domain.PullResult, error) {
	p, err := readProfile(account.Credential)
	switch {
	case err != nil:
		return domain.PullResult{}, err
	case p.IMAP != nil:
		return a.pullIMAP(ctx, *p.IMAP, saved)
	case p.POP3 != nil:
		return a.pullPOP3(ctx, *p.POP3, saved)
	}
	return domain.PullResult{}, errNoPull
}

// Inbox implements domain.InboxReader.
func (*Adapter) Inbox(credential domain.Secret) (domain.InboxSource, error) {
	p, err := readProfile(credential)
	switch {
	case err != nil:
		return domain.InboxSource{}, err
	case p.IMAP != nil:
		return p.IMAP.inbox(domain.InboxIMAP, p.IMAP.Folder), nil
	case p.POP3 != nil:
		return p.POP3.inbox(domain.InboxPOP3, ""), nil
	}
	return domain.InboxSource{}, fmt.Errorf("%w: %w", domain.ErrUnsupported, errNoPull)
}

func (s server) inbox(protocol domain.InboxProtocol, folder string) domain.InboxSource {
	return domain.InboxSource{Protocol: protocol, Host: s.Host, Port: s.Port, Username: s.Username, Folder: folder,
		AccountFingerprint: s.fingerprint(strings.ToLower(string(protocol)))}
}

// batch collects messages up to the limits.
type batch struct {
	username string
	mail     []domain.InboundMessage
	bytes    int
}

func (b *batch) full() bool { return len(b.mail) >= maxBatch || b.bytes >= maxBatchBytes }

// add takes a message. raw is only its start when whole is false. Who the envelope
// was for isn't known, so everybody that it may have been for is only claimed.
func (b *batch) add(id string, raw []byte, size int64, whole bool) {
	b.bytes += len(raw)
	bare := domain.InboundMessage{ProviderMessageID: id, Provenance: domain.AmbiguousUnproven, SizeBytes: max(size, int64(len(raw))),
		Claimed: append([]string{b.username}, claimed(raw)...)}
	m := bare
	if !whole || mailmime.Parse(raw, &m) != nil {
		bare.Unreadable = true
		m = bare
	}
	b.mail = append(b.mail, m)
}

// claimed finds the addresses that the header names. Servers note the recipient in
// some of these fields, but anyone can write them.
func claimed(raw []byte) (out []string) {
	head := raw[:min(len(raw), maxHeader)]
	if end := bytes.Index(head, []byte("\r\n\r\n")); end >= 0 {
		head = head[:end+2]
	} else if end := bytes.Index(head, []byte("\n\n")); end >= 0 {
		head = head[:end+1]
	} else {
		head = head[:bytes.LastIndexByte(head, '\n')+1]
	}
	msg, err := mail.ReadMessage(io.MultiReader(bytes.NewReader(head), strings.NewReader("\r\n")))
	if err != nil {
		return nil
	}
	for _, name := range []string{"Delivered-To", "X-Original-To", "Envelope-To", "X-Envelope-To", "To", "Cc", "Bcc", "Resent-To"} {
		for _, line := range msg.Header[textproto.CanonicalMIMEHeaderKey(name)] {
			list, err := mail.ParseAddressList(line)
			if err != nil {
				continue
			}
			for _, a := range list {
				if len(out) == maxClaimed {
					return out
				}
				out = append(out, a.Address)
			}
		}
	}
	return out
}
