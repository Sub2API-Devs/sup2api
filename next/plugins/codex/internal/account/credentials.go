// Package account implements Codex Hub account credentials, OAuth / device-code /
// direct-key authorization proxy routes, two-way lifecycle synchronization,
// quota parsing, rate-limit reset credits, automation policies/shields, and
// upstream error classification.
package account

import (
	"cmp"
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// TypeDevice and TypeOAuth are the Codex plugin account types.
	TypeDevice = "codex_device"
	TypeOAuth  = "codex_oauth"

	// MaskedSecret is the placeholder core sends back for unchanged stored secrets.
	MaskedSecret = "******"

	subscriptionUntilField    = "subscription_active_until"
	subscriptionVerifiedField = "subscription_verified_at"
	remoteAccountIDField      = "remote_account_id"
	expiresAtField            = "expires_at"
	installationIDField       = "installation_id"
	pinUAVersionField         = "pin_user_agent_version"
)

var (
	knownCredentialKeys = []string{
		"account_api_key",
		remoteAccountIDField,
		"email",
		"plan_type",
		"chatgpt_account_id",
		expiresAtField,
		subscriptionUntilField,
		subscriptionVerifiedField,
		installationIDField,
		"user_agent",
		"originator",
		pinUAVersionField,
	}
	optionalStringCredFields = []string{
		"email",
		"plan_type",
		subscriptionUntilField,
		"chatgpt_account_id",
		installationIDField,
		"user_agent",
		"originator",
	}
	obsolete08TokenKeys = []string{
		"access_token",
		"refresh_token",
		"id_token",
		"frozen_user_agent",
	}
)

// KnownAccountType reports whether typ is one of the Codex plugin's account types.
func KnownAccountType(typ string) bool {
	return typ == TypeDevice || typ == TypeOAuth
}

// Credentials is the Codex Hub account credential payload persisted in sub2api.
// Real OpenAI OAuth tokens and residential proxies stay encrypted inside codex-hub.
type Credentials struct {
	AccountAPIKey           string `json:"account_api_key"`
	RemoteAccountID         int64  `json:"remote_account_id,omitempty"`
	Email                   string `json:"email,omitempty"`
	PlanType                string `json:"plan_type,omitempty"`
	ChatGPTAccountID        string `json:"chatgpt_account_id,omitempty"`
	ExpiresAt               int64  `json:"expires_at,omitempty"`
	SubscriptionActiveUntil string `json:"subscription_active_until,omitempty"`
	SubscriptionVerifiedAt  int64  `json:"subscription_verified_at,omitempty"`
	InstallationID          string `json:"installation_id,omitempty"`
	UserAgent               string `json:"user_agent,omitempty"`
	Originator              string `json:"originator,omitempty"`
	PinUserAgentVersion     bool   `json:"pin_user_agent_version,omitempty"`
}

type rawCredentialsWire struct {
	AccountAPIKey          string          `json:"account_api_key"`
	HubAPIKey              string          `json:"hub_api_key"`
	RemoteAccountID        json.RawMessage `json:"remote_account_id"`
	Email                  string          `json:"email"`
	PlanType               string          `json:"plan_type"`
	ChatGPTAccountID       string          `json:"chatgpt_account_id"`
	ExpiresAt              json.RawMessage `json:"expires_at"`
	SubscriptionActive     string          `json:"subscription_active_until"`
	SubscriptionVerifiedAt json.RawMessage `json:"subscription_verified_at"`
	InstallationID         string          `json:"installation_id"`
	UserAgent              string          `json:"user_agent"`
	Originator             string          `json:"originator"`
	PinUserAgentVersion    bool            `json:"pin_user_agent_version"`
}

