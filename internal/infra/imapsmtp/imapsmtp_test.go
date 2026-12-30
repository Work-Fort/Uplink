// SPDX-License-Identifier: Apache-2.0

package imapsmtp_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/imapsmtp"
	"github.com/Work-Fort/Uplink/internal/infra/mailservertest"
)

type obj = map[string]any

func adapter(n *mailservertest.Net, private ...string) *imapsmtp.Adapter {
	c := imapsmtp.Config{Lookup: n.Lookup, Dial: n.Dial, Roots: n.Roots}
	for _, p := range private {
		c.PrivateNetworks = append(c.PrivateNetworks, netip.MustParsePrefix(p))
	}
	return imapsmtp.New(c)
}

func account(sections obj) domain.Account {
	return domain.Account{ConnectionID: "con_1", Credential: domain.NewSecret(mailservertest.Secret(sections))}
}

func raw(to, text string) string {
	return "From: Kim <kim@example.org>\r\nTo: " + to + "\r\nSubject: Plans\r\nMessage-ID: <1@example.org>\r\n\r\n" + text + "\r\n"
}

// at returns a stored position.
func at(checkpoint string) func(domain.PullScope) (string, bool, error) {
	return func(domain.PullScope) (string, bool, error) { return checkpoint, true, nil }
}

func nowhere(domain.PullScope) (string, bool, error) { return "", false, nil }

