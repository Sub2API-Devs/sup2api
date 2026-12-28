package bridge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type lookupNetIPFunc func(ctx context.Context, network, host string) ([]netip.Addr, error)

var (
	errBlockedUpstreamAddr = errors.New("bridge: private or non-public upstream address is not allowed")
	errBlockedProxyAddr    = errors.New("bridge: private or non-public proxy address is not allowed")
	errCloudMetadataAddr   = errors.New("bridge: cloud metadata address is blocked")

	cloudMetadataIPv6 = netip.MustParseAddr("fd00:ec2::254")
)

type guardedDialer struct {
	dialer       net.Dialer
	lookup       lookupNetIPFunc
	allowPrivate bool
	blockedErr   error
}

func newGuardedDialContext(lookup lookupNetIPFunc, allowPrivate bool, blockedErr error) func(context.Context, string, string) (net.Conn, error) {
	gd := &guardedDialer{
		lookup:       lookup,
		allowPrivate: allowPrivate,
		blockedErr:   blockedErr,
	}
	return gd.dialContext
}

func (g *guardedDialer) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := resolveValidatedIPs(ctx, g.lookup, host, g.allowPrivate, g.blockedErr)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, ip := range ips {
		conn, dErr := g.dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dErr == nil {
			return conn, nil
		}
		lastErr = dErr
	}
	return nil, lastErr
}

func resolveValidatedIPs(
	ctx context.Context,
	lookup lookupNetIPFunc,
	rawHost string,
	allowPrivate bool,
	blockedErr error,
) ([]netip.Addr, error) {
	host := normalizeGuardHost(rawHost)
	if host == "" {
		return nil, errors.New("bridge: target URL has empty host")
	}
	if isMetadataHostname(host) {
		return nil, errCloudMetadataAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if err := checkResolvedAddr(ip, allowPrivate, blockedErr); err != nil {
			return nil, err
		}
		return []netip.Addr{ip}, nil
	}
	if !allowPrivate && (isBlockedHostname(host) || !strings.Contains(host, ".")) {
		return nil, blockedErr
	}
	if lookup == nil {
		lookup = net.DefaultResolver.LookupNetIP
	}
	ips, err := lookup(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("bridge: resolve %s: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("bridge: resolve %s: no addresses", host)
	}
	for _, ip := range ips {
		if err := checkResolvedAddr(ip, allowPrivate, blockedErr); err != nil {
			return nil, err
		}
	}
	return ips, nil
}

func checkResolvedAddr(ip netip.Addr, allowPrivate bool, blockedErr error) error {
	if isCloudMetadataAddr(ip) {
		return errCloudMetadataAddr
	}
	if !allowPrivate && !isPublicAddr(ip) {
		return blockedErr
	}
	return nil
}

func parseAndValidateDirectProxy(raw string, allowPrivateProxy bool) (*url.URL, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil, nil
	}
	u, err := url.Parse(clean)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, errors.New("bridge: invalid proxy URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, errors.New("bridge: unsupported proxy scheme")
	}
	host := normalizeGuardHost(u.Hostname())
	if host == "" || !isValidOptionalPort(u.Port()) {
		return nil, errors.New("bridge: invalid proxy URL")
	}
	if isMetadataHostname(host) {
		return nil, errCloudMetadataAddr
	}
	if ip, pErr := netip.ParseAddr(host); pErr == nil {
		if err := checkResolvedAddr(ip, allowPrivateProxy, errBlockedProxyAddr); err != nil {
			return nil, err
		}
		return u, nil
	}
	if !allowPrivateProxy && (isBlockedHostname(host) || !strings.Contains(host, ".")) {
		return nil, errBlockedProxyAddr
	}
	return u, nil
}

