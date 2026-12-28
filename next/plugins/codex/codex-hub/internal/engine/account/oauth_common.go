package account

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
	"time"
)

const (
	// KVDeviceNamespace and KVCodexNamespace are login session KV namespaces.
	KVDeviceNamespace = "device_session"
	KVCodexNamespace  = "codex_session"
)

// PollLockName returns the hashed lock name for a device-code session.
func PollLockName(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return "device_poll:" + hex.EncodeToString(sum[:16])
}

// FormPair is one key-value entry in an ordered application/x-www-form-urlencoded body.
type FormPair struct {
	Key string
	Val string
}

// EncodeOrderedForm encodes pairs in exact declaration order.
func EncodeOrderedForm(pairs []FormPair) []byte {
	var sb strings.Builder
	for i, kv := range pairs {
		if i > 0 {
			sb.WriteByte('&')
		}
		sb.WriteString(url.QueryEscape(kv.Key))
		sb.WriteByte('=')
		sb.WriteString(url.QueryEscape(kv.Val))
	}
	return []byte(sb.String())
}

// TokenResponse is the JSON payload returned by auth.openai.com/oauth/token.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

func tokenExpiresAt(tr TokenResponse, now time.Time) int64 {
	if tr.ExpiresIn > 0 {
		return now.Unix() + tr.ExpiresIn
	}
	return TokenExpiry(tr.AccessToken)
}
