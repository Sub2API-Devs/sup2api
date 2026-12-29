package transport

import (
	"net"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

const keepAliveTimeout = 30 * time.Second

var (
	metadataPrefixes = []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("100.100.100.200/32"),
		netip.MustParsePrefix("fd00:ec2::/32"),
	}
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")
)

// dialPolicy carries the pool options every outbound dial must honor.
type dialPolicy struct {
	allowPrivateTarget bool
	allowPrivateProxy  bool
	insecureSkipVerify bool
	rewriteProxyAddr   func(string) string
}

func newDialPolicy(opts PoolOptions) dialPolicy {
	policy := dialPolicy{
		allowPrivateTarget: opts.AllowPrivate,
		allowPrivateProxy:  opts.AllowPrivate || opts.AllowPrivateProxy,
	}
	if opts.AllowPrivate {
		policy.insecureSkipVerify = opts.InsecureSkipVerifyForTest
		policy.rewriteProxyAddr = opts.ProxyDialAddrForTest
	}
	return policy
}

// guardedDialer checks the address of every socket it opens after DNS resolution, so a public name that resolves
// (or is rebound) to an internal address is refused before any packet is sent.
func guardedDialer(allowPrivate bool) *net.Dialer {
	return &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: keepAliveTimeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			return checkDialAddress(address, allowPrivate)
		},
	}
}

func checkDialAddress(address string, allowPrivate bool) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return &DisallowedTargetError{Host: address}
	}
	ip := effectiveAddr(ap.Addr())
	if isMetadataAddr(ip) || (!allowPrivate && isNonPublicAddr(ip)) {
		return &DisallowedTargetError{Host: ap.Addr().String()}
	}
	return nil
}

// effectiveAddr strips the zone and unwraps IPv4-mapped and NAT64 addresses to the IPv4 address they reach.
func effectiveAddr(ip netip.Addr) netip.Addr {
	ip = ip.WithZone("").Unmap()
	if !nat64Prefix.Contains(ip) {
		return ip
	}
	raw := ip.As16()
	return netip.AddrFrom4([4]byte(raw[12:]))
}

func isNonPublicAddr(ip netip.Addr) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || cgnatPrefix.Contains(ip)
}

func isMetadataAddr(ip netip.Addr) bool {
	for _, prefix := range metadataPrefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func normalizeHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// isCloudMetadataHost expects a host normalized by normalizeHost.
func isCloudMetadataHost(host string) bool {
	switch host {
	case "metadata", "metadata.google.internal", "metadata.goog":
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && isMetadataAddr(effectiveAddr(ip))
}
