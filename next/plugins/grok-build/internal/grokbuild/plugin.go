// Package grokbuild implements the grok-build plugin: official xAI Grok Build
// (OAuth PKCE, Device Code, ephemeral Web SSO conversion) and xAI API Key
// account types for the built-in openai platform and the grok-media platform.
package grokbuild

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

const (
	Version = "0.1.0"

	OfficialCLIVersion     = "1.0.45"
	OfficialClientID       = "b1a00492-073a-47ea-816f-4c329264a828"
	OfficialClientIdent    = "grok-shell"
	OfficialTokenAuth      = "xai-grok-cli"
	OfficialAuthResp       = "authenticate-response"
	OfficialClientMode     = "interactive"
	OfficialOAuthReferrer  = "grok-build"
	OfficialRedirectURI    = "http://127.0.0.1:56121/callback"
	OfficialOAuthScope     = "openid profile email offline_access grok-cli:access api:access conversations:read conversations:write workspaces:read workspaces:write"
	OfficialTeamOAuthScope = "profile offline_access grok-cli:access api:access team:read conversations:read conversations:write workspaces:read workspaces:write"
	DefaultAuthBase        = "https://auth.x.ai"
	DefaultAccountsBase    = "https://accounts.x.ai"
	DefaultCLIBaseURL      = "https://cli-chat-proxy.grok.com/v1"
	DefaultAPIBaseURL      = "https://api.x.ai/v1"
	DefaultTestModel       = "grok-4.6"

	TypeOAuth  = "grok_oauth"
	TypeDevice = "grok_device"
	TypeSSO    = "grok_sso"
	TypeAPIKey = "grok_apikey"

	ProtocolResponses         = "openai.responses"
	ProtocolChat              = "openai.chat"
	ProtocolImages            = "openai.images"
	ProtocolImagesEdit        = "openai.images_edit"
	ProtocolVideosGenerations = "grok_media.videos_generations"
	ProtocolVideosEdits       = "grok_media.videos_edits"
	ProtocolVideosExtensions  = "grok_media.videos_extensions"
	ProtocolVideosStatus      = "grok_media.videos_status"
	ProtocolAudioTTS          = "grok_media.audio_tts"
	ProtocolAudioSTT          = "grok_media.audio_stt"
)

// Endpoints holds upstream roots; tests override them with httptest servers.
type Endpoints struct {
	Auth     string
	Accounts string
	CLIBase  string
	APIBase  string
}

var DefaultEndpoints = Endpoints{
	Auth:     DefaultAuthBase,
	Accounts: DefaultAccountsBase,
	CLIBase:  DefaultCLIBaseURL,
	APIBase:  DefaultAPIBaseURL,
}

// Settings holds operator plugin-level overrides (CONTRACTS §75.1).
type Settings struct {
	BaseURL          string `json:"base_url,omitempty"`
	ClientVersion    string `json:"client_version,omitempty"`
	ClientIdentifier string `json:"client_identifier,omitempty"`
	UserAgent        string `json:"user_agent,omitempty"`
}

// Plugin is the grok-build plugin instance.
type Plugin struct {
	*pluginsdk.Router
	host     pluginsdk.Host
	ep       Endpoints
	now      func() time.Time
	log      *slog.Logger
	settings atomic.Pointer[Settings]
}

// New constructs the production grok-build plugin.
func New(manifestJSON []byte) (*Plugin, error) {
	return NewWithEndpoints(DefaultEndpoints, manifestJSON)
}

