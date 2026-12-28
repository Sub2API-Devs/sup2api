package codex

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"sync/atomic"
	"time"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// Plugin implements the sub2api-next thin Codex Hub platform plugin adapter.
type Plugin struct {
	*pluginsdk.Router
	host             pluginsdk.Host
	quota            []manifest.QuotaHeader
	settings         atomic.Pointer[persona.Settings]
	acct             *acctpkg.Service
	now              func() time.Time
	fixedNowUnixNano atomic.Int64
	log              *slog.Logger
}

// New constructs a Codex Hub adapter Plugin from manifestJSON.
func New(manifestJSON []byte) (*Plugin, error) {
	quota, err := acctpkg.QuotaHeadersFromManifest(manifestJSON)
	if err != nil {
		return nil, err
	}
	p := &Plugin{
		Router: pluginsdk.NewRouter(),
		quota:  quota,
		now:    time.Now,
		log:    slog.New(slog.DiscardHandler),
	}
	p.fixedNowUnixNano.Store(math.MinInt64)
	p.settings.Store(persona.DefaultSettings())
	p.acct = acctpkg.NewService(acctpkg.ServiceConfig{
		Host:     p.Host,
		Settings: p.Settings,
		Now:      p.currentTime,
		Log:      func() *slog.Logger { return p.log },
	})
	p.registerRoutes()
	return p, nil
}

// Init binds the host handle and pulls authoritative global settings and per-account
// automation policies from codex-hub when already configured.
func (p *Plugin) Init(ctx context.Context, h pluginsdk.Host) error {
	p.host = h
	if l := h.Logger(); l != nil {
		p.log = l
	}
	p.acct.OnSettingsConfigured(ctx, p.Settings())
	p.acct.SyncAccountPolicies(ctx)
	return nil
}

// Configure validates connection settings and pulls remote settings from codex-hub without overwriting it.
func (p *Plugin) Configure(ctx context.Context, cfg pluginsdk.Config) error {
	s, _, err := persona.ParseAndValidateSettings(cfg.JSON)
	if err != nil {
		return err
	}
	p.settings.Store(s)
	p.acct.ClearSubscriptionNegativeMemos()
	p.acct.OnSettingsConfigured(ctx, s)
	return nil
}

// ValidateSettings validates submitted plugin settings, pushes explicit remote-owned settings
// to codex-hub when present and configured, and normalizes local DB storage down to connection-only JSON.
func (p *Plugin) ValidateSettings(ctx context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	s, norm, err := persona.ParseAndValidateSettings(cfg.JSON)
	if err != nil {
		return nil, err
	}
	if persona.HasRemoteOwnedSettingsKeys(cfg.JSON) {
		if err := p.acct.ValidateAndPushRemoteSettings(ctx, s); err != nil {
			return nil, err
		}
	}
	if persona.NeedsConnectionOnlyNormalization(cfg.JSON, norm) {
		return persona.ConnectionOnlyJSON(s), nil
	}
	return nil, nil
}

// UpstreamWebSocket reports whether native Responses WebSocket forwarding is enabled on codex-hub.
func (p *Plugin) UpstreamWebSocket() bool {
	return p.acct.EffectiveRemoteSettings().EffectiveNativeWebSocket()
}

// Health reports healthy status for the thin adapter process.
func (p *Plugin) Health(_ context.Context) (*pluginv1.HealthResponse, error) {
	return &pluginv1.HealthResponse{Healthy: true}, nil
}

// Shutdown drains background automation workers cleanly.
func (p *Plugin) Shutdown(ctx context.Context) error {
	p.acct.Shutdown(ctx)
	return nil
}

// Host returns the bound pluginsdk.Host, or nil before Init.
func (p *Plugin) Host() pluginsdk.Host { return p.host }

// AccountService returns the underlying account route and quota service.
func (p *Plugin) AccountService() *acctpkg.Service { return p.acct }

// Settings returns the active plugin settings snapshot.
func (p *Plugin) Settings() *persona.Settings {
	if s := p.settings.Load(); s != nil {
		return s
	}
	return persona.DefaultSettings()
}

func (p *Plugin) currentTime() time.Time {
	if ns := p.fixedNowUnixNano.Load(); ns != math.MinInt64 {
		return time.Unix(0, ns).UTC()
	}
	return p.now()
}
