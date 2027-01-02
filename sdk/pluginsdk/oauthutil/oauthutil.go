// Package oauthutil provides shared OAuth 2.0 PKCE, token-error classification,
// and unverified JWT identity-claim helpers for platform plugins.
package oauthutil

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

var defaultTerminalRefreshCodes = map[string]bool{
	"invalid_grant":             true,
	"invalid_refresh_token":     true,
	"token_expired":             true,
	"refresh_token_expired":     true,
	"refresh_token_invalidated": true,
	"refresh_token_reused":      true,
}

// RandomToken returns n cryptographically random bytes encoded as base64url
// without padding.
func RandomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// PKCEChallenge computes the RFC 7636 S256 code_challenge for verifier.
func PKCEChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// IsTerminalRefreshCode reports whether code indicates a permanently invalid
// refresh token requiring re-authorization.
func IsTerminalRefreshCode(code string) bool {
	return defaultTerminalRefreshCodes[strings.ToLower(strings.TrimSpace(code))]
}

// ExtractError extracts an OAuth error code and human-readable description from
// a JSON error body.
func ExtractError(body []byte) (code, desc string) {
	if !gjson.ValidBytes(body) {
		return "", ""
	}
	errVal := gjson.GetBytes(body, "error")
	switch {
	case errVal.IsObject():
		code = strings.TrimSpace(errVal.Get("code").String())
		if code == "" {
			code = strings.TrimSpace(errVal.Get("type").String())
		}
		desc = strings.TrimSpace(errVal.Get("message").String())
	default:
		code = strings.TrimSpace(errVal.String())
	}
	if d := strings.TrimSpace(gjson.GetBytes(body, "error_description").String()); d != "" {
		desc = d
	}
	if desc == "" {
		desc = strings.TrimSpace(gjson.GetBytes(body, "message").String())
	}
	return code, desc
}

// DecodeJWTClaims decodes the payload of a JWT without signature verification
// (for reading display metadata such as email or account ID from an upstream
// token already bound to the account).
func DecodeJWTClaims(jwt string) (map[string]any, bool) {
	parts := strings.Split(strings.TrimSpace(jwt), ".")
	if len(parts) != 3 {
		return nil, false
	}
	seg := strings.TrimRight(parts[1], "=")
	raw, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(seg)
		if err != nil {
			return nil, false
		}
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil || claims == nil {
		return nil, false
	}
	return claims, true
}

// ParseExpiresAt normalizes a numeric or string Unix timestamp into int64
// seconds (converting milliseconds > 1e11 to seconds).
func ParseExpiresAt(v any) (int64, bool) {
	var n int64
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Trunc(x) != x {
			return 0, false
		}
		n = int64(x)
	case json.Number:
		var err error
		n, err = x.Int64()
		if err != nil {
			f, ferr := x.Float64()
			if ferr != nil || math.Trunc(f) != f {
				return 0, false
			}
			n = int64(f)
		}
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		var err error
		n, err = strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, false
		}
	case int64:
		n = x
	case int:
		n = int64(x)
	default:
		return 0, false
	}
	if n <= 0 {
		return 0, false
	}
	if n > 100_000_000_000 {
		n /= 1000
	}
	return n, true
}
