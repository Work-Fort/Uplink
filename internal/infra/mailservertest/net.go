// SPDX-License-Identifier: Apache-2.0

// Package mailservertest has small SMTP, IMAP and POP3 servers, and a network with a
// DNS and an authority of its own for them. Only tests import it.
package mailservertest

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The server that Serve makes, and its account.
const (
	Host     = "mail.example.net"
	IP       = "93.184.215.14" // never reached: Dial leads to this machine
	User     = "team@example.com"
	Password = `synthetic "pass\word"`
)

// Section is a part of a secret, for a server of Serve.
func Section(port int, mode string) map[string]any {
	return map[string]any{"host": Host, "port": port, "tls_mode": mode, "username": User, "password": Password}
}

// Secret is a synthetic secret with these sections.
func Secret(sections map[string]any) string {
	out, _ := json.Marshal(sections) // strings and numbers always work
	return string(out)
}

// Net leads the addresses of made-up servers to this machine.
type Net struct {
	Roots *x509.CertPool
	tb    testing.TB
	ca    *x509.Certificate
	key   *ecdsa.PrivateKey

	mu      sync.Mutex
	dns     map[string][]netip.Addr
	servers map[string]string
	lookups []string
	dialed  []string
	names   []string
}

// New returns a Net where Host has the address IP.
func New(tb testing.TB) *Net {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "synthetic"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	raw, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err == nil {
		ca, err = x509.ParseCertificate(raw)
	}
	if err != nil {
		tb.Fatal(err)
	}
	n := &Net{Roots: x509.NewCertPool(), tb: tb, ca: ca, key: key, dns: map[string][]netip.Addr{}, servers: map[string]string{}}
	n.Roots.AddCert(ca)
	n.Name(Host, IP)
	return n
}

// Name gives a host these addresses.
func (n *Net) Name(host string, ips ...string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.dns[host] = nil
	for _, ip := range ips {
		n.dns[host] = append(n.dns[host], netip.MustParseAddr(ip))
	}
}

// Lookup is the DNS.
func (n *Net) Lookup(_ context.Context, host string) ([]netip.Addr, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.lookups = append(n.lookups, host)
	if ips := n.dns[host]; ips != nil {
		return slices.Clone(ips), nil
	}
	return nil, errors.New("no such host")
}

// Dial connects to a server by its made-up address.
func (n *Net) Dial(ctx context.Context, address string) (net.Conn, error) {
	n.mu.Lock()
	n.dialed = append(n.dialed, address)
	local := n.servers[address]
	n.mu.Unlock()
	if local == "" {
		return nil, errors.New("nobody is there")
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", local)
}

// Seen returns the names that were looked up, the addresses that were dialed, and the
// names that TLS asked for.
func (n *Net) Seen() (lookups, dialed, names []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.lookups), slices.Clone(n.dialed), slices.Clone(n.names)
}

// tls has a certificate for one name.
func (n *Net) tls(name string) *tls.Config {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		n.tb.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{name}, NotBefore: n.ca.NotBefore, NotAfter: n.ca.NotAfter}
	raw, err := x509.CreateCertificate(rand.Reader, leaf, n.ca, &key.PublicKey, n.key)
	if err != nil {
		n.tb.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{raw}, PrivateKey: key}
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.names = append(n.names, h.ServerName)
		return &cert, nil
	}}
}

// Options are how a server differs from a good one.
type Options struct {
	Implicit bool
	// CertFor is the name in the certificate instead of Host.
	CertFor string
	// OldTLS has nothing better than TLS 1.1.
	OldTLS bool
	// NoStartTLS doesn't offer it. Injected is sent along with the answer to it.
	NoStartTLS bool
	Injected   string
}

// Log is what clients sent, line by line.
type Log struct {
	mu    sync.Mutex
	lines []string
}

func (l *Log) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, line)
}

// Lines returns them.
func (l *Log) Lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// Has says whether a line has one of the words, in any case.
func (l *Log) Has(words ...string) bool {
	return slices.ContainsFunc(l.Lines(), func(line string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(strings.ToUpper(line), strings.ToUpper(w)) })
	})
}

// peer is one client.
type peer struct {
	net.Conn
	r      *bufio.Reader
	log    *Log
	o      Options
	conf   *tls.Config
	secure bool
}

func (p *peer) line() (string, bool) {
	s, err := p.r.ReadString('\n')
	s = strings.TrimRight(s, "\r\n")
	if err == nil {
		p.log.add(s)
	}
	return s, err == nil
}

func (p *peer) say(lines ...string) {
	_, _ = p.Write([]byte(strings.Join(lines, "\r\n") + "\r\n")) // the client may be gone
}

// start answers a STARTTLS.
func (p *peer) start(answer string) bool {
	if p.o.NoStartTLS || p.secure {
		return false
	}
	p.say(answer + p.o.Injected)
	c := tls.Server(p.Conn, p.conf)
	p.Conn, p.r, p.secure = c, bufio.NewReader(c), true
	return c.Handshake() == nil
}

func (n *Net) serve(port string, o Options, log *Log, handle func(*peer)) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		n.tb.Fatal(err)
	}
	name := o.CertFor
	if name == "" {
		name = Host
	}
	conf := n.tls(name)
	if o.OldTLS {
		conf.MinVersion, conf.MaxVersion = tls.VersionTLS10, tls.VersionTLS11 //nolint:gosec // to be refused
	}
	var open sync.WaitGroup
	open.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			open.Go(func() {
				defer c.Close() //nolint:errcheck // a test server
				_ = c.SetDeadline(time.Now().Add(30 * time.Second))
				p := &peer{Conn: c, log: log, o: o, conf: conf}
				if o.Implicit {
					t := tls.Server(c, conf)
					if t.Handshake() != nil {
						return
					}
					p.Conn, p.secure = t, true
				}
				p.r = bufio.NewReader(p.Conn)
				handle(p)
			})
		}
	})
	n.tb.Cleanup(func() { _ = l.Close(); open.Wait() })
	n.mu.Lock()
	defer n.mu.Unlock()
	n.servers[net.JoinHostPort(IP, port)] = l.Addr().String()
}
