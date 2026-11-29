// Package egress is an HTTP client for requests to addresses that a user
// gives, for example webhook URLs. It refuses internal addresses after DNS
// resolution, does not follow redirects, and does not use a proxy.
package egress

import (
	"errors"
	"net/netip"
)

// ErrAddressRefused means that the policy refuses an address.
var ErrAddressRefused = errors.New("egress: address refused")

// Reason values of the metric constellation.egress.refused.
const (
	reasonAlways  = "always"
	reasonPrivate = "private"
)

// Policy is the address policy of the client. See the docs for the 3 address
// groups.
type Policy struct {
	// AllowPrivate accepts the private ranges of group 2.
	AllowPrivate bool
	// Allowed accepts the addresses in these prefixes, if they are loopback,
	// link-local, or in group 2, and are not metadata addresses.
	Allowed []netip.Prefix
}

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

var (
	// Group 1 with no exception.
	alwaysRefused = prefixes(
		"0.0.0.0/8", "224.0.0.0/4", "240.0.0.0/4", // also 255.255.255.255
		"::/96", // unspecified and IPv4-compatible
		"ff00::/8", "2002::/16", "2001::/32", "64:ff9b:1::/48", "fec0::/10",
		"100::/64", "2001::/23", "3fff::/20", "5f00::/16", "192.88.99.0/24",
	)
	metadata = []netip.Addr{
		netip.MustParseAddr("169.254.169.254"),
		netip.MustParseAddr("fd00:ec2::254"),
		netip.MustParseAddr("100.100.100.200"),
		netip.MustParseAddr("169.254.170.2"),
		netip.MustParseAddr("169.254.170.23"),
		netip.MustParseAddr("fd00:ec2::23"),
		netip.MustParseAddr("192.0.0.192"),
		netip.MustParseAddr("168.63.129.16"),
	}
	// Group 1 with the exception of Allowed.
	loopbackOrLinkLocal = prefixes("127.0.0.0/8", "::1/128", "169.254.0.0/16", "fe80::/10")
	// Group 2.
	privateRanges = prefixes(
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7",
		"198.18.0.0/15", "192.0.0.0/24",
		"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "2001:db8::/32",
	)
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
	siit  = netip.MustParsePrefix("::ffff:0:0:0/96")
)

func inAny(list []netip.Prefix, a netip.Addr) bool {
	for _, p := range list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// normalize removes the zone, and changes an IPv4-mapped address, a NAT64
// address, and a SIIT address to the embedded IPv4 address.
func normalize(a netip.Addr) netip.Addr {
	a = a.WithZone("")
	if a.Is4In6() {
		return a.Unmap()
	}
	if nat64.Contains(a) || siit.Contains(a) {
		b := a.As16()
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	}
	return a
}

// check returns "" if the address is accepted. Else it returns the reason.
func (p Policy) check(orig netip.Addr) string {
	a := normalize(orig)
	for _, m := range metadata {
		if a == m {
			return reasonAlways
		}
	}
	allowed := inAny(p.Allowed, a)
	if inAny(loopbackOrLinkLocal, a) {
		if allowed {
			return ""
		}
		return reasonAlways
	}
	if inAny(alwaysRefused, a) {
		return reasonAlways
	}
	if inAny(privateRanges, a) {
		if p.AllowPrivate || allowed {
			return ""
		}
		return reasonPrivate
	}
	return ""
}

// Check returns ErrAddressRefused if the policy does not accept the address.
func (p Policy) Check(addr netip.Addr) error {
	if !addr.IsValid() || p.check(addr) != "" {
		return ErrAddressRefused
	}
	return nil
}

// isUnspecified reports whether the address is in 0.0.0.0/8, or in ::/96 and
// is not ::1, after normalization. Go can change a dial to such an address
// into a dial to a loopback address.
func isUnspecified(a netip.Addr) bool {
	a = normalize(a)
	if a == netip.IPv6Loopback() {
		return false
	}
	return zeroNet4.Contains(a) || zeroNet6.Contains(a)
}

var (
	zeroNet4 = netip.MustParsePrefix("0.0.0.0/8")
	zeroNet6 = netip.MustParsePrefix("::/96")
)
