package policy

import "net/netip"

// nonPublic lists the ranges the proxy must never connect to. Docker's host gateway has no fixed address, but it
// always sits in one of the private ranges below.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
	// NAT64, Teredo and 6to4 addresses embed an IPv4 address, which may be a private one.
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// An allow-range for IPv6 fails closed on reserved space nobody listed.
var ipv6GlobalUnicast = netip.MustParsePrefix("2000::/3")

// IsPublic reports whether ip is outside every non-public range.
func IsPublic(ip netip.Addr) bool {
	// Prefix.Contains never matches a zoned or IPv4-mapped address, so strip both first.
	ip = ip.Unmap().WithZone("")
	// The zero Addr matches no prefix, so it would otherwise count as public.
	if !ip.IsValid() {
		return false
	}
	if ip.Is6() && !ipv6GlobalUnicast.Contains(ip) {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}
