// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"net/netip"
	"slices"
)

// PrivateNetworks are the networks that a Fort's own mail server may be in, but only
// when whoever runs Uplink allows it: RFC 1918, CGNAT and IPv6 ULA.
var PrivateNetworks = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("fc00::/7"),
}

// ParsePrivateNetwork reads a network that is all within one of PrivateNetworks.
// Nothing else, such as loopback, can be allowed.
func ParsePrivateNetwork(field, cidr string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(cidr)
	if err != nil {
		return p, Invalid(field, "%q must be a network such as 10.1.0.0/16", cidr)
	}
	p = p.Masked()
	if !slices.ContainsFunc(PrivateNetworks, func(n netip.Prefix) bool { return n.Contains(p.Addr()) && p.Bits() >= n.Bits() }) {
		return p, Invalid(field, "%q must be within 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10 or fc00::/7", cidr)
	}
	return p, nil
}