// NewWithEndpoints constructs a grok-build plugin targeting ep.
func NewWithEndpoints(ep Endpoints, _ []byte) (*Plugin, error) {
	p := &Plugin{
		Router: pluginsdk.NewRouter(),
		ep: Endpoints{
			Auth:     strings.TrimRight(ep.Auth, "/"),
			Accounts: strings.TrimRight(ep.Accounts, "/"),
			CLIBase:  strings.TrimRight(ep.CLIBase, "/"),
			APIBase:  strings.TrimRight(ep.APIBase, "/"),
		},
		now: time.Now,
		log: slog.New(slog.DiscardHandler),
	}
	p.settings.Store(&Settings{})
	p.Handle(http.MethodPost, "/auth/device/start", p.handleDeviceStart)
	p.Handle(http.MethodPost, "/auth/device/poll", p.handleDevicePoll)
	p.Handle(http.MethodPost, "/auth/oauth/start", p.handleOAuthStart)
	p.Handle(http.MethodPost, "/auth/oauth/exchange", p.handleOAuthExchange)
	p.Handle(http.MethodPost, "/auth/sso/convert", p.handleSSOConvert)
	p.Handle(http.MethodPost, "/billing/probe", p.handleBillingProbe)
	return p, nil
}

// Init implements pluginsdk.Initializer.
func (p *Plugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.host = h
	if l := h.Logger(); l != nil {
		p.log = l
	}
	return nil
}

// Configure implements pluginsdk.Configurer.
func (p *Plugin) Configure(_ context.Context, cfg pluginsdk.Config) error {
	s, err := parseSettingsConfig(cfg)
	if err != nil {
		return err
	}
	p.settings.Store(s)
	return nil
}

// ValidateSettings implements pluginsdk.SettingsValidator.
func (p *Plugin) ValidateSettings(_ context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	s, err := parseSettingsConfig(cfg)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(s)
	return b, nil
}

var settingsRules = fieldcheck.Fields{
	"base_url":          fieldcheck.String(),
	"client_version":    fieldcheck.String(),
	"client_identifier": fieldcheck.String(),
	"user_agent":        fieldcheck.String(),
}

func parseSettingsConfig(cfg pluginsdk.Config) (*Settings, error) {
	var s Settings
	if err := fieldcheck.DecodeSettings(cfg, settingsRules, &s); err != nil {
		return nil, err
	}
	s.BaseURL = strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	s.ClientVersion = strings.TrimSpace(s.ClientVersion)
	s.ClientIdentifier = strings.TrimSpace(s.ClientIdentifier)
	s.UserAgent = strings.TrimSpace(s.UserAgent)

	if s.BaseURL != "" {
		u, err := url.Parse(s.BaseURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, pluginsdk.FieldErrors{}.Add("base_url", "invalid", "base_url must be a valid http(s) URL / base_url 必须是合法的 http(s) 地址").Err()
		}
	}
	for _, pair := range [][2]string{
		{"client_version", s.ClientVersion},
		{"client_identifier", s.ClientIdentifier},
		{"user_agent", s.UserAgent},
	} {
		if pair[1] != "" && !paramoverride.ValidHeaderValue(pair[1]) {
			return nil, pluginsdk.FieldErrors{}.Add(pair[0], "pattern", pair[0]+" must not contain control characters / 不能包含控制字符").Err()
		}
	}
	return &s, nil
}

type credentials struct {
	AccessToken      string `json:"access_token,omitempty"`
	RefreshToken     string `json:"refresh_token,omitempty"`
	IDToken          string `json:"id_token,omitempty"`
	APIKey           string `json:"api_key,omitempty"`
	Email            string `json:"email,omitempty"`
	UserID           string `json:"user_id,omitempty"`
	PrincipalType    string `json:"principal_type,omitempty"`
	PrincipalID      string `json:"principal_id,omitempty"`
	TeamID           string `json:"team_id,omitempty"`
	ExpiresAt        int64  `json:"expires_at,omitempty"`
	BaseURL          string `json:"base_url,omitempty"`
	ClientVersion    string `json:"client_version,omitempty"`
	ClientIdentifier string `json:"client_identifier,omitempty"`
	UserAgent        string `json:"user_agent,omitempty"`
}

func (c credentials) effectiveToken(accountType string) string {
	if accountType == TypeAPIKey {
		if c.APIKey != "" {
			return c.APIKey
		}
		return c.AccessToken
	}
	if c.AccessToken != "" {
		return c.AccessToken
	}
	return c.APIKey
}