// ParseCredentials parses stored account credentials JSON, trimming string fields
// and canonicalizing PlanType, UUIDv4 installation_id, and timestamps.
func ParseCredentials(raw string) (Credentials, error) {
	if strings.TrimSpace(raw) == "" {
		return Credentials{}, nil
	}
	var wire rawCredentialsWire
	err := json.Unmarshal([]byte(raw), &wire)
	remID, _ := parseFlexibleNonNegInt64(wire.RemoteAccountID)
	verAt, _ := parseFlexibleUnixSeconds(wire.SubscriptionVerifiedAt)
	expAt, _ := parseFlexibleUnixMillis(wire.ExpiresAt)
	instID := strings.TrimSpace(wire.InstallationID)
	if b, ver, ok := codexprim.ParseUUIDBytes(instID); ok && ver == 4 {
		instID = codexprim.FormatUUID(b)
	}
	c := Credentials{
		AccountAPIKey:           cmp.Or(strings.TrimSpace(wire.AccountAPIKey), strings.TrimSpace(wire.HubAPIKey)),
		RemoteAccountID:         remID,
		Email:                   strings.TrimSpace(wire.Email),
		PlanType:                codexprim.NormalizePlanType(wire.PlanType),
		ChatGPTAccountID:        strings.TrimSpace(wire.ChatGPTAccountID),
		ExpiresAt:               expAt,
		SubscriptionActiveUntil: NormalizeSubscriptionTime(wire.SubscriptionActive),
		SubscriptionVerifiedAt:  verAt,
		InstallationID:          instID,
		UserAgent:               strings.TrimSpace(wire.UserAgent),
		Originator:              strings.TrimSpace(wire.Originator),
		PinUserAgentVersion:     wire.PinUserAgentVersion,
	}
	return c, err
}

// AccountCredentials validates acc's type and parses its usable account_api_key credentials.
func AccountCredentials(acc *pluginv1.Account) (Credentials, error) {
	if typ := acc.GetType(); !KnownAccountType(typ) {
		return Credentials{}, status.Errorf(codes.FailedPrecondition, "account %d: unsupported account type %q", acc.GetId(), typ)
	}
	c, err := ParseCredentials(acc.GetCredentialsJson())
	if err != nil {
		return c, status.Errorf(codes.InvalidArgument, "account %d: parse credentials: %v", acc.GetId(), err)
	}
	if c.AccountAPIKey == "" {
		return c, status.Errorf(codes.FailedPrecondition, "account %d has no account_api_key; authorize or bind a Codex Hub key first / 账号没有 account_api_key，请先完成授权或绑定密钥", acc.GetId())
	}
	return c, nil
}

// ResolveHubBaseURL returns the normalized Codex Hub base URL from plugin settings.
func ResolveHubBaseURL(settings *persona.Settings) (string, error) {
	if settings != nil && strings.TrimSpace(settings.HubBaseURL) != "" {
		norm, err := persona.NormalizeBaseURL(settings.HubBaseURL)
		if err != nil {
			return "", status.Errorf(codes.InvalidArgument, "invalid hub_base_url in plugin settings: %v", err)
		}
		if norm != "" {
			return norm, nil
		}
	}
	return "", status.Error(codes.FailedPrecondition, "codex-hub base URL is not configured in plugin settings / 未在插件设置中配置 Codex Hub 服务地址")
}

// ValidateCredentials checks submitted account credentials & settings and normalizes
// local storage down to thin binding ({"account_api_key","remote_account_id"} and "{}").
func ValidateCredentials(in *pluginv1.ValidateCredentialsRequest) *pluginv1.ValidateCredentialsResponse {
	return (*Service)(nil).ValidateAndPushCredentials(context.Background(), in)
}

type credMap map[string]any

func (m credMap) migrateLegacyCredentialFields() bool {
	changed := false
	if legacyKey, hasHubKey := m["hub_api_key"]; hasHubKey {
		curAK, _ := m["account_api_key"].(string)
		if strings.TrimSpace(curAK) == "" {
			m["account_api_key"] = legacyKey
		}
		delete(m, "hub_api_key")
		changed = true
	}
	for _, k := range obsolete08TokenKeys {
		if _, present := m[k]; present {
			delete(m, k)
			changed = true
		}
	}
	return changed
}

func (m credMap) str(k string) (string, bool) {
	v, present := m[k]
	if !present || v == nil {
		return "", true
	}
	s, ok := v.(string)
	return s, ok
}

func (m credMap) trimStrings() bool {
	changed := false
	for k, v := range m {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != s {
			m[k] = strings.TrimSpace(s)
			changed = true
		}
	}
	return changed
}

