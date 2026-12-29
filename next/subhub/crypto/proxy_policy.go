package crypto

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

var (
	prefixUnspecifiedV4 = netip.MustParsePrefix("0.0.0.0/8")
	prefixCGNAT         = netip.MustParsePrefix("100.64.0.0/10")

	addrAWSIMDSv4     = netip.MustParseAddr("169.254.169.254")
	addrAlibabaIMDSv4 = netip.MustParseAddr("100.100.100.200")
	addrAWSIMDSv6     = netip.MustParseAddr("fd00:ec2::254")
)

// ValidateProxyURLPolicy validates proxy URL syntax and enforces SSRF outbound host/IP policy.
// Cloud IMDS addresses (169.254.169.254, 100.100.100.200, fd00:ec2::254) are unconditionally blocked.
// When allowPrivateProxy is false, localhost, *.localhost, single-label internal hostnames, loopback,
// link-local, RFC1918, CGNAT, ULA, multicast, and unspecified IPs are also rejected.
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
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(rawHost)), ".")
	if host == "" {
		return errors.New("invalid proxy URL: missing or invalid host / 代理地址无效：主机名缺失或无效")
	}

	if addr, ipErr := netip.ParseAddr(host); ipErr == nil {
		return validateProxyIPPolicy(addr.Unmap(), allowPrivateProxy)
	}
	return validateProxyHostnamePolicy(host, allowPrivateProxy)
}

func validateProxyIPPolicy(addr netip.Addr, allowPrivateProxy bool) error {
	if addr == addrAlibabaIMDSv4 || addr == addrAWSIMDSv4 || addr == addrAWSIMDSv6 {
		return errors.New("invalid proxy URL: cloud metadata address is forbidden / 代理地址无效：禁止使用云元数据地址")
	}
	if allowPrivateProxy {
		return nil
	}
	if addr.IsLoopback() ||
		addr.IsUnspecified() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		prefixUnspecifiedV4.Contains(addr) ||
		prefixCGNAT.Contains(addr) {
		return errors.New("invalid proxy URL: private, loopback, or reserved IP address is forbidden / 代理地址无效：禁止使用内网、回环或保留 IP 地址")
	}
	return nil
}

func validateProxyHostnamePolicy(host string, allowPrivateProxy bool) error {
	if host == "metadata.google.internal" || host == "metadata.goog" || strings.HasSuffix(host, ".metadata.google.internal") {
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
