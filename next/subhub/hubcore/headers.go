package hubcore

import "strings"

// IsHopByHopHeader reports whether a header belongs to one connection (RFC 9110) and must not be relayed.
func IsHopByHopHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	return false
}
