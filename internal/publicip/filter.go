package publicip

import (
	"errors"
	"fmt"
	"net/netip"
)

// globalV6 is the only IPv6 range from which public addresses are assigned.
var globalV6 = netip.MustParsePrefix("2000::/3")

// reserved lists special-purpose ranges that netip's own checks don't cover.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), // documentation
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),

	netip.MustParsePrefix("2001::/23"),     // protocol assignments, including Teredo
	netip.MustParsePrefix("2001:db8::/32"), // documentation
	netip.MustParsePrefix("2002::/16"),     // 6to4
	netip.MustParsePrefix("3fff::/20"),     // documentation
}

// parse reads an address and checks that it is a public one of the family.
func parse(s string, family Family) (netip.Addr, error) {
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, errors.New("reply is not an IP address")
	}

	addr = addr.Unmap()
	if addr.Is4() != (family == IPv4) {
		return netip.Addr{}, fmt.Errorf("%s is not an %s address", addr, family)
	}

	if !isPublic(addr) {
		return netip.Addr{}, fmt.Errorf("%s is not a public address", addr)
	}

	return addr, nil
}

func isPublic(addr netip.Addr) bool {
	if addr.Zone() != "" || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}

	if addr.Is6() && !globalV6.Contains(addr) {
		return false
	}

	for _, prefix := range reserved {
		if prefix.Contains(addr) {
			return false
		}
	}

	return true
}