func isOAuthType(typ string) bool {
	return typ == TypeOAuth || typ == TypeDevice || typ == TypeSSO
}

func knownType(typ string) bool {
	return isOAuthType(typ) || typ == TypeAPIKey
}

func parseCredentials(raw string) (credentials, error) {
	var c credentials
	if strings.TrimSpace(raw) == "" {
		return c, nil
	}
	err := json.Unmarshal([]byte(raw), &c)
	c.AccessToken = strings.TrimSpace(c.AccessToken)
	c.RefreshToken = strings.TrimSpace(c.RefreshToken)
	c.IDToken = strings.TrimSpace(c.IDToken)
	c.APIKey = strings.TrimSpace(c.APIKey)
	c.Email = strings.TrimSpace(c.Email)
	c.UserID = strings.TrimSpace(c.UserID)
	c.PrincipalType = strings.TrimSpace(c.PrincipalType)
	c.PrincipalID = strings.TrimSpace(c.PrincipalID)
	c.TeamID = strings.TrimSpace(c.TeamID)
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	c.ClientVersion = strings.TrimSpace(c.ClientVersion)
	c.ClientIdentifier = strings.TrimSpace(c.ClientIdentifier)
	c.UserAgent = strings.TrimSpace(c.UserAgent)
	return c, err
}

func defaultUserAgent(clientIdent, clientVer string) string {
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x86_64"
	case "arm64":
		arch = "aarch64"
	}
	if clientIdent == "" {
		clientIdent = OfficialClientIdent
	}
	if clientVer == "" {
		clientVer = OfficialCLIVersion
	}
	if clientIdent == OfficialClientIdent {
		return OfficialClientIdent + "/" + clientVer + " (" + osName + "; " + arch + ")"
	}
	return clientIdent + "/" + clientVer + " " + OfficialClientIdent + "/" + OfficialCLIVersion + " (" + osName + "; " + arch + ")"
}

