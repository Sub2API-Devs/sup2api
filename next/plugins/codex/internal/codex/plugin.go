// Package codex implements the codex plugin: two account types for the
// built-in openai platform that use the operator's OWN ChatGPT subscription
// (docs/PLUGIN-CODEX.md). They differ only in how the Codex CLI's tokens are
// obtained; afterwards both go to the ChatGPT Codex backend and refresh with
// the Codex client:
//
//   - codex_device: the Codex device code login (the public flow of the Codex
//     CLI's --device-auth);
//   - codex_oauth: Sign in with Codex, the Codex CLI's browser login
//     (authorization code + PKCE).
//
// Outbound requests match the official Codex CLI (`codex-rs` 0.172.0): headers,
// `ResponsesApiRequest` wire payloads, OAuth and refresh requests, paired with
// the plugin-managed `sub2api-codex-cli` Rust HTTP transport.
package codex

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/clibridge"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
)

const (
	// Version is the plugin version (manifest.json "version").
	Version = "0.3.0"
	// Originator is the default `originator` header of the official Codex CLI.
	Originator = OfficialOriginator

	// Account types (manifest accountTypes[].id).
	TypeDevice = "codex_device"
	TypeOAuth  = "codex_oauth"

	// PlatformID is the built-in platform both types serve.
	PlatformID = "openai"
	// ProtocolResponses is the upstream protocol BuildUpstream speaks (manifest
	// endpoint "responses"; chat completions and image requests reach the plugin
	// converted to Responses by the core).
	ProtocolResponses = "openai.responses"

	// Default service roots; tests point them at fake servers (Endpoints).
	DefaultAuthBase    = "https://auth.openai.com"
	DefaultChatGPTBase = "https://chatgpt.com"

	// CodexClientID is the Codex CLI's public OAuth client (both logins and
	// the refresh).
	CodexClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
	// RefreshReasonProactive matches `RefreshReason::ProactiveExpiry` in
	// `codex-rs/login/src/auth/manager.rs`.
	RefreshReasonProactive = "proactive_expiry"
	// CodexRedirectURI and CodexScope match `codex-rs/login/src/server.rs`.
	CodexRedirectURI = "http://localhost:1455/auth/callback"
	CodexScope       = "openid profile email offline_access api.connectors.read api.connectors.invoke"

	// DefaultTestModel is used by BuildTestRequest when no model is given.
	DefaultTestModel = "gpt-6-luna"
	// ImageChatModel is the chat model driving the image_generation tool of
	// an image request.
	ImageChatModel = "gpt-6-luna"
	// Client protocols the core converts to Responses (manifest adapted).
	ProtocolChat       = "openai.chat"
	ProtocolImages     = "openai.images"
	ProtocolImagesEdit = "openai.images_edit"
)

// UserAgent is the built-in User-Agent matching `codex-rs` `get_codex_user_agent()`.
var UserAgent = defaultUserAgent()

// Endpoints are the service roots the plugin talks to (no trailing slash).
type Endpoints struct {
	// Auth is the OpenAI issuer: device code, token and authorize endpoints.
	Auth string
	// ChatGPT serves the Codex backend (the upstream).
	ChatGPT string
}

// DefaultEndpoints are the production roots.
var DefaultEndpoints = Endpoints{Auth: DefaultAuthBase, ChatGPT: DefaultChatGPTBase}

// Plugin is the codex plugin.
type Plugin struct {
	*pluginsdk.Router
	host   pluginsdk.Host
	ep     Endpoints
	bridge *clibridge.Bridge
	// quota are the quota headers ClassifyError reads (quota.go).
	quota            []manifest.QuotaHeader
	now              func() time.Time
	fixedNowUnixNano atomic.Int64
	log              *slog.Logger
	settings         atomic.Pointer[Settings]
}

func (p *Plugin) currentTime() time.Time {
	if ns := p.fixedNowUnixNano.Load(); ns != math.MinInt64 {
		return time.Unix(0, ns).UTC()
	}
	return p.now()
}

// New returns the plugin talking to the production endpoints.
func New(manifestJSON []byte) (*Plugin, error) {
	return NewWithEndpoints(DefaultEndpoints, manifestJSON)
}

