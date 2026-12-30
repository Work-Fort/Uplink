// SPDX-License-Identifier: Apache-2.0

package imapsmtp

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/Work-Fort/Uplink/internal/domain"
)

func TestPermitted(t *testing.T) {
	everything := domain.PrivateNetworks // the most that a setting can allow
	for ip, want := range map[string]struct{ byDefault, allowed bool }{
		"93.184.215.14":          {true, true},
		"2606:2800:21f:cb07::1":  {true, true},
		"::ffff:93.184.215.14":   {true, true},
		"10.1.2.3":               {false, true},
		"172.31.0.1":             {false, true},
		"192.168.1.1":            {false, true},
		"100.64.0.1":             {false, true},
		"::ffff:10.1.2.3":        {false, true},
		"fd12:3456::1":           {false, true},
		"172.32.0.1":             {true, true},
		"127.0.0.1":              {},
		"127.9.9.9":              {},
		"::1":                    {},
		"::ffff:127.0.0.1":       {},
		"169.254.169.254":        {},
		"::ffff:169.254.169.254": {},
		"fe80::1":                {},
		"fe80::1%eth0":           {},
		"fd12:3456::1%eth0":      {},
		"0.0.0.0":                {},
		"0.1.2.3":                {},
		"::":                     {},
		"::7f00:1":               {}, // an IPv4-compatible address
		"224.0.0.1":              {},
		"ff02::1":                {},
		"255.255.255.255":        {},
		"192.0.2.1":              {},
		"198.18.0.1":             {},
		"198.51.100.1":           {},
		"203.0.113.1":            {},
		"2001:db8::1":            {},
		"2001:0:4136:e378::1":    {}, // Teredo
		"64:ff9b::a9fe:a9fe":     {}, // NAT64 of the metadata address
		"2002:7f00:1::1":         {}, // 6to4 of loopback
		"100.100.100.200":        {}, // metadata within CGNAT
		"fd00:ec2::254":          {}, // and within ULA
		"168.63.129.16":          {},
		"fec0::1":                {},
	} {
		at := netip.MustParseAddr(ip)
		if got := permitted(at, nil); got != want.byDefault {
			t.Errorf("%s by default: %v", ip, got)
		}
		if got := permitted(at, everything); got != want.allowed {
			t.Errorf("%s with private networks: %v", ip, got)
		}
	}
	if permitted(netip.Addr{}, everything) {
		t.Error("no address at all")
	}
}

func TestReadProfile(t *testing.T) {
	const ok = `"host":"Mail.Example.net.","port":993,"tls_mode":"implicit","username":"u","password":"hunter2"`
	p, err := readProfile(domain.NewSecret(`{"imap":{` + ok + `,"folder":"inbox"},"smtp":{` + ok + `}}`))
	if err != nil || p.IMAP.Folder != "INBOX" || p.IMAP.Host != "mail.example.net" || p.SMTP == nil {
		t.Errorf("%+v, %v", p, err)
	}
	for _, bad := range []string{
		``, `hunter2`, `{}`, `{"imap":{` + ok + `},"pop3":{` + ok + `}}`, `{"smtp":{` + ok + `}} hunter2`,
		`{"smtp":{` + ok + `,"folder":"x"}}`, `{"smtp":{` + ok + `},"mailbox_id":"hunter2"}`,
		`{"smtp":{` + strings.Replace(ok, "implicit", "none", 1) + `}}`,
		`{"smtp":{` + strings.Replace(ok, `,"tls_mode":"implicit"`, "", 1) + `}}`,
		`{"smtp":{` + strings.Replace(ok, "993", "0", 1) + `}}`,
		`{"smtp":{` + strings.Replace(ok, "993", `"hunter2"`, 1) + `}}`,
		`{"smtp":{` + strings.Replace(ok, "Mail.", `a/`, 1) + `}}`,
		`{"smtp":{` + strings.Replace(ok, "hunter2", `hunter2\r\nDELE 1`, 1) + `}}`,
		`{"imap":{` + ok + `,"folder":"a\r\nb"}}`,
	} {
		if _, err := readProfile(domain.NewSecret(bad)); err != errProfile {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestFingerprint(t *testing.T) {
	a := server{Host: "a.example", Port: 993, Username: "u", Password: "one"}
	b := a
	if b.Password, b.TLSMode = "two", tlsStart; a.fingerprint("imap") != b.fingerprint("imap") {
		t.Error("another password is another account")
	}
	for _, other := range []server{{Host: "b.example", Port: 993, Username: "u"}, {Host: "a.example", Port: 994, Username: "u"}, {Host: "a.example", Port: 993, Username: "v"}} {
		if a.fingerprint("imap") == other.fingerprint("imap") {
			t.Errorf("%+v is the same account", other)
		}
	}
	if a.fingerprint("imap") == a.fingerprint("pop3") {
		t.Error("the protocol makes no difference")
	}
}

func TestFolderName(t *testing.T) {
	// The example of RFC 3501.
	if got := folderName("~peter/mail/台北/日本語 & co"); got != "~peter/mail/&U,BTFw-/&ZeVnLIqe- &- co" {
		t.Error(got)
	}
}

func TestForget(t *testing.T) {
	known := make([]string, maxUIDL+2)
	for i := range known {
		known[i] = strings.Repeat("x", i%3+1)
	}
	known[0], known[1], known[2], known[3] = "there", "gone1", "gone2", "gone3"
	got := forget(known, map[string]bool{"there": true})
	if len(got) != maxUIDL || got[0] != "there" || got[1] != "gone3" {
		t.Error(len(got), got[:3])
	}
}
