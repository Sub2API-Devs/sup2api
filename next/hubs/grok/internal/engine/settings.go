package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
)

const (
	defaultPoolSize   = 4
	maxPoolSize       = 64
	defaultTTLMinutes = 240
	minTTLMinutes     = 5
	maxTTLMinutes     = 1440
)

// Settings are the Hub-wide settings as saved; an empty or nil field means the default.
type Settings struct {
	ClientVersion           string `json:"client_version,omitempty"`
	ClientIdentifier        string `json:"client_identifier,omitempty"`
	UserAgent               string `json:"user_agent,omitempty"`
	DefaultBaseURL          string `json:"default_base_url,omitempty"`
	SessionPoolSize         *int   `json:"session_pool_size,omitempty"`
	SessionTTLMinutes       *int   `json:"session_ttl_minutes,omitempty"`
	ProactiveRefreshEnabled *bool  `json:"proactive_refresh_enabled,omitempty"`
	// RequestCompressionEnabled is a way out should xAI stop taking compressed requests.
	RequestCompressionEnabled *bool `json:"request_compression_enabled,omitempty"`
	// WebSSOEnabled allows ConvertSSO, whose browser steps the official client does not make.
	WebSSOEnabled *bool `json:"web_sso_enabled,omitempty"`
	// RequireProxy refuses every call to xAI that has no proxy.
	RequireProxy *bool `json:"require_proxy,omitempty"`
}

// SettingsView is the answer of GET /settings: what applies, what was configured, and what would apply otherwise.
type SettingsView struct {
	ClientVersion              string `json:"client_version"`
	ConfiguredClientVersion    string `json:"configured_client_version"`
	DefaultClientVersion       string `json:"default_client_version"`
	ClientIdentifier           string `json:"client_identifier"`
	ConfiguredClientIdentifier string `json:"configured_client_identifier"`
	DefaultClientIdentifier    string `json:"default_client_identifier"`
	UserAgent                  string `json:"user_agent"`
	ConfiguredUserAgent        string `json:"configured_user_agent"`
	DefaultUserAgent           string `json:"default_user_agent"`
	FallbackUserAgent          string `json:"fallback_user_agent"`
	DefaultBaseURL             string `json:"default_base_url"`
	SessionPoolSize            int    `json:"session_pool_size"`
	SessionTTLMinutes          int    `json:"session_ttl_minutes"`
	ProactiveRefreshEnabled    bool   `json:"proactive_refresh_enabled"`
	RequestCompressionEnabled  bool   `json:"request_compression_enabled"`
	WebSSOEnabled              bool   `json:"web_sso_enabled"`
	RequireProxy               bool   `json:"require_proxy"`
}

// Settings returns the current settings. The result must not be changed.
func (e *Engine) Settings() *Settings { return e.settings.Load() }

// SettingsView describes the current settings.
func (e *Engine) SettingsView() SettingsView {
	s := e.Settings()
	current := s.client().Resolve(grok.ClientIdentity{})
	official := grok.ClientIdentity{}.Resolve(grok.ClientIdentity{})
	return SettingsView{
		ClientVersion: current.Version, ConfiguredClientVersion: s.ClientVersion, DefaultClientVersion: official.Version,
		ClientIdentifier: current.Identifier, ConfiguredClientIdentifier: s.ClientIdentifier, DefaultClientIdentifier: official.Identifier,
		UserAgent: current.UserAgent, ConfiguredUserAgent: s.UserAgent, DefaultUserAgent: official.UserAgent,
		// Without a configured user agent it follows the configured version and identifier.
		FallbackUserAgent:       grok.ClientIdentity{Version: s.ClientVersion, Identifier: s.ClientIdentifier}.Resolve(grok.ClientIdentity{}).UserAgent,
		DefaultBaseURL:          s.baseURL(e.cfg.Endpoints),
		SessionPoolSize:         s.poolSize(),
		SessionTTLMinutes:       int(s.sessionTTL() / time.Minute),
		ProactiveRefreshEnabled: s.proactiveRefresh(), RequestCompressionEnabled: s.requestCompression(),
		WebSSOEnabled: s.webSSO(), RequireProxy: s.requireProxy(),
	}
}

// ErrInvalidSettings wraps every refusal of UpdateSettings.
var ErrInvalidSettings = errors.New("invalid settings / 设置无效")