// NewWithEndpoints returns the plugin talking to ep.
func NewWithEndpoints(ep Endpoints, manifestJSON []byte) (*Plugin, error) {
	quota, err := quotaHeaders(manifestJSON)
	if err != nil {
		return nil, err
	}
	p := &Plugin{
		Router: pluginsdk.NewRouter(),
		ep: Endpoints{
			Auth:    strings.TrimRight(ep.Auth, "/"),
			ChatGPT: strings.TrimRight(ep.ChatGPT, "/"),
		},
		quota: quota,
		now:   time.Now,
		log:   slog.New(slog.DiscardHandler),
	}
	p.fixedNowUnixNano.Store(math.MinInt64)
	p.settings.Store(&Settings{})
	p.Handle(http.MethodPost, "/auth/device/start", p.handleDeviceStart)
	p.Handle(http.MethodPost, "/auth/device/poll", p.handleDevicePoll)
	p.Handle(http.MethodPost, "/auth/codex/start", p.handleCodexStart)
	p.Handle(http.MethodPost, "/auth/codex/exchange", p.handleCodexExchange)
	p.Handle(http.MethodPost, "/reset-credits/list", p.handleResetList)
	p.Handle(http.MethodPost, "/reset-credits/consume", p.handleResetConsume)
	p.Handle(http.MethodPost, "/reset-credits/summary", p.handleResetSummary)
	return p, nil
}

// Init implements pluginsdk.Initializer.
func (p *Plugin) Init(ctx context.Context, h pluginsdk.Host) error {
	p.host = h
	if l := h.Logger(); l != nil {
		p.log = l
	}
	b, err := clibridge.MaybeStart(ctx, clibridge.Config{
		Label:             "codex",
		BinaryName:        "sub2api-codex-cli",
		EnvOverride:       "SUB2API_CODEX_CLI",
		BridgeTokenEnv:    "SUB2API_CODEX_BRIDGE_TOKEN",
		ExtraInheritedEnv: []string{"CODEX_CA_CERTIFICATE"},
		Zstd: &pluginv1.ZstdCompressionRule{
			PathSuffixes: []string{"/backend-api/codex/responses"},
			JsonOnly:     true,
			MinBytes:     1,
		},
		Logger: p.log,
	})
	if err != nil {
		return err
	}
	p.bridge = b
	return nil
}

var _ pluginsdk.HealthChecker = (*Plugin)(nil)

// Health implements pluginsdk.HealthChecker.
func (p *Plugin) Health(ctx context.Context) (*pluginv1.HealthResponse, error) {
	return p.bridge.Health(ctx)
}

// UpstreamTransport implements pluginsdk.UpstreamTransportProvider.
func (p *Plugin) UpstreamTransport() *pluginv1.UpstreamTransport {
	return p.bridge.UpstreamTransport()
}

// Shutdown implements pluginsdk.Shutdowner.
func (p *Plugin) Shutdown(_ context.Context) error {
	return p.bridge.Close()
}

// ---------------------------------------------------------------- credentials

// credentials are the stored fields BuildUpstream and refresh read.
type credentials struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	IDToken          string `json:"id_token"`
	ChatGPTAccountID string `json:"chatgpt_account_id"`
	InstallationID   string `json:"installation_id"`
	UserAgent        string `json:"user_agent"`
	Originator       string `json:"originator"`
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
	c.ChatGPTAccountID = strings.TrimSpace(c.ChatGPTAccountID)
	c.InstallationID = strings.TrimSpace(c.InstallationID)
	c.UserAgent = strings.TrimSpace(c.UserAgent)
	c.Originator = strings.TrimSpace(c.Originator)
	return c, err
}

func knownType(typ string) bool { return typ == TypeDevice || typ == TypeOAuth }

const masked = "******"

