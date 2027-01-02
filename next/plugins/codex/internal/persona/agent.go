package persona

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

const (
	// MaxHubURLChars and MaxHubKeyChars bound operator-configured Hub connection fields.
	MaxHubURLChars = 512
	MaxHubKeyChars = 512
)

// Settings holds validated Codex 0.9.1 plugin settings (Hub connection plus full
// 0.8.15 wire-simulation, pool, WebSocket, telemetry, rectification, and automation fields).
type Settings struct {
	HubBaseURL              string  `json:"hub_base_url"`
	HubAPIKey               string  `json:"hub_api_key"`
	UserAgent               string  `json:"user_agent"`
	Originator              string  `json:"originator"`
	SessionPoolSize         int     `json:"session_pool_size"`
	SessionTTLMinutes       int     `json:"session_ttl_minutes"`
	TurnPoolSize            int     `json:"turn_pool_size"`
	TurnTTLMinutes          int     `json:"turn_ttl_minutes"`
	NativeWebSocketEnabled  *bool   `json:"native_websocket_enabled,omitempty"`
	WSMaxConnections        int     `json:"ws_max_connections"`
	TelemetryEnabled        bool    `json:"telemetry_enabled"`
	EncryptedRectifyEnabled bool    `json:"encrypted_rectify_enabled"`
	AutoResetEnabled        bool    `json:"auto_reset_enabled"`
	AutoResetThresholdDir   string  `json:"auto_reset_threshold_dir"`
	AutoResetDays           float64 `json:"auto_reset_days"`
	AutoCreditsEnabled      bool    `json:"auto_credits_enabled"`
	// RequireProxy is nil for a codex-hub older than the setting, which refuses to be sent it.
	RequireProxy *bool `json:"require_proxy,omitempty"`
	// Timezone is codexprim.TimezoneServer or an IANA name, "" for a codex-hub older than the setting. ServerTimezone is
	// what TimezoneServer stands for there; it only comes from codex-hub.
	Timezone       string `json:"timezone,omitempty"`
	ServerTimezone string `json:"-"`
}

// DefaultSettings returns a new Settings populated with built-in 0.8.15 / 0.9.1 defaults.
func DefaultSettings() *Settings {
	wsOn := true
	return &Settings{
		UserAgent:               DefaultUserAgent,
		Originator:              DefaultOriginator,
		SessionPoolSize:         codexprim.DefaultSessionPoolSize,
		SessionTTLMinutes:       codexprim.DefaultSessionTTLMinutes,
		TurnPoolSize:            codexprim.DefaultTurnPoolSize,
		TurnTTLMinutes:          codexprim.DefaultTurnTTLMinutes,
		NativeWebSocketEnabled:  &wsOn,
		WSMaxConnections:        codexprim.DefaultWSMaxConnections,
		EncryptedRectifyEnabled: true,
		AutoResetThresholdDir:   ThresholdDirGTE,
		AutoResetDays:           DefaultAutoResetDays,
	}
}

// EffectiveNativeWebSocket reports whether native Responses WebSocket forwarding is enabled.
func (s *Settings) EffectiveNativeWebSocket() bool {
	return s == nil || s.NativeWebSocketEnabled == nil || *s.NativeWebSocketEnabled
}

// EffectiveTelemetryEnabled reports whether client telemetry simulation is enabled.
func (s *Settings) EffectiveTelemetryEnabled() bool {
	return s != nil && s.TelemetryEnabled
}

// EffectiveEncryptedRectifyEnabled reports whether encrypted content rectification is enabled.
func (s *Settings) EffectiveEncryptedRectifyEnabled() bool {
	return s == nil || s.EncryptedRectifyEnabled
}

// EffectiveRequireProxy reports whether accounts without a proxy may not connect at all.
func (s *Settings) EffectiveRequireProxy() bool {
	return s != nil && s.RequireProxy != nil && *s.RequireProxy
}

// EffectiveWSMaxConnections returns the effective per-account WebSocket connection cap.
func (s *Settings) EffectiveWSMaxConnections() int {
	if s == nil || s.WSMaxConnections < 1 {
		return codexprim.DefaultWSMaxConnections
	}
	return min(s.WSMaxConnections, codexprim.MaxWSMaxConnections)
}

// SessionPoolValues returns the effective session pool size and TTL in minutes.
func (s *Settings) SessionPoolValues() (poolSize, ttlMinutes int) {
	if s == nil {
		return codexprim.DefaultSessionPoolSize, codexprim.DefaultSessionTTLMinutes
	}
	ttl := s.SessionTTLMinutes
	if ttl < codexprim.MinSessionTTLMinutes {
		ttl = codexprim.DefaultSessionTTLMinutes
	}
	return max(min(s.SessionPoolSize, codexprim.MaxSessionPoolSize), 0), min(ttl, codexprim.MaxSessionTTLMinutes)
}