func pull(t *testing.T, a *imapsmtp.Adapter, sections obj, saved func(domain.PullScope) (string, bool, error)) domain.PullResult {
	t.Helper()
	r, err := a.Pull(t.Context(), account(sections), saved)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// ---- Where to connect

func TestOnlyPermittedAddresses(t *testing.T) {
	n := mailservertest.New(t)
	n.IMAP("993", &mailservertest.IMAP{Options: mailservertest.Options{Implicit: true}})
	for name, c := range map[string]struct {
		ips     []string
		private []string
		dialed  string // "" for not at all
	}{
		"public":              {ips: []string{mailservertest.IP}, dialed: mailservertest.IP + ":993"},
		"mapped":              {ips: []string{"::ffff:" + mailservertest.IP}, dialed: mailservertest.IP + ":993"},
		"loopback":            {ips: []string{"127.0.0.1"}},
		"metadata":            {ips: []string{"169.254.169.254"}},
		"mapped metadata":     {ips: []string{"::ffff:169.254.169.254"}},
		"mapped loopback":     {ips: []string{"::ffff:127.0.0.1"}},
		"private":             {ips: []string{"10.1.2.3"}},
		"another network":     {ips: []string{"10.1.2.3"}, private: []string{"10.2.0.0/16"}},
		"allowed":             {ips: []string{"10.1.2.3"}, private: []string{"10.1.0.0/16"}, dialed: "10.1.2.3:993"},
		"allowed, metadata":   {ips: []string{"169.254.169.254"}, private: []string{"10.0.0.0/8", "169.254.0.0/16"}},
		"allowed, loopback":   {ips: []string{"127.0.0.1"}, private: []string{"10.0.0.0/8", "127.0.0.0/8"}},
		"allowed, link-local": {ips: []string{"fe80::1"}, private: []string{"fc00::/7", "fe80::/10"}},
		"mixed":               {ips: []string{mailservertest.IP, "10.1.2.3"}},
		"mixed, bad first":    {ips: []string{"127.0.0.1", mailservertest.IP}, private: []string{"10.0.0.0/8"}},
	} {
		n.Name(mailservertest.Host, c.ips...)
		_, before, _ := n.Seen()
		_, err := adapter(n, c.private...).Pull(t.Context(), account(obj{"imap": mailservertest.Section(993, "implicit")}), nowhere)
		_, after, _ := n.Seen()
		if got := strings.Join(after[len(before):], " "); got != c.dialed {
			t.Errorf("%s: dialed %q, %v", name, got, err)
		}
		if c.dialed == "" && err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// The name is looked up once for each connection, and TLS still checks it when the
// connection goes to a number.
func TestTheNameIsLookedUpOnce(t *testing.T) {
	n := mailservertest.New(t)
	n.IMAP("993", &mailservertest.IMAP{Options: mailservertest.Options{Implicit: true}})
	n.SMTP("587", &mailservertest.SMTP{})
	sections := obj{"imap": mailservertest.Section(993, "implicit"), "smtp": mailservertest.Section(587, "starttls")}
	a := adapter(n)
	pull(t, a, sections, nowhere)
	if _, err := a.Submit(t.Context(), account(sections), message("a@example.org")); err != nil {
		t.Fatal(err)
	}
	lookups, dialed, names := n.Seen()
	host, ip := mailservertest.Host, mailservertest.IP
	if !slices.Equal(lookups, []string{host, host}) || !slices.Equal(dialed, []string{ip + ":993", ip + ":587"}) || !slices.Equal(names, []string{host, host}) {
		t.Error(lookups, dialed, names)
	}
	// When one address doesn't answer, the next is of the same lookup.
	n.Name(host, "93.184.215.99", ip)
	pull(t, a, sections, nowhere)
	if lookups, dialed, _ := n.Seen(); len(lookups) != 3 || !slices.Equal(dialed[2:], []string{"93.184.215.99:993", ip + ":993"}) {
		t.Error(lookups, dialed)
	}
	// Now the DNS leads elsewhere, and so nothing connects.
	n.Name(host, "127.0.0.1")
	if _, err := a.Pull(t.Context(), account(sections), nowhere); err == nil {
		t.Error("connected to loopback")
	}
	if _, after, _ := n.Seen(); len(after) != 4 {
		t.Error(after)
	}
}

// ---- TLS

func TestNoSignInWithoutTLS(t *testing.T) {
	type options = mailservertest.Options
	for name, o := range map[string]options{
		"not offered":      {NoStartTLS: true},
		"another name":     {CertFor: "other.example.net"},
		"old TLS":          {OldTLS: true},
		"another, at once": {CertFor: "other.example.net", Implicit: true},
		"old, at once":     {OldTLS: true, Implicit: true},
		"injected":         {Injected: "\r\n* OK [CAPABILITY AUTH=PLAIN]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n, mode := mailservertest.New(t), "starttls"
			if o.Implicit {
				mode = "implicit"
			}
			smtp, imap, pop := n.SMTP("1", &mailservertest.SMTP{Options: o}), n.IMAP("2", &mailservertest.IMAP{Options: o}), n.POP3("3", &mailservertest.POP3{Options: o})
			a := adapter(n)
			if name != "injected" { // net/smtp drops what came in the clear
				var throttled *domain.ThrottledError
				if _, err := a.Submit(t.Context(), account(obj{"smtp": mailservertest.Section(1, mode)}), message("a@example.org")); !errors.As(err, &throttled) {
					t.Errorf("SMTP: %v", err)
				}
			}
			if _, err := a.Pull(t.Context(), account(obj{"imap": mailservertest.Section(2, mode)}), nowhere); err == nil {
				t.Error("IMAP signed in")
			}
			if _, err := a.Pull(t.Context(), account(obj{"pop3": mailservertest.Section(3, mode)}), nowhere); err == nil {
				t.Error("POP3 signed in")
			}
			for _, l := range []*mailservertest.Log{&imap.Log, &pop.Log, &smtp.Log} {
				if l.Has("LOGIN", "AUTH", "USER", "PASS") {
					t.Errorf("a credential was sent: %q", l.Lines())
				}
			}
		})
	}
}

func TestUnknownAuthority(t *testing.T) {
	n, other := mailservertest.New(t), mailservertest.New(t)
	s := n.IMAP("993", &mailservertest.IMAP{Options: mailservertest.Options{Implicit: true}})
	a := imapsmtp.New(imapsmtp.Config{Lookup: n.Lookup, Dial: n.Dial, Roots: other.Roots})
	if _, err := a.Pull(t.Context(), account(obj{"imap": mailservertest.Section(993, "implicit")}), nowhere); err == nil || len(s.Lines()) != 0 {
		t.Error(err, s.Lines())
	}
}

// ---- IMAP

func TestIMAP(t *testing.T) {
	for _, plain := range []bool{false, true} {
		n := mailservertest.New(t)
		s := n.IMAP("143", &mailservertest.IMAP{Plain: plain, Sizes: map[int]int{4: 50 << 20}})
		sections := obj{"imap": mailservertest.Section(143, "starttls")}
		a := adapter(n)
		s.Add(raw("team@example.com", "old"))
		first := pull(t, a, sections, nowhere)
		if len(first.Mail) != 0 || first.Checkpoint != "1" || first.More || first.Scope.Epoch != "1" || first.Scope.Folder != "INBOX" || first.Scope.Protocol != "imap" {
			t.Fatalf("%+v", first)
		}
		s.Add("Delivered-To: books@example.com\r\n"+raw("team@example.com", "new (with {3}\r\n\"parts"), "broken", raw("team@example.com", "huge"))
		r := pull(t, a, sections, at(first.Checkpoint))
		if len(r.Mail) != 3 || r.Checkpoint != "4" || r.More || r.Scope != first.Scope {
			t.Fatalf("%+v", r)
		}
		m := r.Mail[0]
		if m.Provenance != domain.AmbiguousUnproven || m.EnvelopeRecipients != nil || m.Unreadable || m.Content.BodyText != "new (with {3}\r\n\"parts\r\n" ||
			!slices.Equal(m.Claimed, []string{mailservertest.User, "books@example.com", "team@example.com"}) {
			t.Errorf("%+v", m)
		}
		if m := r.Mail[1]; !m.Unreadable || m.Provenance != domain.AmbiguousUnproven {
			t.Errorf("%+v", m)
		}
		if m := r.Mail[2]; !m.Unreadable || m.SizeBytes != 50<<20 || !slices.Contains(m.Claimed, "team@example.com") || m.Content.Subject != "" {
			t.Errorf("%+v", m)
		}
		if again := pull(t, a, sections, at(r.Checkpoint)); len(again.Mail) != 0 || again.Checkpoint != "4" {
			t.Errorf("%+v", again)
		}
		if again := pull(t, a, sections, at(first.Checkpoint)); again.Mail[0].ProviderMessageID != m.ProviderMessageID {
			t.Error("a message has two IDs")
		}
		s.Reset(2)
		s.Add(raw("team@example.com", "epoch"))
		if next := pull(t, a, sections, nowhere); next.Scope.Epoch != "2" || len(next.Mail) != 0 || next.Checkpoint != "1" {
			t.Errorf("%+v", next)
		}
		readOnly(t, &s.Log)
	}
}

// readOnly makes sure that nothing was asked that changes an account.
func readOnly(t *testing.T, l *mailservertest.Log) {
	t.Helper()
	if len(l.Lines()) == 0 || l.Has("DELE", "EXPUNGE", `\Deleted`, "STORE", "SELECT", "CLOSE", " BODY[", "(BODY[", "MOVE", "RSET") {
		t.Errorf("%q", l.Lines())
	}
}

func TestIMAPBatches(t *testing.T) {
	n := mailservertest.New(t)
	s := n.IMAP("993", &mailservertest.IMAP{Options: mailservertest.Options{Implicit: true}})
	for i := range 45 {
		s.Add(raw("team@example.com", fmt.Sprint(i)))
	}
	sections, a := obj{"imap": mailservertest.Section(993, "implicit")}, adapter(n)
	checkpoint, got := "0", []string{}
	for _, want := range []int{20, 20, 5} {
		r := pull(t, a, sections, at(checkpoint))
		if len(r.Mail) != want || r.More != (want == 20) {
			t.Fatal(len(r.Mail), r.More)
		}
		for _, m := range r.Mail {
			got = append(got, strings.TrimSpace(m.Content.BodyText))
		}
		checkpoint = r.Checkpoint
	}
	if checkpoint != "45" || got[0] != "0" || got[44] != "44" {
		t.Error(checkpoint, got)
	}
}

func TestWrongPassword(t *testing.T) {
	n := mailservertest.New(t)
	n.IMAP("993", &mailservertest.IMAP{Options: mailservertest.Options{Implicit: true}})
	n.POP3("995", &mailservertest.POP3{Options: mailservertest.Options{Implicit: true}})
	for protocol, port := range map[string]int{"imap": 993, "pop3": 995} {
		section := mailservertest.Section(port, "implicit")
		section["password"] = "hunter2"
		_, err := adapter(n).Pull(t.Context(), account(obj{protocol: section}), nowhere)
		if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "refused the sign-in") {
			t.Errorf("%s: %v", protocol, err)
		}
	}
	if _, err := adapter(n).Pull(t.Context(), account(obj{"smtp": mailservertest.Section(1, "implicit")}), nowhere); err == nil {
		t.Error("read mail over SMTP")
	}
}

// ---- POP3

func TestPOP3(t *testing.T) {
	n := mailservertest.New(t)
	s := n.POP3("110", &mailservertest.POP3{Sizes: map[string]int{"d": 50 << 20}})
	sections, a := obj{"pop3": mailservertest.Section(110, "starttls")}, adapter(n)
	old := mailservertest.Stored{UIDL: "a", Raw: raw("team@example.com", "old")}
	s.Set(old)
	first := pull(t, a, sections, nowhere)
	if len(first.Mail) != 0 || first.Checkpoint == "" || first.Scope.Protocol != "pop3" {
		t.Fatalf("%+v", first)
	}
	s.Set(old, mailservertest.Stored{UIDL: "b", Raw: raw("team@example.com", ".dots\r\n..more")}, mailservertest.Stored{UIDL: "c", Raw: "broken"},
		mailservertest.Stored{UIDL: "d", Raw: raw("team@example.com", "huge")})
	r := pull(t, a, sections, at(first.Checkpoint))
	if len(r.Mail) != 3 || r.More {
		t.Fatalf("%+v", r)
	}
	if m := r.Mail[0]; m.Provenance != domain.AmbiguousUnproven || m.Unreadable || m.Content.BodyText != ".dots\r\n..more\r\n" {
		t.Errorf("%+v", m)
	}
	if !r.Mail[1].Unreadable || !r.Mail[2].Unreadable || r.Mail[2].SizeBytes != 50<<20 || !slices.Contains(r.Mail[2].Claimed, "team@example.com") {
		t.Errorf("%+v", r.Mail[1:])
	}
	// A list that is empty for a while brings nothing back.
	s.Set()
	gone := pull(t, a, sections, at(r.Checkpoint))
	s.Set(old, mailservertest.Stored{UIDL: "b", Raw: raw("team@example.com", "again")})
	if back := pull(t, a, sections, at(gone.Checkpoint)); len(back.Mail) != 0 || back.Checkpoint != r.Checkpoint {
		t.Errorf("%+v", back)
	}
	readOnly(t, &s.Log)
}

func TestPOP3NeedsUIDL(t *testing.T) {
	n := mailservertest.New(t)
	s := n.POP3("995", &mailservertest.POP3{NoUIDL: true, Options: mailservertest.Options{Implicit: true}})
	s.Set(mailservertest.Stored{UIDL: "a", Raw: raw("team@example.com", "x")})
	asked := false
	_, err := adapter(n).Pull(t.Context(), account(obj{"pop3": mailservertest.Section(995, "implicit")}), func(domain.PullScope) (string, bool, error) {
		asked = true
		return "", true, nil
	})
	if err == nil || !strings.Contains(err.Error(), "UIDL") || asked || s.Has("RETR", "TOP") {
		t.Error(err, asked, s.Lines())
	}
}

// ---- SMTP

func message(to ...string) domain.OutgoingMessage {
	m := domain.OutgoingMessage{IdempotencyKey: "sub_1", Content: domain.MessageContent{From: domain.EmailAddress{Address: "team@example.com", DisplayName: "Team"},
		Subject: "Plans", BodyText: "Hello\n.\nBye"}}
	for _, a := range to {
		m.Content.To = append(m.Content.To, domain.EmailAddress{Address: a})
		m.Recipients = append(m.Recipients, domain.Recipient{Address: a, Header: domain.HeaderTo, State: domain.RecipientQueued})
	}
	return m
}

func hide(m domain.OutgoingMessage, address string) domain.OutgoingMessage {
	m.Recipients = append(m.Recipients, domain.Recipient{Address: address, Header: domain.HeaderBcc, State: domain.RecipientQueued})
	return m
}

type sender struct {
	*testing.T
	*mailservertest.SMTP
	a *imapsmtp.Adapter
}

func sending(t *testing.T, s *mailservertest.SMTP) *sender {
	n := mailservertest.New(t)
	return &sender{t, n.SMTP("587", s), adapter(n)}
}

func (s *sender) submit(m domain.OutgoingMessage) (domain.SubmitResult, error) {
	return s.a.Submit(s.Context(), account(obj{"smtp": mailservertest.Section(587, "starttls")}), m)
}

func TestSMTP(t *testing.T) {
	for _, auth := range []string{"PLAIN", "LOGIN"} {
		s := sending(t, &mailservertest.SMTP{Auth: auth})
		m := hide(message("a@example.org"), "hidden@example.org")
		file := domain.StoredObject{Filename: "plan.txt", MediaType: "text/plain", SizeBytes: 5}
		m.Content.Attachments = []domain.StoredObject{file}
		m.Open = func(context.Context, domain.StoredObject) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("plans")), nil
		}
		r, err := s.submit(m)
		taken := s.Taken()
		if err != nil || r.ProviderMessageID != "<sub_1@example.com>" || len(r.Recipients)+len(r.NotTaken) != 0 || len(taken) != 1 {
			t.Fatal(r, err, s.Lines())
		}
		got := taken[0]
		if !strings.HasPrefix(got.From, "MAIL FROM:<team@example.com>") || !slices.Equal(got.To, []string{"a@example.org", "hidden@example.org"}) ||
			strings.Contains(strings.ToLower(got.Data), "hidden") || strings.Contains(got.Data, "Bcc") || !strings.Contains(got.Data, "To: a@example.org\r\n") ||
			!strings.Contains(got.Data, "Message-ID: <sub_1@example.com>\r\n") || !strings.Contains(got.Data, "Hello\r\n.\r\nBye") {
			t.Errorf("%+v", got)
		}
	}
	if s := sending(t, &mailservertest.SMTP{}); s.a.IdempotencyWindow() != 0 {
		t.Error("SMTP has no idempotency keys")
	}
}

