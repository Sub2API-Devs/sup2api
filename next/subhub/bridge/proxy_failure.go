package bridge

import "strings"

// IsProxyFailure reports whether a transport error happened on the way to the upstream, at the account's proxy, rather
// than at the upstream itself. Connections are made through the proxy, so a failed connect counts. upstreamHosts are
// host names that would look like a proxy's.
func IsProxyFailure(err error, upstreamHosts ...string) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, host := range upstreamHosts {
		text = strings.ReplaceAll(text, host, "")
	}
	for _, sign := range []string{"connect failed:", "proxy", "socks", "restricted_network"} {
		if strings.Contains(text, sign) {
			return true
		}
	}
	return false
}