// TurnPoolValues returns the effective root-turn pool size and TTL in minutes.
func (s *Settings) TurnPoolValues() (poolSize, ttlMinutes int) {
	if s == nil {
		return codexprim.DefaultTurnPoolSize, codexprim.DefaultTurnTTLMinutes
	}
	ttl := s.TurnTTLMinutes
	if ttl < codexprim.MinTurnTTLMinutes {
		ttl = codexprim.DefaultTurnTTLMinutes
	}
	return max(min(s.TurnPoolSize, codexprim.MaxTurnPoolSize), 0), min(ttl, codexprim.MaxTurnTTLMinutes)
}

// ResolveDefaultAgent returns the effective default (User-Agent, Originator) pair for accounts without overrides.
func (s *Settings) ResolveDefaultAgent() Agent {
	var ua, orig string
	if s != nil {
		ua, orig = s.UserAgent, s.Originator
	}
	return ResolveAgent("", "", false, ua, orig)
}

// HubSettingsPayload builds the JSON body sent to PUT <hub>/api/v1/settings.
func (s *Settings) HubSettingsPayload() map[string]any {
	cur := s
	if cur == nil {
		cur = DefaultSettings()
	}
	sSize, sTTL := cur.SessionPoolValues()
	tSize, tTTL := cur.TurnPoolValues()
	wsOn := cur.EffectiveNativeWebSocket()
	out := map[string]any{
		"user_agent":                cur.UserAgent,
		"originator":                cur.Originator,
		"session_pool_size":         sSize,
		"session_ttl_minutes":       sTTL,
		"turn_pool_size":            tSize,
		"turn_ttl_minutes":          tTTL,
		"native_websocket_enabled":  wsOn,
		"native_websocket":          wsOn,
		"ws_max_connections":        cur.EffectiveWSMaxConnections(),
		"telemetry_enabled":         cur.EffectiveTelemetryEnabled(),
		"encrypted_rectify_enabled": cur.EffectiveEncryptedRectifyEnabled(),
		"auto_reset_enabled":        cur.EffectiveAutoResetEnabled(),
		"auto_reset_threshold_dir":  cur.EffectiveAutoResetThresholdDir(),
		"auto_reset_days":           cur.EffectiveAutoResetDays(),
		"auto_credits_enabled":      cur.EffectiveAutoCreditsEnabled(),
	}
	if cur.RequireProxy != nil {
		out["require_proxy"] = *cur.RequireProxy
	}
	if cur.Timezone != "" {
		out["timezone"] = cur.Timezone
	}
	return out
}

// SettingsRules defines the server-side fieldcheck schema for Codex 0.9.1 plugin settings.
var SettingsRules = fieldcheck.Fields{
	"hub_base_url":              fieldcheck.String().MaxLen(MaxHubURLChars),
	"hub_api_key":               fieldcheck.String().MaxLen(MaxHubKeyChars),
	"user_agent":                fieldcheck.String(),
	"originator":                fieldcheck.String(),
	"session_pool_size":         fieldcheck.Integer().Range(0, codexprim.MaxSessionPoolSize),
	"session_ttl_minutes":       fieldcheck.Integer().Range(codexprim.MinSessionTTLMinutes, codexprim.MaxSessionTTLMinutes),
	"turn_pool_size":            fieldcheck.Integer().Range(0, codexprim.MaxTurnPoolSize),
	"turn_ttl_minutes":          fieldcheck.Integer().Range(codexprim.MinTurnTTLMinutes, codexprim.MaxTurnTTLMinutes),
	"native_websocket_enabled":  fieldcheck.Bool(),
	"native_websocket":          fieldcheck.Bool(),
	"ws_max_connections":        fieldcheck.Integer().Range(1, codexprim.MaxWSMaxConnections),
	"telemetry_enabled":         fieldcheck.Bool(),
	"encrypted_rectify_enabled": fieldcheck.Bool(),
	"auto_reset_enabled":        fieldcheck.Bool(),
	"auto_reset_threshold_dir":  fieldcheck.String().OneOf("", ThresholdDirGTE, ThresholdDirLTE),
	"auto_reset_days":           fieldcheck.Number().Range(0, MaxAutoResetDays),
	"auto_credits_enabled":      fieldcheck.Bool(),
	"require_proxy":             fieldcheck.Bool(),
	"timezone":                  fieldcheck.String(),
}

