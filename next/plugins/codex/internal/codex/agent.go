package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

// The client headers (User-Agent, originator) every request of an account
// sends to OpenAI: the upstream, the account test, the token refresh, the
// usage resets and the authorizations. Each is the account's own value
// (credentials user_agent / originator), else the plugin settings' value, else
// the built-in official Codex CLI identity (UserAgent, Originator); a
// User-Agent of the official shape is sent with OfficialVersion
// (withOfficialVersion). Untrusted client request headers are never echoed.

// agentFields are the credential fields of the account's own values.
var agentFields = []string{"user_agent", "originator"}

// agent is the User-Agent and originator one account sends.
type agent struct {
	UserAgent  string
	Originator string
}

// setHeaders writes a's headers into h as the authorization and refresh
// requests spell them ("User-Agent", "Originator") and returns h.
func (a agent) setHeaders(h map[string]string) map[string]string {
	h["User-Agent"] = a.UserAgent
	h["Originator"] = a.Originator
	return h
}

// agent resolves the client headers of the account with credentials c (for
// an authorization, the form's values).
func (p *Plugin) agent(c credentials) agent {
	s := p.settings.Load()
	ua := withOfficialVersion(cmp.Or(explicitUserAgent(c.UserAgent), explicitUserAgent(s.UserAgent), UserAgent))
	return agent{
		UserAgent:  ua,
		Originator: cmp.Or(explicitOriginator(c.Originator, ua), explicitOriginator(s.Originator, ua), Originator),
	}
}

// explicitUserAgent and explicitOriginator read a stored value; one equal to
// the plugin's former default (before it emulated the official TUI: the
// codex_cli_rs User-Agent this host generated, originator codex_cli_rs)
// counts as unset and follows the current default. The originator stays
// codex_cli_rs when the User-Agent in use still names it (an operator's
// codex_cli_rs preset), so the two never disagree. Read time only: the stored
// value is left as it is (CONTRACTS §36.4).
func explicitUserAgent(v string) string {
	if isLegacyDefaultUserAgent(v) {
		return ""
	}
	return v
}

func explicitOriginator(v, userAgent string) string {
	if strings.TrimSpace(v) == LegacyOriginator && !strings.HasPrefix(userAgent, LegacyOriginator+"/") {
		return ""
	}
	return v
}

const (
	defaultSessionPoolSize   = 4
	maxSessionPoolSize       = 64
	defaultSessionTTLMinutes = 240
	minSessionTTLMinutes     = 5
	maxSessionTTLMinutes     = 1440

	defaultTurnPoolSize   = 5
	defaultTurnTTLMinutes = 10
	minTurnTTLMinutes     = 1

	// defaultWSMaxConnections is the default cap on one account's concurrent
	// upstream WebSocket connections (design D9), enforced by
	// sub2api-codex-cli; maxWSMaxConnections matches its default overall
	// connection cap.
	defaultWSMaxConnections = 8
	maxWSMaxConnections     = 1024
)

// Settings are the plugin settings: the client headers of the accounts that
// set none ("" for the built-in official Codex CLI values), per-account
// session and root-turn pool convergence parameters, and the native
// Responses WebSocket switch with its per-account upstream connection cap.
type Settings struct {
	UserAgent         string `json:"user_agent"`
	Originator        string `json:"originator"`
	SessionPoolSize   int    `json:"session_pool_size"`
	SessionTTLMinutes int    `json:"session_ttl_minutes"`
	TurnPoolSize      int    `json:"turn_pool_size"`
	TurnTTLMinutes    int    `json:"turn_ttl_minutes"`
	// NativeWebSocket (default on) declares native Responses WebSocket to
	// the core when the helper supports it; off, the core serves WebSocket
	// clients through its HTTP bridge as before 0.6.0.
	NativeWebSocket bool `json:"native_websocket"`
	// WSMaxConnections caps one account's concurrent upstream WebSocket
	// connections (sent to the helper on each handshake).
	WSMaxConnections int `json:"ws_max_connections"`
}

func defaultSettings() *Settings {
	return &Settings{
		SessionPoolSize:   defaultSessionPoolSize,
		SessionTTLMinutes: defaultSessionTTLMinutes,
		TurnPoolSize:      defaultTurnPoolSize,
		TurnTTLMinutes:    defaultTurnTTLMinutes,
		NativeWebSocket:   true,
		WSMaxConnections:  defaultWSMaxConnections,
	}
}

