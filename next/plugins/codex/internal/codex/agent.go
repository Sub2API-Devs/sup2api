package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

// The client headers (User-Agent, originator) every request of an account
// sends to OpenAI: the upstream, the account test, the token refresh, the
// usage resets and the authorizations. Each is the account's own value
// (credentials user_agent / originator), else the plugin settings' value, else
// the built-in official Codex CLI identity (UserAgent, Originator); a
// User-Agent of the official first-party shape is sent with OfficialVersion
// (upgradeFirstPartyUserAgent). Untrusted client request headers are never echoed.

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
	var sUA, sOrig string
	if s != nil {
		sUA, sOrig = s.UserAgent, s.Originator
	}
	acctUA := explicitUserAgentWithPin(c.UserAgent, c.PinUserAgentVersion)
	ua := cmp.Or(acctUA, explicitUserAgentWithPin(sUA, false), UserAgent)
	orig := cmp.Or(
		explicitOriginator(c.Originator, ua),
		firstPartyOriginatorFromUserAgent(acctUA),
		explicitOriginator(sOrig, ua),
		firstPartyOriginatorFromUserAgent(ua),
		Originator,
	)
	return agent{
		UserAgent:  ua,
		Originator: orig,
	}
}

// explicitUserAgent and explicitOriginator read a stored value; one equal to
// the plugin's former default (before it emulated the official TUI: the
// codex_cli_rs User-Agent this host generated, originator codex_cli_rs)
// counts as unset and follows the current default. Stored first-party
// User-Agents ("codex-tui", "Codex Desktop", "codex_cli_rs", "codex_vscode")
// at older or prerelease versions automatically advance to OfficialVersion at
// read time unless pin_user_agent_version is set on the account credentials,
// preserving CalVer Desktop suffixes such as "(Codex Desktop; 26.1215.22330)".
// The originator stays codex_cli_rs when the User-Agent in use still names it
// (an operator's codex_cli_rs preset), so the two never disagree. Read time
// only: the stored value is left as it is (CONTRACTS §36.4).
func explicitUserAgent(v string) string {
	return explicitUserAgentWithPin(v, false)
}

func explicitUserAgentWithPin(v string, pinned bool) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" || isLegacyDefaultUserAgent(trimmed) {
		return ""
	}
	return upgradeFirstPartyUserAgent(trimmed, pinned)
}

func explicitOriginator(v, userAgent string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == LegacyOriginator && !strings.HasPrefix(userAgent, LegacyOriginator+"/") {
		return ""
	}
	return trimmed
}

func isFirstPartyOriginator(orig string) bool {
	switch orig {
	case "codex-tui", "Codex Desktop", "codex_cli_rs", "codex_vscode":
		return true
	default:
		return false
	}
}

func firstPartyOriginatorFromUserAgent(ua string) string {
	m := officialUserAgentRE.FindStringSubmatch(strings.TrimSpace(ua))
	if m == nil {
		return ""
	}
	if isFirstPartyOriginator(m[1]) {
		return m[1]
	}
	return ""
}

func upgradeFirstPartyUserAgent(ua string, pinned bool) string {
	if pinned {
		return ua
	}
	m := officialUserAgentRE.FindStringSubmatch(ua)
	if m == nil {
		return ua
	}
	orig, ver, sys, term, suffix := m[1], m[2], m[3], m[4], m[5]
	if !isFirstPartyOriginator(orig) || !isOlderOrPrereleaseCodexVersion(ver, OfficialVersion) {
		return ua
	}
	out := orig + "/" + OfficialVersion + " (" + sys + ") " + term
	if suffix != "" {
		if client, cver, ok := strings.Cut(suffix, ";"); ok && strings.TrimSpace(cver) == ver {
			out += " (" + strings.TrimSpace(client) + "; " + OfficialVersion + ")"
		} else {
			out += " (" + suffix + ")"
		}
	}
	return out
}

func isOlderOrPrereleaseCodexVersion(ver, target string) bool {
	maj, min, pat, hasPre, ok := parseCodexSemver(ver)
	if !ok {
		return false
	}
	tMaj, tMin, tPat, tHasPre, ok := parseCodexSemver(target)
	if !ok {
		return false
	}
	if maj != tMaj {
		return maj < tMaj
	}
	if min != tMin {
		return min < tMin
	}
	if pat != tPat {
		return pat < tPat
	}
	return hasPre && !tHasPre
}

func parseCodexSemver(v string) (major, minor, patch int, hasPrerelease, ok bool) {
	coreVer, pre, hasPre := strings.Cut(strings.TrimSpace(v), "-")
	if hasPre && pre == "" {
		return 0, 0, 0, false, false
	}
	parts := strings.Split(coreVer, ".")
	if len(parts) != 3 {
		return 0, 0, 0, false, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || min < 0 || pat < 0 {
		return 0, 0, 0, false, false
	}
	return maj, min, pat, hasPre, true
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
	// TelemetryEnabled (default on when omitted) enables official Codex client
	// telemetry emulation and multi-node client state sync, and controls
	// `x-codex-turn-metadata.analytics_enabled`.
	TelemetryEnabled bool `json:"telemetry_enabled"`
}

func defaultSettings() *Settings {
	return &Settings{
		SessionPoolSize:   defaultSessionPoolSize,
		SessionTTLMinutes: defaultSessionTTLMinutes,
		TurnPoolSize:      defaultTurnPoolSize,
		TurnTTLMinutes:    defaultTurnTTLMinutes,
		NativeWebSocket:   true,
		WSMaxConnections:  defaultWSMaxConnections,
		TelemetryEnabled:  true,
	}
}

func (s *Settings) nativeWebSocket() bool  { return s == nil || s.NativeWebSocket }
func (s *Settings) telemetryEnabled() bool { return s == nil || s.TelemetryEnabled }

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
func (p *Plugin) Configure(ctx context.Context, cfg pluginsdk.Config) error {
	s, err := parseSettings(cfg)
	if err != nil {
		return err
	}
	p.settings.Store(s)
	// The "native WebSocket" switch: the transport's websocket bit the SDK
	// reports after this Configure (CONTRACTS §157.1, §157.5).
	p.bridge.SetWebSocket(p.UpstreamWebSocket())
	if th := p.telemetry.Load(); th != nil && th.OnConfigure != nil {
		th.OnConfigure(ctx, *s)
	}
	return nil
}

// ValidateSettings implements pluginsdk.SettingsValidator: the console's
// settings are refused before they are stored when Configure would refuse
// them, and stored trimmed when trimming changed a value.
func (p *Plugin) ValidateSettings(_ context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	m, trimmed, err := checkSettings(cfg)
	if err != nil || !trimmed {
		return nil, err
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
	"telemetry_enabled":   fieldcheck.Bool(),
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
