package crypto

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"

	"golang.org/x/net/idna"
)

// ValidateProxyURLPolicy validates proxy URL syntax and enforces SSRF outbound host/IP policy.
// Cloud metadata addresses (169.254.0.0/16, 100.100.100.200, fd00:ec2::/32) are unconditionally blocked, and so are
// abbreviated, octal, hexadecimal and integer spellings of an IPv4 address.
// When allowPrivateProxy is false, localhost, *.localhost, single-label internal hostnames, loopback,
// link-local, RFC1918, CGNAT, ULA, multicast, and unspecified IPs are also rejected.
// An IPv6 address that delivers to an IPv4 one (mapped, NAT64, 6to4) is judged by that one too.
//
// Only the URL text is checked here; resolved target addresses are checked when dialing by the outbound transport.
func ValidateProxyURLPolicy(raw string, allowPrivateProxy bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if _, _, err := ValidateAndMaskProxyURL(trimmed); err != nil {
		return err
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return errors.New("invalid proxy URL: malformed / 代理地址无效：格式错误")
	}
	rawHost := u.Hostname()
	if strings.Contains(rawHost, "%") {
		return errors.New("invalid proxy URL: IPv6 zone identifier is not allowed / 代理地址无效：不允许带 IPv6 区域标识")
	}
	host, ok := asciiHost(rawHost)
	if !ok || host == "" {
		return errors.New("invalid proxy URL: missing or invalid host / 代理地址无效：主机名缺失或无效")
	}

	if addr, ipErr := netip.ParseAddr(host); ipErr == nil {
		return validateProxyIPPolicy(addr, allowPrivateProxy)
	}
	if isNumericHost(host) {
		return errors.New("invalid proxy URL: non-standard IPv4 notation is forbidden / 代理地址无效：禁止使用非标准写法的 IPv4 地址")
	}
	return validateProxyHostnamePolicy(host, allowPrivateProxy)
}

// asciiHost returns the name a client looks up for host. Other scripts have digits and dots of their own, which
// URL parsers turn into ASCII ones before they look for an IP address.
func asciiHost(host string) (string, bool) {
	host = normalizeHost(host)
	if strings.IndexFunc(host, func(r rune) bool { return r >= 0x80 }) < 0 {
		return host, true
	}
	ascii, err := idna.New(idna.MapForLookup()).ToASCII(host)
	return normalizeHost(ascii), err == nil
}

func validateProxyIPPolicy(addr netip.Addr, allowPrivateProxy bool) error {
	if isMetadataAddr(addr) {
		return errors.New("invalid proxy URL: cloud metadata address is forbidden / 代理地址无效：禁止使用云元数据地址")
	}
	if !allowPrivateProxy && isNonPublicAddr(addr) {
		return errors.New("invalid proxy URL: private, loopback, or reserved IP address is forbidden / 代理地址无效：禁止使用内网、回环或保留 IP 地址")
	}
	return nil
}

func validateProxyHostnamePolicy(host string, allowPrivateProxy bool) error {
	if IsMetadataHost(host) {
		return errors.New("invalid proxy URL: cloud metadata hostname is forbidden / 代理地址无效：禁止使用云元数据主机名")
	}
	if allowPrivateProxy {
		return nil
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return errors.New("invalid proxy URL: localhost proxy is forbidden / 代理地址无效：禁止使用 localhost")
	}
	if !strings.Contains(host, ".") || strings.HasPrefix(host, ".") {
		return errors.New("invalid proxy URL: internal single-label hostname is forbidden / 代理地址无效：禁止使用不含域名后缀的内网主机名")
	}
	return nil
}
