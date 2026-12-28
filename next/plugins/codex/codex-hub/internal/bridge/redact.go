package bridge

import "regexp"

var (
	bridgePlainUserinfoRE   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s@"']+@`)
	bridgeEncodedUserinfoRE = regexp.MustCompile(`(?i)(?:https?|socks5h?|redis|rediss|postgres(?:ql)?)%3A%2F%2F[^\s"'&<>/]+?%40`)
	bridgeHubKeyRE          = regexp.MustCompile(`\b(?:cxh_adm|cxh_ak|s2h)_[A-Za-z0-9_-]{8,}\b`)
	bridgeJWTRE             = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.(?:[A-Za-z0-9_-]+\b)?`)
	bridgeRefreshTokenRE    = regexp.MustCompile(`\brt_[A-Za-z0-9._-]{8,}\b`)
	bridgePasswordKVRE      = regexp.MustCompile(`(?i)\bpassword=[^\s&"']+`)
	bridgeBearerTokenRE     = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	bridgeEnvTokenRE        = regexp.MustCompile(`(?i)\bSUB2API_CODEX_BRIDGE_TOKEN=[^\s&"']+`)
)

func redactStderrLine(s string) string {
	if s == "" {
		return ""
	}
	s = bridgePlainUserinfoRE.ReplaceAllString(s, "${1}[redacted]@")
	s = bridgeEncodedUserinfoRE.ReplaceAllString(s, "[redacted]@")
	s = bridgeHubKeyRE.ReplaceAllString(s, "[redacted-key]")
	s = bridgeJWTRE.ReplaceAllString(s, "[redacted-jwt]")
	s = bridgeRefreshTokenRE.ReplaceAllString(s, "[redacted-rt]")
	s = bridgePasswordKVRE.ReplaceAllString(s, "password=[redacted]")
	s = bridgeEnvTokenRE.ReplaceAllString(s, "SUB2API_CODEX_BRIDGE_TOKEN=[redacted]")
	s = bridgeBearerTokenRE.ReplaceAllString(s, "Bearer [redacted]")
	return s
}
