package crypto

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

var (
	// metadataPrefixes hold the credential endpoints of cloud providers. They are refused whatever the configuration.
	metadataPrefixes = []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("100.100.100.200/32"),
		netip.MustParsePrefix("fd00:ec2::/32"),
	}
	prefixNAT64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	// nonPublicPrefixes adds to what netip already calls private, loopback, link-local or multicast.
	nonPublicPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		prefixNAT64Local,
	}
	// embeddedIPv4 lists the IPv6 ranges that deliver to an IPv4 address, and where they carry it.
	embeddedIPv4 = []struct {
		prefix netip.Prefix
		octets [4]int
	}{
		{netip.MustParsePrefix("::/96"), [4]int{12, 13, 14, 15}}, // IPv4-compatible
		{netip.MustParsePrefix("64:ff9b::/96"), [4]int{12, 13, 14, 15}},
		{prefixNAT64Local, [4]int{12, 13, 14, 15}}, // a /96 inside the local-use range
		{prefixNAT64Local, [4]int{6, 7, 9, 10}},    // the /48 itself, RFC 6052
		{netip.MustParsePrefix("2002::/16"), [4]int{2, 3, 4, 5}},
	}
)

// DisallowedTargetError is an outbound target the address policy refuses.
type DisallowedTargetError struct{ Host string }

// Error implements error.
func (e *DisallowedTargetError) Error() string {
	return fmt.Sprintf("disallowed outbound target host %q", e.Host)
}

// NewGuardedDialer returns a dialer that checks the address of every socket it opens. The check runs after DNS
// resolution, so a public name that resolves, or is rebound, to an internal address is refused before any packet is
// sent.
func NewGuardedDialer(timeout, keepAlive time.Duration, allowPrivate bool) *net.Dialer {
	return &net.Dialer{
		Timeout:   timeout,
		KeepAlive: keepAlive,
		Control: func(_, address string, _ syscall.RawConn) error {
			return CheckDialAddress(address, allowPrivate)
		},
	}
}

// CheckDialAddress applies the address policy to a resolved "ip:port". Cloud metadata addresses are always refused,
// other addresses that are not public only without allowPrivate. The error is a *DisallowedTargetError.
func CheckDialAddress(address string, allowPrivate bool) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return &DisallowedTargetError{Host: address}
	}
	if isMetadataAddr(ap.Addr()) || (!allowPrivate && isNonPublicAddr(ap.Addr())) {
		return &DisallowedTargetError{Host: ap.Addr().String()}
	}
	return nil
}

// IsMetadataHost reports whether host, a name or an IP literal, is a cloud metadata service.
func IsMetadataHost(host string) bool {
	host = normalizeHost(host)
	switch host {
	case "metadata", "metadata.google.internal", "metadata.goog":
		return true
	}
	if strings.HasSuffix(host, ".metadata.google.internal") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && isMetadataAddr(ip)
}

func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

// reachedAddrs returns ip without its zone and every IPv4 address a packet to it may be delivered to.
func reachedAddrs(ip netip.Addr) []netip.Addr {
	ip = ip.WithZone("").Unmap()
	out := []netip.Addr{ip}
	raw := ip.As16()
	for _, e := range embeddedIPv4 {
		if e.prefix.Contains(ip) {
			o := e.octets
			out = append(out, netip.AddrFrom4([4]byte{raw[o[0]], raw[o[1]], raw[o[2]], raw[o[3]]}))
		}
	}
	return out
}

func isMetadataAddr(ip netip.Addr) bool {
	for _, a := range reachedAddrs(ip) {
		if inPrefixes(a, metadataPrefixes) {
			return true
		}
	}
	return false
}

func isNonPublicAddr(ip netip.Addr) bool {
	for _, a := range reachedAddrs(ip) {
		if a.IsLoopback() || a.IsUnspecified() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsMulticast() ||
			inPrefixes(a, nonPublicPrefixes) {
			return true
		}
	}
	return false
}

func inPrefixes(a netip.Addr, prefixes []netip.Prefix) bool {
	for _, p := range prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// isNumericHost reports whether host ends in a number, as in 127.1, 0x7f.0.0.1 or 2130706433. No domain name does,
// but the C library and the URL parsers of other languages read such a host as an IPv4 address.
func isNumericHost(host string) bool {
	last := host[strings.LastIndexByte(host, '.')+1:]
	digits, base := last, "0123456789"
	if hex, ok := strings.CutPrefix(last, "0x"); ok {
		digits, base = hex, "0123456789abcdef"
	}
	return last != "" && strings.Trim(digits, base) == ""
}