func validateDirectTargetURL(
	ctx context.Context,
	lookup lookupNetIPFunc,
	u *url.URL,
	allowPrivate, resolveDNS bool,
) error {
	if u == nil {
		return errors.New("bridge: nil target URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return fmt.Errorf("bridge: unsupported HTTP scheme %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("bridge: embedded URL credentials are not allowed")
	}
	host := normalizeGuardHost(u.Hostname())
	if host == "" || !isValidOptionalPort(u.Port()) {
		return errors.New("bridge: invalid target URL host or port")
	}
	if isMetadataHostname(host) {
		return errCloudMetadataAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return checkResolvedAddr(ip, allowPrivate, errBlockedUpstreamAddr)
	}
	if !allowPrivate && (isBlockedHostname(host) || !strings.Contains(host, ".")) {
		return errBlockedUpstreamAddr
	}
	if !resolveDNS {
		return nil
	}
	if !allowPrivate {
		_, err := resolveValidatedIPs(ctx, lookup, host, false, errBlockedUpstreamAddr)
		return err
	}
	if lookup == nil {
		lookup = net.DefaultResolver.LookupNetIP
	}
	if ips, err := lookup(ctx, "ip", host); err == nil && slices.ContainsFunc(ips, isCloudMetadataAddr) {
		return errCloudMetadataAddr
	}
	return nil
}

func normalizeGuardHost(raw string) string {
	h := strings.TrimSpace(raw)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	return strings.TrimSuffix(h, ".")
}

func isValidOptionalPort(portStr string) bool {
	if portStr == "" {
		return true
	}
	p, err := strconv.Atoi(portStr)
	return err == nil && p >= 1 && p <= 65535
}

func isBlockedHostname(cleanHost string) bool {
	lower := strings.ToLower(cleanHost)
	return lower == "localhost" || strings.HasSuffix(lower, ".localhost")
}

func isMetadataHostname(cleanHost string) bool {
	lower := strings.ToLower(cleanHost)
	return lower == "metadata.google.internal" || lower == "metadata"
}

func isCloudMetadataAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	u := addr.Unmap()
	if u.Is4() {
		b := u.As4()
		return b == [4]byte{169, 254, 169, 254} || b == [4]byte{100, 100, 100, 200}
	}
	b := u.As16()
	if isZeroBytes(b[:12]) {
		v4 := [4]byte{b[12], b[13], b[14], b[15]}
		return v4 == [4]byte{169, 254, 169, 254} || v4 == [4]byte{100, 100, 100, 200}
	}
	return u.WithZone("") == cloudMetadataIPv6
}

func isPublicAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" || isCloudMetadataAddr(addr) {
		return false
	}
	u := addr.Unmap()
	if u.Is4() {
		return isPublicIPv4(u)
	}
	return isPublicIPv6(u)
}

func isPublicIPv4(v4 netip.Addr) bool {
	b := v4.As4()
	if b[0] == 0 || v4.IsLoopback() || v4.IsPrivate() || v4.IsLinkLocalUnicast() ||
		v4.IsLinkLocalMulticast() || v4.IsMulticast() || v4.IsUnspecified() {
		return false
	}
	if b[0] == 100 && (b[1]&0xc0) == 0x40 {
		return false
	}
	if b[0] == 192 && b[1] == 0 && (b[2] == 0 || b[2] == 2) {
		return false
	}
	if b[0] == 198 && (b[1] == 18 || b[1] == 19 || (b[1] == 51 && b[2] == 100)) {
		return false
	}
	if b[0] == 203 && b[1] == 0 && b[2] == 113 {
		return false
	}
	return b[0] < 224
}

func isPublicIPv6(v6 netip.Addr) bool {
	if v6.IsLoopback() || v6.IsUnspecified() || v6.IsMulticast() ||
		v6.IsPrivate() || v6.IsLinkLocalUnicast() || v6.IsLinkLocalMulticast() {
		return false
	}
	b := v6.As16()
	if isZeroBytes(b[:12]) {
		return isPublicIPv4(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
	}
	if isNAT64Bytes(b) || (b[0] == 0x01 && b[1] == 0x00 && isZeroBytes(b[2:8])) {
		return false
	}
	if b[0] == 0x20 && b[1] == 0x01 && ((b[2] == 0 && b[3] == 0) || (b[2] == 0x0d && b[3] == 0xb8)) {
		return false
	}
	if b[0] == 0x20 && b[1] == 0x02 {
		return isPublicIPv4(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
	}
	return !(b[0] == 0xfe && (b[1]&0xc0) == 0xc0)
}

func isNAT64Bytes(b [16]byte) bool {
	if b[0] != 0x00 || b[1] != 0x64 || b[2] != 0xff || b[3] != 0x9b {
		return false
	}
	return isZeroBytes(b[4:12]) || (b[4] == 0x00 && b[5] == 0x01)
}

func isZeroBytes(s []byte) bool {
	for _, v := range s {
		if v != 0 {
			return false
		}
	}
	return true
}