func TestOnlyHidden(t *testing.T) {
	s := sending(t, &mailservertest.SMTP{})
	if _, err := s.submit(hide(message(), "hidden@example.org")); err != nil {
		t.Fatal(err)
	}
	if data := s.Taken()[0].Data; !strings.Contains(data, "To: undisclosed-recipients:;\r\n") || strings.Contains(data, "hidden") {
		t.Error(data)
	}
}

func TestRecipientsOneByOne(t *testing.T) {
	rcpt := func(a string) string { return "RCPT TO:<" + a + "@example.org>" }
	s := sending(t, &mailservertest.SMTP{Replies: map[string]string{rcpt("bad"): "550 no such user", rcpt("later"): "451 greylisted"}})
	r, err := s.submit(message("a@example.org", "bad@example.org", "later@example.org"))
	if err != nil || len(r.Recipients) != 1 || r.Recipients["bad@example.org"] != domain.RecipientFailed || !slices.Equal(r.NotTaken, []string{"later@example.org"}) ||
		len(s.Taken()) != 1 || !slices.Equal(s.Taken()[0].To, []string{"a@example.org"}) {
		t.Error(r, err, s.Taken())
	}
}

func TestNotSent(t *testing.T) {
	for name, c := range map[string]struct {
		replies  map[string]string
		rejected bool
	}{
		"all refused":     {map[string]string{"RCPT": "550 no"}, true},
		"all later":       {map[string]string{"RCPT": "451 later"}, false},
		"some later":      {map[string]string{"RCPT TO:<a@example.org>": "451 later", "RCPT": "550 no"}, false},
		"closing":         {map[string]string{"RCPT": "421 bye"}, false},
		"gone":            {map[string]string{"RCPT": ""}, false},
		"sender refused":  {map[string]string{"MAIL": "553 not yours"}, true},
		"sender later":    {map[string]string{"MAIL": "452 full"}, false},
		"no sign-in":      {map[string]string{"AUTH": "535 no"}, true},
		"sign-in later":   {map[string]string{"AUTH": "454 later"}, false},
		"data refused":    {map[string]string{"DATA": "554 no"}, true},
		"content refused": {map[string]string{".": "554 spam"}, true},
		"content later":   {map[string]string{".": "451 later"}, false},
	} {
		s := sending(t, &mailservertest.SMTP{Replies: c.replies})
		_, err := s.submit(message("a@example.org", "b@example.org"))
		var throttled *domain.ThrottledError
		if errors.Is(err, domain.ErrRejected) != c.rejected || errors.As(err, &throttled) == c.rejected || len(s.Taken()) != 0 {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "no such") {
			t.Errorf("%s quotes the server", name)
		}
		if refused := strings.HasPrefix(name, "all"); refused && (s.Has("DATA") || !s.Has("RSET")) {
			t.Errorf("%s: %q", name, s.Lines())
		}
	}
}