// ParseSubmittedSettings is ParseAndValidateSettings for settings an administrator submits: they
// may leave the client identity out, but not empty it. Stored settings of earlier versions may.
func ParseSubmittedSettings(rawJSON []byte) (*Settings, json.RawMessage, error) {
	s, norm, err := ParseAndValidateSettings(rawJSON)
	if err != nil {
		return nil, nil, err
	}
	if s.UserAgent == "" {
		return nil, nil, fieldcheck.Check(nil).Add("user_agent", "required", "user_agent is required / user_agent 不能为空").Err()
	}
	return s, norm, nil
}

func migrateLegacy08Settings(m map[string]any) bool {
	legacyWS, ok := m["native_websocket"]
	if !ok {
		return false
	}
	if _, hasNew := m["native_websocket_enabled"]; !hasNew {
		m["native_websocket_enabled"] = legacyWS
	}
	delete(m, "native_websocket")
	return true
}

// ParseAndValidateSettings validates rawJSON against SettingsRules, normalizes
// hub_base_url, maps legacy native_websocket -> native_websocket_enabled while
// preserving all 0.8.15 settings fields, trims strings, and returns normalized JSON when modified.
func ParseAndValidateSettings(rawJSON []byte) (*Settings, json.RawMessage, error) {
	invalidJSON := func() error {
		return fieldcheck.Check(nil).Add("", "invalid_json", "settings must be a JSON object / 设置必须是 JSON 对象").Err()
	}
	raw := bytes.TrimSpace(rawJSON)
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, nil, invalidJSON()
	}
	migrated := migrateLegacy08Settings(m)
	changed := trimMapStrings(m) || migrated
	if err := fieldcheck.Check(SettingsRules, m).Err(); err != nil {
		return nil, nil, err
	}
	urlChanged, err := validateAndNormalizeHubAndAgentFields(m)
	if err != nil {
		return nil, nil, err
	}
	changed = changed || urlChanged

	marshaled, err := json.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	s := DefaultSettings()
	if err := decodeSettingsStruct(marshaled, s, invalidJSON); err != nil {
		return nil, nil, err
	}
	if _, named := m["originator"]; !named && m["user_agent"] != nil {
		s.Originator = "" // follows the User-Agent, not the default one
	}
	autoChanged, err := applyAutomationSettings(s, m)
	if err != nil {
		return nil, nil, err
	}
	if !changed && !autoChanged {
		return s, nil, nil
	}
	norm, err := json.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	return s, norm, nil
}

func trimMapStrings(m map[string]any) bool {
	changed := false
	for k, v := range m {
		if str, ok := v.(string); ok {
			if clean := strings.TrimSpace(str); clean != str {
				m[k] = clean
				changed = true
			}
		}
	}
	return changed
}

func validateAndNormalizeHubAndAgentFields(m map[string]any) (bool, error) {
	changed := false
	if rawURL, ok := m["hub_base_url"].(string); ok {
		normURL, err := NormalizeBaseURL(rawURL)
		if err != nil {
			return false, fieldcheck.Check(nil).Add("hub_base_url", "invalid_url", err.Error()).Err()
		}
		if normURL != rawURL {
			m["hub_base_url"] = normURL
			changed = true
		}
	}
	if key, ok := m["hub_api_key"].(string); ok {
		if !codexprim.IsValidHeaderValue(key) || strings.ContainsAny(key, " \t\r\n") {
			msg := "hub_api_key must not contain spaces or control characters / hub_api_key 不能包含空格或控制字符"
			return false, fieldcheck.Check(nil).Add("hub_api_key", "pattern", msg).Err()
		}
	}
	for _, k := range []string{"user_agent", "originator"} {
		if str, ok := m[k].(string); ok && !codexprim.IsValidHeaderValue(str) {
			msg := k + " must not contain control characters / " + k + " 不能包含控制字符"
			return false, fieldcheck.Check(nil).Add(k, "pattern", msg).Err()
		}
	}
	if tz, ok := m["timezone"].(string); ok && !codexprim.ValidHubTimezone(tz) {
		msg := "timezone must be server or an IANA time zone name such as Asia/Shanghai / timezone 必须是 server 或 IANA 时区名，例如 Asia/Shanghai"
		return false, fieldcheck.Check(nil).Add("timezone", "enum", msg).Err()
	}
	return changed, nil
}

func decodeSettingsStruct(raw []byte, s *Settings, invalidJSON func() error) error {
	err := json.Unmarshal(raw, s)
	if err == nil {
		return nil
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) && te.Field != "" {
		p := strings.ReplaceAll(te.Field, ".", "/")
		msg := fmt.Sprintf("%s cannot be stored as %s (%s) / %s 的值无法存为 %s", p, te.Type, te.Value, p, te.Type)
		return fieldcheck.Check(nil).Add(p, "type", msg).Err()
	}
	return invalidJSON()
}