// ValidateCredentials implements pluginsdk.Platform.
func (p *Plugin) ValidateCredentials(_ context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	typ := in.GetAccountType()
	if !knownType(typ) {
		return invalid("account_type", "unsupported", "unsupported account type "+strconv.Quote(typ)+" / 不支持的账号类型"), nil
	}
	raw := strings.TrimSpace(in.GetCredentialsJson())
	if raw == "" {
		raw = "{}"
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		return invalid("credentials", "invalid", "credentials must be a JSON object / 凭证必须是 JSON 对象"), nil
	}

	changed := false
	for k, v := range m {
		if s, ok := v.(string); ok {
			t := strings.TrimSpace(s)
			if t != s {
				m[k] = t
				changed = true
			}
		}
	}
	// Never persist raw SSO cookies in credentials.
	if _, hasSSO := m["sso_token"]; hasSSO {
		delete(m, "sso_token")
		changed = true
	}

	strVal := func(k string) (string, bool) {
		v, ok := m[k]
		if !ok || v == nil {
			return "", true
		}
		s, isStr := v.(string)
		return s, isStr
	}

	if typ == TypeAPIKey {
		key, ok := strVal("api_key")
		if !ok {
			return invalid("api_key", "pattern", "api_key must be a string / api_key 必须是字符串"), nil
		}
		if key == "" {
			return invalid("api_key", "required", "api_key is required / 请填写 xAI API Key"), nil
		}
	} else {
		at, ok := strVal("access_token")
		if !ok {
			return invalid("access_token", "pattern", "access_token must be a string / access_token 必须是字符串"), nil
		}
		if at == "" {
			return invalid("access_token", "required", "access_token is required: authorize the account first / 请先完成授权以获取 access_token"), nil
		}
	}

	for _, k := range []string{"refresh_token", "id_token", "email", "user_id", "principal_type", "principal_id", "team_id", "base_url", "client_version", "client_identifier", "user_agent"} {
		v, ok := strVal(k)
		if !ok {
			return invalid(k, "pattern", k+" must be a string / "+k+" 必须是字符串"), nil
		}
		if (k == "client_version" || k == "client_identifier" || k == "user_agent") && v != "" && !paramoverride.ValidHeaderValue(v) {
			return invalid(k, "pattern", k+" must not contain control characters / 不能包含控制字符"), nil
		}
	}

	if baseURL, _ := strVal("base_url"); baseURL != "" {
		u, err := url.Parse(baseURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return invalid("base_url", "invalid", "base_url must be a valid http(s) URL / base_url 必须是合法的 http(s) 地址"), nil
		}
	}

	if expRaw, present := m["expires_at"]; present && expRaw != nil {
		switch v := expRaw.(type) {
		case float64:
			if v < 0 || v != math.Trunc(v) || v >= math.MaxInt64 {
				return invalid("expires_at", "pattern", "expires_at must be Unix seconds / expires_at 必须是 Unix 秒"), nil
			}
		case string:
			if v == "" {
				delete(m, "expires_at")
				changed = true
			} else if n, err := strconv.ParseInt(v, 10, 64); err != nil || n < 0 {
				return invalid("expires_at", "pattern", "expires_at must be Unix seconds / expires_at 必须是 Unix 秒"), nil
			} else {
				m["expires_at"] = n
				changed = true
			}
		default:
			return invalid("expires_at", "pattern", "expires_at must be Unix seconds / expires_at 必须是 Unix 秒"), nil
		}
	}

	// Fill identity from JWT claims when available.
	if isOAuthType(typ) {
		idt, _ := strVal("id_token")
		at, _ := strVal("access_token")
		claims := mergeJWTIdentity(idt, at)
		fill := func(k, v string) {
			if cur, _ := strVal(k); cur == "" && v != "" {
				m[k] = v
				changed = true
			}
		}
		fill("email", claims.email)
		fill("user_id", claims.sub)
		fill("principal_type", claims.principalType)
		fill("principal_id", claims.principalID)
		fill("team_id", claims.teamID)
	}

	out := &pluginv1.ValidateCredentialsResponse{}
	if changed {
		b, _ := json.Marshal(m)
		out.NormalizedCredentialsJson = string(b)
	}
	return out, nil
}

type jwtIdentity struct {
	sub           string
	email         string
	principalType string
	principalID   string
	teamID        string
	exp           int64
}

func decodeJWTIdentity(tok string) jwtIdentity {
	parts := strings.Split(tok, ".")
	if len(parts) < 2 {
		return jwtIdentity{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return jwtIdentity{}
	}
	var obj map[string]any
	if err := json.Unmarshal(payload, &obj); err != nil {
		return jwtIdentity{}
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	var exp int64
	if f, ok := obj["exp"].(float64); ok && f > 0 {
		exp = int64(f)
	}
	return jwtIdentity{
		sub:           str("sub", "user_id"),
		email:         str("email"),
		principalType: str("principal_type", "principalType"),
		principalID:   str("principal_id", "principalId"),
		teamID:        str("team_id", "teamId"),
		exp:           exp,
	}
}

func mergeJWTIdentity(idToken, accessToken string) jwtIdentity {
	a := decodeJWTIdentity(idToken)
	b := decodeJWTIdentity(accessToken)
	pick := func(x, y string) string {
		if x != "" {
			return x
		}
		return y
	}
	exp := b.exp
	if exp <= 0 {
		exp = a.exp
	}
	return jwtIdentity{
		sub:           pick(a.sub, b.sub),
		email:         pick(a.email, b.email),
		principalType: pick(b.principalType, a.principalType),
		principalID:   pick(b.principalID, a.principalID),
		teamID:        pick(b.teamID, a.teamID),
		exp:           exp,
	}
}

func invalid(field, code, msg string) *pluginv1.ValidateCredentialsResponse {
	return &pluginv1.ValidateCredentialsResponse{
		Errors: []*pluginv1.FieldError{{Field: field, Code: code, Message: msg}},
	}
}
