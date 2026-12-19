package core

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

// ProxyPasswordMask is the fixed middle mask used in partially masked proxy
// passwords (CONTRACTS §15.4).
const ProxyPasswordMask = "****"

// ProxyPasswordAAD is the AEAD additional data for proxies.password_enc.
var ProxyPasswordAAD = []byte("proxy")

// MaskProxyPassword returns an irreversible partial mask of pw so operators
// can tell different proxy credentials under the same host:port apart without
// exposing the full secret:
//   - empty -> ""
//   - <= 4 runes -> "****"
//   - 5..7 runes -> 1 leading + "****" + 1 trailing
//   - 8..11 runes -> 2 leading + "****" + 2 trailing
//   - >= 12 runes -> 3 leading + "****" + 3 trailing
func MaskProxyPassword(pw string) string {
	if pw == "" {
		return ""
	}
	r := []rune(pw)
	n := len(r)
	var keep int
	switch {
	case n <= 4:
		return ProxyPasswordMask
	case n <= 7:
		keep = 1
	case n <= 11:
		keep = 2
	default:
		keep = 3
	}
	return string(r[:keep]) + ProxyPasswordMask + string(r[n-keep:])
}

// FormatMaskedProxyURL formats a proxy display URL
// (protocol://[user[:maskedPass]@]host:port), omitting the userinfo section
// altogether when both username and passwordMasked are empty.
func FormatMaskedProxyURL(protocol, host string, port int, username, passwordMasked string) string {
	return FormatMaskedProxyHostPort(protocol, net.JoinHostPort(host, strconv.Itoa(port)), username, passwordMasked)
}

// FormatMaskedProxyHostPort is FormatMaskedProxyURL when host:port is already
// joined. Userinfo characters are URL-escaped as in reveal-url while keeping
// ProxyPasswordMask ("****") literal.
func FormatMaskedProxyHostPort(protocol, hostPort, username, passwordMasked string) string {
	base := protocol + "://"
	if username == "" && passwordMasked == "" {
		return base + hostPort
	}
	userEnc := url.User(username).String()
	if passwordMasked == "" {
		return base + userEnc + "@" + hostPort
	}
	var passEnc string
	if idx := strings.Index(passwordMasked, ProxyPasswordMask); idx >= 0 {
		prefix := passwordMasked[:idx]
		suffix := passwordMasked[idx+len(ProxyPasswordMask):]
		passEnc = url.User(prefix).String() + ProxyPasswordMask + url.User(suffix).String()
	} else {
		passEnc = url.User(passwordMasked).String()
	}
	return base + userEnc + ":" + passEnc + "@" + hostPort
}

// ParseProxyURL parses a proxy URL such as socks5://user:pass@host:1080 into
// a ProxySpec (CONTRACTS §21.4). It lives in core so that the account module
// can accept proxy_url without importing the proxy module: the scheme must be
// http, https, socks5 or socks5h; host (lower-case, IPv6 brackets removed) and
// port (1-65535) are required; user info is URL-decoded; a path other than "/",
// a query or a fragment is rejected. The result also passes the field rules of
// POST /proxies (§15.4). Errors are invalid_argument with
// details.fields[{field:"proxy_url", code:"invalid"}]; their messages never
// echo the input, which may contain a password.
func ParseProxyURL(raw string) (ProxySpec, error) {
	fail := func(reason string) (ProxySpec, error) {
		return ProxySpec{}, InvalidFields(FieldError{
			Field: "proxy_url", Code: "invalid", Message: "invalid proxy URL: " + reason,
		})
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fail("empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		// url.Error quotes the whole URL: never pass it on.
		return fail("malformed")
	}
	if u.Opaque != "" {
		return fail("malformed")
	}
	var spec ProxySpec
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
		spec.Protocol = strings.ToLower(u.Scheme)
	default:
		return fail("scheme must be http, https, socks5 or socks5h")
	}
	spec.Host = strings.ToLower(u.Hostname())
	if spec.Host == "" {
		return fail("missing host")
	}
	if len(spec.Host) > 255 || strings.ContainsAny(spec.Host, "/?#@ \t") {
		return fail("invalid host")
	}
	port := u.Port()
	if port == "" {
		return fail("missing port")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fail("port must be 1-65535")
	}
	spec.Port = n
	if u.Path != "" && u.Path != "/" || u.RawPath != "" && u.RawPath != "/" {
		return fail("path is not allowed")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return fail("query is not allowed")
	}
	if u.Fragment != "" || u.RawFragment != "" {
		return fail("fragment is not allowed")
	}
	if u.User != nil {
		spec.Username = u.User.Username()
		spec.Password, _ = u.User.Password()
	}
	if len(spec.Username) > 255 {
		return fail("username is too long")
	}
	if len(spec.Password) > 1024 {
		return fail("password is too long")
	}
	return spec, nil
}
