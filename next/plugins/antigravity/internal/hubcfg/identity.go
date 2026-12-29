// Package hubcfg defines the shared Antigravity Hub identity constants and
// connection/remote settings schemas for the antigravity thin plugin.
package hubcfg

import (
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// HubIdentity distinguishes antigravity-hub from other hubs across gateway
// headers, signatures, bindings, and error sanitization.
var HubIdentity = subhubclient.Identity{
	PluginKey:        "antigravity",
	HubDisplayName:   "Antigravity Hub",
	AdminKeyPrefix:   "agh_adm_",
	AccountKeyPrefix: "agh_ak_",
	HeaderPrefix:     "X-Antigravity-Hub-",
	GatewaySigV1Tag:  "",
	GatewaySigV2Tag:  "antigravity-hub-gw-v2",
}

// Response headers returned by antigravity-hub on GET /api/v1/account/usage.
const (
	HeaderHubRemoteAccountID = "X-Antigravity-Hub-Remote-Account-Id"
	HeaderHubEmail           = "X-Antigravity-Hub-Email"
	HeaderHubPlanType        = "X-Antigravity-Hub-Plan-Type"
)

// NormalizeBaseURL validates and normalizes an Antigravity Hub base URL.
func NormalizeBaseURL(raw string) (string, error) {
	return subhubclient.NormalizeBaseURL(raw)
}

// IsValidHeaderValue reports whether v can be carried safely in an HTTP header
// value (no CR/LF or control characters).
func IsValidHeaderValue(v string) bool {
	if v == "" {
		return true
	}
	if strings.ContainsAny(v, "\r\n\x00") {
		return false
	}
	return protocol.ValidHeader("x-antigravity-check", v)
}

// IsValidSecretToken reports whether s is a non-empty token without whitespace
// or control characters.
func IsValidSecretToken(s string) bool {
	return s != "" && !strings.ContainsAny(s, " \t\r\n\x00") && protocol.ValidHeader("authorization", s)
}

// LookupHeaderCI reads a header value case-insensitively.
func LookupHeaderCI(headers map[string]string, target string) string {
	for k, v := range headers {
		if strings.EqualFold(k, target) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
