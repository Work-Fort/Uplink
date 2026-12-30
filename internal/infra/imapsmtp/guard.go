// SPDX-License-Identifier: Apache-2.0

package imapsmtp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	dialTimeout = 10 * time.Second
	// ioTimeout is for one read or write; the caller's context bounds them all.
	ioTimeout = 45 * time.Second
	// maxDials is how many addresses of a server are tried.
	maxDials = 4
)

// These errors, like all of the package, say nothing that the server or the DNS said.
var (
	errResolve = errors.New("the mail server's name could not be resolved")
	errDenied  = errors.New("the mail server's name leads to an address that isn't allowed; private networks need allow-private-mail-cidrs")
	errDial    = errors.New("the mail server could not be reached")
	errTLS     = errors.New("the mail server has no TLS 1.2 or later with a valid certificate for its name")
	errTooMuch = errors.New("the mail server sent more than it may")
)

func prefixes(in ...string) (out []netip.Prefix) {
	for _, s := range in {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// denied can't be allowed by any setting. Some are in a private network or, by their
// form, public, but lead to the metadata of a cloud or back into IPv4.
var denied = prefixes(
	"0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
	"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"100.100.100.200/32", "168.63.129.16/32", "fd00:ec2::/32", "fd20:ce::254/128",
	"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
)

// unicast is all of IPv6 that is in public use. NAT64, loopback, link-local,
// multicast and the unspecified address are outside of it.
var unicast = netip.MustParsePrefix("2000::/3")

func within(list []netip.Prefix, ip netip.Addr) bool {
	return slices.ContainsFunc(list, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// permitted says whether a mail server may be at an address.
func permitted(ip netip.Addr, private []netip.Prefix) bool {
	ip = ip.Unmap()
	switch {
	case !ip.IsValid(), ip.Zone() != "", within(denied, ip):
		return false
	case within(domain.PrivateNetworks, ip):
		return within(private, ip)
	}
	return ip.Is4() || unicast.Contains(ip)
}

// dialer connects to mail servers, but never to an address that isn't permitted.
type dialer struct {
	private []netip.Prefix
	lookup  func(ctx context.Context, host string) ([]netip.Addr, error)
	dial    func(ctx context.Context, address string) (net.Conn, error)
	roots   *x509.CertPool
}

// connect resolves the name once, checks every address that it has, and connects to
// one of just those. So the DNS can't show another one in between.
func (d *dialer) connect(ctx context.Context, s server, budget int64) (*conn, error) {
	ips, err := d.lookup(ctx, s.Host)
	if err != nil || len(ips) == 0 {
		return nil, errResolve
	}
	for _, ip := range ips {
		if !permitted(ip, d.private) {
			return nil, errDenied
		}
	}
	for _, ip := range ips[:min(len(ips), maxDials)] {
		limited, cancel := context.WithTimeout(ctx, dialTimeout)
		c, err := d.dial(limited, net.JoinHostPort(ip.Unmap().String(), strconv.Itoa(s.Port)))
		cancel()
		if err == nil {
			out := &conn{Conn: c, ctx: ctx, budget: budget, wait: ioTimeout}
			out.stop = context.AfterFunc(ctx, func() { _ = c.Close() })
			return out, nil
		}
	}
	return nil, errDial
}

// tls is for the name of the server, whatever address it was reached at.
func (d *dialer) tls(s server) *tls.Config {
	return &tls.Config{ServerName: s.Host, RootCAs: d.roots, MinVersion: tls.VersionTLS12}
}

// secure starts TLS. It fails unless the certificate is valid for the name.
func (d *dialer) secure(ctx context.Context, c net.Conn, s server) (*tls.Conn, error) {
	out := tls.Client(c, d.tls(s))
	if err := out.HandshakeContext(ctx); err != nil {
		return nil, errTLS
	}
	return out, nil
}

// conn bounds how long a server may take, and how much it may send.
type conn struct {
	net.Conn
	ctx    context.Context
	stop   func() bool
	wait   time.Duration
	budget int64
}

func (c *conn) deadline() time.Time {
	at := time.Now().Add(c.wait)
	if end, ok := c.ctx.Deadline(); ok && end.Before(at) {
		return end
	}
	return at
}

func (c *conn) Read(b []byte) (int, error) {
	if c.budget <= 0 {
		return 0, errTooMuch
	}
	if err := c.SetReadDeadline(c.deadline()); err != nil {
		return 0, err
	}
	n, err := c.Conn.Read(b)
	c.budget -= int64(n)
	return n, err
}

func (c *conn) Write(b []byte) (int, error) {
	if err := c.SetWriteDeadline(c.deadline()); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

func (c *conn) Close() error {
	c.stop()
	return c.Conn.Close()
}
