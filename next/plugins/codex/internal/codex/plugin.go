package codex

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"sync/atomic"
	"time"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/clientsim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/clibridge"
)

// Plugin implements the sub2api-next Codex platform plugin host adapter.
type Plugin struct {
	*pluginsdk.Router
	host             pluginsdk.Host
	ep               Endpoints
	quota            []manifest.QuotaHeader
	settings         atomic.Pointer[persona.Settings]
	acct             *acctpkg.Service
	sim              *clientsim.Simulator
	bridge           *clibridge.Bridge
	now              func() time.Time
	fixedNowUnixNano atomic.Int64
	log              *slog.Logger
	helperWS         func() bool
}

// New constructs a Plugin configured for the production OpenAI and ChatGPT endpoints.
func New(manifestJSON []byte) (*Plugin, error) {
	return NewWithEndpoints(DefaultEndpoints, manifestJSON)
}

// NewWithEndpoints constructs a Plugin configured for ep.
func NewWithEndpoints(ep Endpoints, manifestJSON []byte) (*Plugin, error) {
	quota, err := acctpkg.QuotaHeadersFromManifest(manifestJSON)
	if err != nil {
		return nil, err
	}
	normEP := ep.Normalized()
	p := &Plugin{
		Router: pluginsdk.NewRouter(),
		ep:     normEP,
		quota:  quota,
		now:    time.Now,
		log:    slog.New(slog.DiscardHandler),
	}
	p.fixedNowUnixNano.Store(math.MinInt64)
	p.settings.Store(persona.DefaultSettings())
	p.sim = clientsim.New(clientsim.Config{
		Endpoints:       normEP,
		OfficialVersion: OfficialVersion,
		Clock:           p.currentTime,
		Settings:        p.Settings,
		BridgeActive:    func() bool { return p.bridge != nil },
		OnAccountPlanVerified: func(ctx context.Context, accountID int64, planType string) {
			p.acct.RecordVerifiedPlan(ctx, accountID, planType)
		},
		OnRateLimitsObserved: func(accountID int64, obs acctpkg.ObservedRateLimits) {
			p.acct.ObserveRateLimits(accountID, obs)
		},
	})
	p.acct = acctpkg.NewService(acctpkg.ServiceConfig{
		Endpoints:        normEP,
		Host:             p.Host,
		Settings:         p.Settings,
		Now:              p.currentTime,
		Log:              func() *slog.Logger { return p.log },
		DecorateAux:      p.sim.AuxDecorator(),
		RecordAuxCookies: p.sim.AuxCookieRecorder(),
		OnSessionReset:   p.sim.RotateSessionSlots,
	})
	p.registerRoutes()
	return p, nil
}

// Init starts the optional bundled sub2api-codex-cli transport bridge and
// initializes multi-node client simulation (including the host KV CAS grant probe).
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
		OnStdoutLine:      p.sim.ObserveBridgeLine,
		Logger:            p.log,
	}.WithWebSocket())
	if err != nil {
		return err
	}
	p.bridge = b
	if err := p.sim.Init(ctx, h); err != nil {
		if p.bridge != nil {
			_ = p.bridge.Close()
			p.bridge = nil
		}
		return err
	}
	p.acct.SyncAccountPolicies(ctx)
	return nil
}

// Configure validates and applies updated plugin settings and refreshes WebSocket capability.
func (p *Plugin) Configure(ctx context.Context, cfg pluginsdk.Config) error {
	s, _, err := persona.ParseAndValidateSettings(cfg.JSON)
	if err != nil {
		return err
	}
	p.settings.Store(s)
	p.bridge.SetWebSocket(p.UpstreamWebSocket())
	p.sim.Configure(ctx, s)
	return nil
}

// ValidateSettings validates submitted plugin settings and returns normalized JSON when trimmed.
func (p *Plugin) ValidateSettings(_ context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	_, norm, err := persona.ParseAndValidateSettings(cfg.JSON)
	return norm, err
}

// UpstreamTransport reports the local sub2api-codex-cli transport descriptor to core.
func (p *Plugin) UpstreamTransport() *pluginv1.UpstreamTransport {
	return p.bridge.UpstreamTransport()
}

// UpstreamWebSocket reports whether native Responses WebSocket is active for this instance.
func (p *Plugin) UpstreamWebSocket() bool {
	return p.helperWebSocket() && p.Settings().EffectiveNativeWebSocket()
}

func (p *Plugin) helperWebSocket() bool {
	if p.helperWS != nil {
		return p.helperWS()
	}
	return p.bridge != nil
}

// Health checks the local sub2api-codex-cli bridge health.
func (p *Plugin) Health(ctx context.Context) (*pluginv1.HealthResponse, error) {
	return p.bridge.Health(ctx)
}

// Shutdown aborts in-flight background telemetry HTTP requests first, closes the
// local CLI bridge, and then drains remaining simulator shards and cluster locks.
func (p *Plugin) Shutdown(ctx context.Context) error {
	p.acct.Shutdown(ctx)
	p.sim.StopBackground()
	var bridgeErr error
	if p.bridge != nil {
		bridgeErr = p.bridge.Close()
	}
	simErr := p.sim.Shutdown(ctx)
	return errors.Join(simErr, bridgeErr)
}

// Host returns the bound pluginsdk.Host, or nil before Init.
func (p *Plugin) Host() pluginsdk.Host { return p.host }

// Simulator returns the underlying client simulation facade.
func (p *Plugin) Simulator() *clientsim.Simulator { return p.sim }

// AccountService returns the underlying account route and quota service.
func (p *Plugin) AccountService() *acctpkg.Service { return p.acct }

// Settings returns the active plugin settings snapshot.
func (p *Plugin) Settings() *persona.Settings {
	if s := p.settings.Load(); s != nil {
		return s
	}
	return persona.DefaultSettings()
}

func (p *Plugin) responsesURL() string {
	return p.ep.ChatGPT + "/backend-api/codex/responses"
}

func (p *Plugin) currentTime() time.Time {
	if ns := p.fixedNowUnixNano.Load(); ns != math.MinInt64 {
		if ns > 0 {
			codexprim.SetDeterministicFallbackSaltForTesting("sub2api-codex-fixed-clock-salt")
		}
		return time.Unix(0, ns).UTC()
	}
	return p.now()
}