// ValidateCredentials implements pluginsdk.Platform.
func (p *Plugin) ValidateCredentials(_ context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	typ := in.GetAccountType()
	if !knownType(typ) {
		return invalid("account_type", "unsupported", "unsupported account type "+strconv.Quote(typ)+" / 不支持的账号类型"), nil
	}
	var m credMap
	if err := json.Unmarshal([]byte(orEmptyObject(in.GetCredentialsJson())), &m); err != nil || m == nil {
		return invalid("access_token", "invalid", "credentials must be a JSON object / 凭证必须是 JSON 对象"), nil
	}
	changed := m.trimStrings()
	if bad := m.checkStrings(); bad != nil {
		return bad, nil
	}
	expChanged, bad := m.normalizeExpiresAt()
	if bad != nil {
		return bad, nil
	}
	filled := m.fillIdentity()
	instFilled := m.fillInstallationID()
	out := &pluginv1.ValidateCredentialsResponse{}
	if changed || expChanged || filled || instFilled {
		b, _ := json.Marshal(m)
		out.NormalizedCredentialsJson = string(b)
	}
	return out, nil
}

type credMap map[string]any

var stringFields = []string{"refresh_token", "id_token", "email", "chatgpt_account_id", "plan_type", "installation_id"}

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
	at, ok := m.str("access_token")
	if !ok {
		return invalid("access_token", "pattern", "access_token must be a string / access_token 必须是字符串")
	}
	if at == "" {
		return invalid("access_token", "required", "access_token is required: authorize the account first / 请先完成授权以获取 access_token")
	}
	for _, k := range stringFields {
		v, ok := m.str(k)
		if !ok {
			return invalid(k, "pattern", k+" must be a string / "+k+" 必须是字符串")
		}
		if k == "installation_id" && v != "" && !isUUIDv4(v) {
			return invalid(k, "pattern", "installation_id must be a valid UUID v4 / installation_id 必须是合法的 UUID v4")
		}
	}
	if k, code, msg := m.agentError(); k != "" {
		return invalid(k, code, msg)
	}
	return nil
}

func (m credMap) agentError() (k, code, msg string) {
	for _, k := range agentFields {
		v, ok := m.str(k)
		if !ok {
			return k, "pattern", k + " must be a string / " + k + " 必须是字符串"
		}
		if !paramoverride.ValidHeaderValue(v) {
			return k, "pattern", k + " must not contain control characters / " + k + " 不能包含控制字符"
		}
	}
	return "", "", ""
}

func (m credMap) normalizeExpiresAt() (changed bool, bad *pluginv1.ValidateCredentialsResponse) {
	const msg = "expires_at must be Unix seconds / expires_at 必须是 Unix 秒"
	raw, exists := m["expires_at"]
	if !exists || raw == nil {
		return false, nil
	}
	if s, ok := raw.(string); ok {
		if s == "" {
			delete(m, "expires_at")
			return true, nil
		}
		if s == "0" {
			m["expires_at"] = int64(0)
			return true, nil
		}
	}
	if f, ok := raw.(float64); ok {
		if f == 0 {
			return false, nil
		}
		if f >= math.MaxInt64 {
			return false, invalid("expires_at", "pattern", msg)
		}
	}
	sec, ok := oauthutil.ParseExpiresAt(raw)
	if !ok {
		return false, invalid("expires_at", "pattern", msg)
	}
	if f, isFloat := raw.(float64); isFloat && int64(f) == sec {
		return false, nil
	}
	m["expires_at"] = sec
	return true, nil
}

func (m credMap) fillIdentity() bool {
	idt, _ := m.str("id_token")
	if idt == "" || idt == masked {
		return false
	}
	id := parseIdentity(idt, "")
	changed := false
	fill := func(k, v string) {
		if cur, _ := m.str(k); cur == "" && v != "" {
			m[k] = v
			changed = true
		}
	}
	fill("email", id.Email)
	fill("plan_type", id.PlanType)
	fill("chatgpt_account_id", id.AccountID)
	return changed
}

// fillInstallationID ensures every saved Codex account in sub2api persists its
// own dedicated UUIDv4 installation_id alongside its credentials.
func (m credMap) fillInstallationID() bool {
	if cur, _ := m.str("installation_id"); cur != "" {
		return false
	}
	m["installation_id"] = newUUID()
	return true
}

func invalid(field, code, msg string) *pluginv1.ValidateCredentialsResponse {
	return &pluginv1.ValidateCredentialsResponse{Errors: []*pluginv1.FieldError{{Field: field, Code: code, Message: msg}}}
}

func orEmptyObject(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}