func (m credMap) checkStrings() *pluginv1.ValidateCredentialsResponse {
	ak, ok := m.str("account_api_key")
	if !ok {
		return invalidCredField("account_api_key", "pattern", "account_api_key must be a string / account_api_key 必须是字符串")
	}
	if ak == "" {
		return invalidCredField("account_api_key", "required", "account_api_key is required: authorize or bind a Codex Hub key first / 请先完成授权或绑定 Codex Hub 单号密钥")
	}
	if !codexprim.IsValidHeaderValue(ak) || strings.ContainsAny(ak, " \t\r\n") {
		return invalidCredField("account_api_key", "pattern", "account_api_key must not contain spaces or control characters / account_api_key 不能包含空格或控制字符")
	}
	for _, k := range optionalStringCredFields {
		v, ok := m.str(k)
		if !ok {
			return invalidCredField(k, "pattern", k+" must be a string / "+k+" 必须是字符串")
		}
		if !codexprim.IsValidHeaderValue(v) {
			return invalidCredField(k, "pattern", k+" must not contain control characters / "+k+" 不能包含控制字符")
		}
		if k == subscriptionUntilField && v != "" && NormalizeSubscriptionTime(v) == "" {
			return invalidCredField(k, "pattern", k+" must be an RFC 3339 time / "+k+" 必须是 RFC 3339 时间")
		}
		if k == installationIDField && v != "" && !codexprim.IsUUIDv4(v) {
			return invalidCredField(k, "pattern", "installation_id must be a valid UUID v4 / installation_id 必须是合法的 UUID v4")
		}
	}
	return nil
}

func (m credMap) checkAndNormalizePinField() (bool, *pluginv1.ValidateCredentialsResponse) {
	raw, present := m[pinUAVersionField]
	if !present {
		return false, nil
	}
	if raw == nil {
		delete(m, pinUAVersionField)
		return true, nil
	}
	if _, ok := raw.(bool); !ok {
		return false, invalidCredField(pinUAVersionField, "type", "pin_user_agent_version must be a boolean / pin_user_agent_version 必须是布尔值")
	}
	return false, nil
}

func (m credMap) normalizeInstallationIDField() bool {
	cur, ok := m.str(installationIDField)
	if !ok || cur == "" {
		return false
	}
	b, ver, valid := codexprim.ParseUUIDBytes(cur)
	if !valid || ver != 4 {
		return false
	}
	canon := codexprim.FormatUUID(b)
	if canon == cur {
		return false
	}
	m[installationIDField] = canon
	return true
}

func (m credMap) normalizeNumericAndTimestampFields() (bool, *pluginv1.ValidateCredentialsResponse) {
	changed := false
	if mod, bad := normalizeMapNonNegInt(m, remoteAccountIDField); bad != nil {
		return false, bad
	} else if mod {
		changed = true
	}
	if mod, bad := normalizeMapUnixTime(m, subscriptionVerifiedField); bad != nil {
		return false, bad
	} else if mod {
		changed = true
	}
	if mod, bad := normalizeMapUnixMillis(m, expiresAtField); bad != nil {
		return false, bad
	} else if mod {
		changed = true
	}
	return changed, nil
}

var (
	urlUserinfoRE        = regexp.MustCompile(`(?i)\b((?:https?|socks5h?)://)[^/?#\s"'<>()\[\]]+@`)
	encodedURLUserinfoRE = regexp.MustCompile(`(?i)\b((?:https?|socks5h?)%3A%2F%2F)[^/\s"'&<>@]+?%40`)
)

// RedactSecrets scrubs URL userinfo credentials (scheme://***@host) and replaces
// any non-empty secret value in msg with "[REDACTED]".
func RedactSecrets(msg string, secrets ...string) string {
	if msg == "" {
		return ""
	}
	out := urlUserinfoRE.ReplaceAllString(msg, "${1}***@")
	out = encodedURLUserinfoRE.ReplaceAllString(out, "${1}***%40")
	for _, sec := range secrets {
		out = redactSingleSecret(out, sec)
	}
	return out
}

func redactSingleSecret(msg, sec string) string {
	trimmed := strings.TrimSpace(sec)
	if len(trimmed) < 4 || trimmed == MaskedSecret {
		return msg
	}
	out := strings.ReplaceAll(msg, trimmed, "[REDACTED]")
	if escaped := url.QueryEscape(trimmed); escaped != trimmed {
		out = strings.ReplaceAll(out, escaped, "[REDACTED]")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.User == nil {
		return out
	}
	if _, hasPass := u.User.Password(); hasPass && len(u.User.String()) >= 4 {
		out = strings.ReplaceAll(out, u.User.String(), "[REDACTED]")
	}
	return out
}