// After DATA no error is a refusal, unless the server says so.
func TestMayBeSent(t *testing.T) {
	for name, replies := range map[string]map[string]string{
		"gone at DATA":      {"DATA": ""},
		"gone in between":   {"body": ""},
		"gone after it all": {".": ""},
		"closing":           {".": "421 bye"},
		"nonsense":          {".": "what?"},
	} {
		s := sending(t, &mailservertest.SMTP{Replies: replies})
		_, err := s.submit(message("a@example.org"))
		var throttled *domain.ThrottledError
		if err == nil || errors.Is(err, domain.ErrRejected) || errors.As(err, &throttled) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// So too when Uplink runs out of time.
	s := sending(t, &mailservertest.SMTP{Replies: map[string]string{".": "250-wait"}})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err := s.a.Submit(ctx, account(obj{"smtp": mailservertest.Section(587, "starttls")}), message("a@example.org"))
	var throttled *domain.ThrottledError
	if err == nil || errors.Is(err, domain.ErrRejected) || errors.As(err, &throttled) {
		t.Error(err)
	}
}

func TestNoServer(t *testing.T) {
	var throttled *domain.ThrottledError
	if _, err := adapter(mailservertest.New(t)).Submit(t.Context(), account(obj{"smtp": mailservertest.Section(587, "starttls")}), message("a@example.org")); !errors.As(err, &throttled) {
		t.Error(err)
	}
	for _, sections := range []obj{{}, {"imap": mailservertest.Section(993, "implicit")}} {
		if _, err := adapter(mailservertest.New(t)).Submit(t.Context(), account(sections), message("a@example.org")); !errors.Is(err, domain.ErrRejected) {
			t.Error(err)
		}
	}
}

// ---- A whole inbox

func TestInbox(t *testing.T) {
	a := adapter(mailservertest.New(t))
	section := func(change obj) obj {
		s := mailservertest.Section(993, "implicit")
		for k, v := range change {
			s[k] = v
		}
		return s
	}
	inbox := func(sections obj) domain.InboxSource {
		t.Helper()
		s, err := a.Inbox(account(sections).Credential)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	base := inbox(obj{"imap": section(nil)})
	if base.Protocol != domain.InboxIMAP || base.Host != mailservertest.Host || base.Port != 993 || base.Username != mailservertest.User || base.Folder != "INBOX" || len(base.AccountFingerprint) != 64 {
		t.Errorf("%+v", base)
	}
	if got := inbox(obj{"imap": section(obj{"password": "another"}), "smtp": section(nil)}); got != base {
		t.Errorf("a new password: %+v", got)
	}
	if got := inbox(obj{"imap": section(obj{"folder": "Archive"})}); got.AccountFingerprint != base.AccountFingerprint || got.Same(base) {
		t.Errorf("a new folder: %+v", got)
	}
	for name, other := range map[string]obj{"port": {"imap": section(obj{"port": 994})}, "user": {"imap": section(obj{"username": "x"})}, "host": {"imap": section(obj{"host": "x"})}, "protocol": {"pop3": section(nil)}} {
		if got := inbox(other); got.AccountFingerprint == base.AccountFingerprint || got.Same(base) {
			t.Errorf("another %s: %+v", name, got)
		}
	}
	if got := inbox(obj{"pop3": section(nil)}); got.Protocol != domain.InboxPOP3 || got.Folder != "" {
		t.Errorf("%+v", got)
	}
	if _, err := a.Inbox(account(obj{"smtp": section(nil)}).Credential); !errors.Is(err, domain.ErrUnsupported) {
		t.Error(err)
	}
	if _, err := a.Inbox(domain.NewSecret("synthetic")); err == nil || strings.Contains(err.Error(), "synthetic") {
		t.Error(err)
	}
}

// The position "" is before the oldest message.
func TestPullFromTheStart(t *testing.T) {
	n := mailservertest.New(t)
	implicit := mailservertest.Options{Implicit: true}
	imap, pop := n.IMAP("993", &mailservertest.IMAP{Options: implicit}), n.POP3("995", &mailservertest.POP3{Options: implicit})
	a := adapter(n)
	for name, sections := range map[string]obj{"imap": {"imap": mailservertest.Section(993, "implicit")}, "pop3": {"pop3": mailservertest.Section(995, "implicit")}} {
		if r := pull(t, a, sections, at("")); len(r.Mail) != 0 || r.More {
			t.Errorf("%s, empty: %+v", name, r)
		}
	}
	imap.Add(raw("a@example.com", "one"), raw("a@example.com", "two"))
	pop.Set(mailservertest.Stored{UIDL: "1", Raw: raw("a@example.com", "one")}, mailservertest.Stored{UIDL: "2", Raw: raw("a@example.com", "two")})
	for name, sections := range map[string]obj{"imap": {"imap": mailservertest.Section(993, "implicit")}, "pop3": {"pop3": mailservertest.Section(995, "implicit")}} {
		r := pull(t, a, sections, at(""))
		if len(r.Mail) != 2 || r.More {
			t.Errorf("%s: %+v", name, r)
		}
		if r = pull(t, a, sections, at(r.Checkpoint)); len(r.Mail) != 0 {
			t.Errorf("%s, again: %+v", name, r)
		}
	}
}