// UpdateSettings merges a JSON object into the settings and saves them. Absent fields stay; an empty string or null
// restores the default.
func (e *Engine) UpdateSettings(ctx context.Context, patch []byte) error {
	e.settingsMu.Lock()
	defer e.settingsMu.Unlock()
	next, err := e.cfg.parseSettings(*e.Settings(), patch)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := e.cfg.Store.SaveHubSettings(ctx, raw); err != nil {
		return err
	}
	e.publish(&next)
	return nil
}

func (e *Engine) publish(s *Settings) {
	e.settings.Store(s)
	e.cfg.OnRequestCompression(s.requestCompression())
}

func (c Config) parseSettings(s Settings, patch []byte) (Settings, error) {
	invalid := func(msg string) (Settings, error) {
		return Settings{}, errors.Join(ErrInvalidSettings, errors.New(msg))
	}
	// Decoding writes through pointers, and the old settings are still in use.
	s.SessionPoolSize, s.SessionTTLMinutes, s.ProactiveRefreshEnabled = clone(s.SessionPoolSize), clone(s.SessionTTLMinutes), clone(s.ProactiveRefreshEnabled)
	s.RequestCompressionEnabled, s.WebSSOEnabled, s.RequireProxy = clone(s.RequestCompressionEnabled), clone(s.WebSSOEnabled), clone(s.RequireProxy)
	var given map[string]json.RawMessage
	if len(patch) > 0 && (json.Unmarshal(patch, &s) != nil || json.Unmarshal(patch, &given) != nil) {
		return invalid("expected a JSON object with valid field types / 需要字段类型正确的 JSON 对象")
	}
	// Decoding null leaves a string alone.
	for name, field := range map[string]*string{
		"client_version": &s.ClientVersion, "client_identifier": &s.ClientIdentifier, "user_agent": &s.UserAgent, "default_base_url": &s.DefaultBaseURL,
	} {
		if string(given[name]) == "null" {
			*field = ""
		}
	}
	for _, field := range []*string{&s.ClientVersion, &s.ClientIdentifier, &s.UserAgent} {
		*field = strings.TrimSpace(*field)
	}
	if !s.client().Valid() {
		return invalid("client fields must not contain control characters / 客户端字段不能包含控制字符")
	}
	if n := s.poolSize(); n < 0 || n > maxPoolSize {
		return invalid("session_pool_size must be between 0 and 64 / session_pool_size 必须在 0 到 64 之间")
	}
	if ttl := s.sessionTTL(); ttl < minTTLMinutes*time.Minute || ttl > maxTTLMinutes*time.Minute {
		return invalid("session_ttl_minutes must be between 5 and 1440 / session_ttl_minutes 必须在 5 到 1440 之间")
	}
	base, err := c.Endpoints.NormalizeBaseURL(s.DefaultBaseURL)
	if err != nil {
		return invalid(err.Error())
	}
	if base == c.Endpoints.CLIBase {
		// Callers send back what SettingsView showed them. Saving the default would pin it.
		base = ""
	}
	s.DefaultBaseURL = base
	return s, nil
}

func (s *Settings) client() grok.ClientIdentity {
	return grok.ClientIdentity{Version: s.ClientVersion, Identifier: s.ClientIdentifier, UserAgent: s.UserAgent}
}

func (s *Settings) baseURL(ep grok.Endpoints) string { return cmp.Or(s.DefaultBaseURL, ep.CLIBase) }
func (s *Settings) poolSize() int                    { return valueOr(s.SessionPoolSize, defaultPoolSize) }
func (s *Settings) proactiveRefresh() bool           { return valueOr(s.ProactiveRefreshEnabled, true) }
func (s *Settings) requestCompression() bool         { return valueOr(s.RequestCompressionEnabled, true) }
func (s *Settings) webSSO() bool                     { return valueOr(s.WebSSOEnabled, false) }
func (s *Settings) requireProxy() bool               { return valueOr(s.RequireProxy, false) }

func (s *Settings) sessionTTL() time.Duration {
	return time.Duration(valueOr(s.SessionTTLMinutes, defaultTTLMinutes)) * time.Minute
}

func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func valueOr[T any](p *T, fallback T) T {
	if p == nil {
		return fallback
	}
	return *p
}