func (s *Settings) nativeWebSocket() bool { return s == nil || s.NativeWebSocket }

func (s *Settings) wsMaxConnections() int {
	if s == nil || s.WSMaxConnections < 1 {
		return defaultWSMaxConnections
	}
	return s.WSMaxConnections
}

func resolveTTLMinutes(raw, minMinutes, fallback int) int {
	if raw < minMinutes {
		return fallback
	}
	return raw
}

func (s *Settings) sessionPoolValues() (poolSize, ttlMinutes int) {
	if s == nil {
		return defaultSessionPoolSize, defaultSessionTTLMinutes
	}
	return s.SessionPoolSize, resolveTTLMinutes(s.SessionTTLMinutes, minSessionTTLMinutes, defaultSessionTTLMinutes)
}

func (s *Settings) turnPoolValues() (poolSize, ttlMinutes int) {
	if s == nil {
		return defaultTurnPoolSize, defaultTurnTTLMinutes
	}
	return s.TurnPoolSize, resolveTTLMinutes(s.TurnTTLMinutes, minTurnTTLMinutes, defaultTurnTTLMinutes)
}

// Configure implements pluginsdk.Configurer.
func (p *Plugin) Configure(_ context.Context, cfg pluginsdk.Config) error {
	s, err := parseSettings(cfg)
	if err != nil {
		return err
	}
	p.settings.Store(s)
	// The "native WebSocket" switch: the transport's websocket bit the SDK
	// reports after this Configure (CONTRACTS §157.1, §157.5).
	p.bridge.SetWebSocket(p.UpstreamWebSocket())
	return nil
}

// ValidateSettings implements pluginsdk.SettingsValidator: the console's
// settings are refused before they are stored when Configure would refuse
// them or their user_agent does not name Linux (savedAgentError), and
// stored trimmed when trimming changed a value.
func (p *Plugin) ValidateSettings(_ context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	m, trimmed, err := checkSettings(cfg)
	if err != nil {
		return nil, err
	}
	if k, code, msg := m.savedAgentError(); k != "" {
		return nil, pluginsdk.FieldErrors{}.Add(k, code, msg).Err()
	}
	if !trimmed {
		return nil, nil
	}
	return json.Marshal(m)
}

var settingsRules = fieldcheck.Fields{
	"user_agent":          fieldcheck.String(),
	"originator":          fieldcheck.String(),
	"session_pool_size":   fieldcheck.Integer().Range(0, maxSessionPoolSize),
	"session_ttl_minutes": fieldcheck.Integer().Range(minSessionTTLMinutes, maxSessionTTLMinutes),
	"turn_pool_size":      fieldcheck.Integer().Range(0, maxSessionPoolSize),
	"turn_ttl_minutes":    fieldcheck.Integer().Range(minTurnTTLMinutes, maxSessionTTLMinutes),
	"native_websocket":    fieldcheck.Bool(),
	"ws_max_connections":  fieldcheck.Integer().Range(1, maxWSMaxConnections),
}

// checkSettings decodes, trims and checks the settings: the one check of
// Configure and ValidateSettings. Like an account's own values, a value is
// trimmed before it is checked; trimmed reports whether that changed one.
func checkSettings(cfg pluginsdk.Config) (m credMap, trimmed bool, err error) {
	if err := fieldcheck.DecodeSettings(cfg, settingsRules, &m); err != nil {
		return nil, false, err
	}
	trimmed = m.trimStrings()
	if k, code, msg := m.agentError(); k != "" {
		return nil, false, pluginsdk.FieldErrors{}.Add(k, code, msg).Err()
	}
	return m, trimmed, nil
}

// parseSettings is the settings Configure applies.
func parseSettings(cfg pluginsdk.Config) (*Settings, error) {
	m, _, err := checkSettings(cfg)
	if err != nil {
		return nil, err
	}
	s := defaultSettings()
	if err := fieldcheck.DecodeSettings(cfg, settingsRules, s); err != nil {
		return nil, err
	}
	s.UserAgent, _ = m.str("user_agent")
	s.Originator, _ = m.str("originator")
	return s, nil
}
