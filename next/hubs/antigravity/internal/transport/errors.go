// Package transport owns all outbound HTTP/TLS/proxy connections of antigravity-hub.
package transport

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// ProxyError classifies proxy dial, handshake, or policy failures so the engine never blames the account.
type ProxyError struct {
	Code    string
	Message string
	Err     error
}

func (e *ProxyError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *ProxyError) Unwrap() error { return e.Err }

func newProxyError(code, prefix, proxyRaw string, err error) *ProxyError {
	msg := prefix
	if err != nil {
		msg = prefix + ": " + hubcore.ScrubURLCredentials(err.Error(), proxyRaw)
	}
	return &ProxyError{Code: code, Message: msg, Err: err}
}

// IsProxyError reports whether err originated from proxy configuration or proxy connectivity.
func IsProxyError(err error) bool {
	var pe *ProxyError
	return errors.As(err, &pe)
}

// DisallowedTargetError signals that an outbound target URL failed the host allowlist check.
type DisallowedTargetError struct {
	Host string
}

func (e *DisallowedTargetError) Error() string {
	return fmt.Sprintf("disallowed outbound target host %q", e.Host)
}

// IsAllowedTargetURL validates outbound requests against the Google / ipinfo allowlist and SSRF rules.
func IsAllowedTargetURL(rawURL string, allowPrivate bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return nil, &DisallowedTargetError{Host: rawURL}
	}
	if u.User != nil {
		return nil, &DisallowedTargetError{Host: u.Hostname()}
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || isCloudMetadataHost(host) {
		return nil, &DisallowedTargetError{Host: host}
	}
	if scheme == "https" && isPublicAllowedHost(host) {
		return u, nil
	}
	if allowPrivate && (scheme == "http" || scheme == "https") {
		return u, nil
	}
	return nil, &DisallowedTargetError{Host: host}
}

func isPublicAllowedHost(host string) bool {
	switch {
	case host == "googleapis.com" || strings.HasSuffix(host, ".googleapis.com"):
		return true
	case host == "accounts.google.com":
		return true
	case host == "ipinfo.io" || strings.HasSuffix(host, ".ipinfo.io"):
		return true
	default:
		return false
	}
}

func isCloudMetadataHost(host string) bool {
	if host == "metadata.google.internal" || host == "metadata" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4[0] == 169 && ip4[1] == 254
	}
	return strings.HasPrefix(strings.ToLower(ip.String()), "fd00:ec2:")
}

// UpgradeSOCKS5Scheme upgrades socks5:// to socks5h:// so proxy consumers always use remote DNS.
func UpgradeSOCKS5Scheme(proxyRaw string) string {
	trimmed := strings.TrimSpace(proxyRaw)
	if len(trimmed) >= len("socks5://") && strings.EqualFold(trimmed[:len("socks5://")], "socks5://") {
		return "socks5h://" + trimmed[len("socks5://"):]
	}
	return trimmed
}
