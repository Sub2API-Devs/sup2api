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
// `ResponsesApiRequest` / `ResponseCreateWsRequest` wire payloads, OAuth and
// refresh requests, paired with the core's `sub2api-codex-cli` Rust transport.
package codex

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// Version is the plugin version (manifest.json "version").
	Version = "0.3.0"
	// Originator is the default `originator` header of the official Codex CLI.
	Originator = OfficialOriginator

	// Account types (manifest accountTypes[].id).
	TypeDevice = "codex_device"
	TypeOAuth  = "codex_oauth"

	// Upstream protocols BuildUpstream speaks (manifest endpoints
	// "responses" and "responses_websocket"; chat completions and image
	// requests reach the plugin converted to Responses by the core).
	ProtocolResponses   = "openai.responses"
	ProtocolResponsesWS = "openai.responses_ws"

	// Default service roots; tests point them at fake servers (Endpoints).
	DefaultAuthBase    = "https://auth.openai.com"
	DefaultChatGPTBase = "https://chatgpt.com"

	// CodexClientID is the Codex CLI's public OAuth client (both logins and
	// the refresh).
	CodexClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
	// RefreshReasonProactive matches `RefreshReason::ProactiveExpiry` in
	// `codex-rs/login/src/auth/manager.rs`.
	RefreshReasonProactive = "proactive_expiry"
	// CodexRedirectURI and CodexScope are Sign in with Codex's, as the Codex
	// CLI's browser login sends them (codex-rs 0.172.0 login/src/server.rs:
	// `http://127.0.0.1:{port}/auth/callback`, bound on 127.0.0.1): the
	// local callback on its default port and the scope it asks for.
	CodexRedirectURI = "http://127.0.0.1:1455/auth/callback"
	CodexScope       = "openid profile email offline_access api.connectors.read api.connectors.invoke"

	// WebSocketBeta opts the upstream connection into the Responses
	// WebSocket v2 mode (`RESPONSES_WEBSOCKETS_V2_BETA_HEADER_VALUE`).
	WebSocketBeta = "responses_websockets=2026-02-06"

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
	host pluginsdk.Host
	ep   Endpoints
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
func (p *Plugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.host = h
	if l := h.Logger(); l != nil {
		p.log = l
	}
	return nil
}
