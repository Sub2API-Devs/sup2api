package antigravity

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sync/atomic"
	"time"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// Plugin implements the sub2api-next thin Antigravity Hub platform plugin adapter.
type Plugin struct {
	*pluginsdk.Router
	settings         atomic.Pointer[hubcfg.Settings]
	acct             *acctpkg.Service
	now              func() time.Time
	fixedNowUnixNano atomic.Int64
}

// New constructs an Antigravity Hub adapter Plugin from manifestJSON.
func New(manifestJSON []byte) (*Plugin, error) {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		return nil, fmt.Errorf("antigravity: parse manifest: %w", err)
	}
	if m.Key != "antigravity" {
		return nil, fmt.Errorf("antigravity: unexpected manifest key %q", m.Key)
	}
	p := &Plugin{
		Router: pluginsdk.NewRouter(),
		now:    time.Now,
	}
	p.fixedNowUnixNano.Store(math.MinInt64)
	p.settings.Store(hubcfg.DefaultSettings())
	p.acct = acctpkg.NewService(acctpkg.ServiceConfig{
		Settings: p.Settings,
		Now:      p.currentTime,
	})
	p.registerRoutes()
	return p, nil
}

// Init binds the host handle.
func (p *Plugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.acct.SetHost(h)
	return nil
}

// Configure validates and applies connection settings.
func (p *Plugin) Configure(_ context.Context, cfg pluginsdk.Config) error {
	s, _, err := hubcfg.ParseAndValidateSettings(cfg.JSON)
	if err != nil {
		return err
	}
	prev := p.Settings()
	p.settings.Store(s)
	if prev.HubBaseURL != s.HubBaseURL || prev.HubAPIKey != s.HubAPIKey {
		p.acct.ResetCaches()
	}
	return nil
}

// ValidateSettings validates submitted plugin settings and normalizes local DB
// storage down to connection-only JSON.
func (p *Plugin) ValidateSettings(_ context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	_, norm, err := hubcfg.ParseAndValidateSettings(cfg.JSON)
	if err != nil {
		return nil, err
	}
	return norm, nil
}

// ValidateCredentials implements pluginsdk.Platform.
func (p *Plugin) ValidateCredentials(ctx context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	return p.acct.ValidateAndNormalizeCredentials(ctx, in), nil
}

// BuildQuotaRequest implements pluginsdk.QuotaReader.
func (p *Plugin) BuildQuotaRequest(ctx context.Context, in *pluginv1.BuildQuotaRequestRequest) (*pluginv1.BuildQuotaRequestResponse, error) {
	if err := p.acct.CheckAccountProxyReady(ctx, in.GetAccount()); err != nil {
		return nil, err
	}
	return acctpkg.BuildQuotaRequest(in, p.Settings())
}

// TestProxy implements pluginsdk.ProxyTester: antigravity-hub tests the proxy
// with agy.
func (p *Plugin) TestProxy(ctx context.Context, in *pluginv1.TestProxyRequest) (*pluginv1.TestProxyResponse, error) {
	return p.acct.TestProxy(ctx, in)
}

// ParseQuotaResponse implements pluginsdk.QuotaReader.
func (p *Plugin) ParseQuotaResponse(ctx context.Context, in *pluginv1.ParseQuotaResponseRequest) (*pluginv1.QuotaResult, error) {
	return p.acct.ParseAndCacheQuotaResponse(ctx, in)
}

// CheckModelAvailability implements pluginsdk.ModelAvailabilityChecker.
func (p *Plugin) CheckModelAvailability(ctx context.Context, in *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
	return p.acct.CheckModelAvailability(ctx, in)
}

// ClassifyError implements pluginsdk.ErrorClassifier.
func (p *Plugin) ClassifyError(ctx context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	return p.acct.ClassifyError(ctx, in)
}

// Health reports healthy status for the thin adapter process.
func (p *Plugin) Health(_ context.Context) (*pluginv1.HealthResponse, error) {
	return &pluginv1.HealthResponse{Healthy: true}, nil
}

// Shutdown implements pluginsdk.Shutdowner.
func (p *Plugin) Shutdown(_ context.Context) error { return nil }

// Host returns the bound pluginsdk.Host, or nil before Init.
func (p *Plugin) Host() pluginsdk.Host { return p.acct.Host() }

// AccountService returns the underlying account route and quota service.
func (p *Plugin) AccountService() *acctpkg.Service { return p.acct }

// Settings returns the active plugin settings snapshot.
func (p *Plugin) Settings() *hubcfg.Settings {
	if s := p.settings.Load(); s != nil {
		return s
	}
	return hubcfg.DefaultSettings()
}

func (p *Plugin) currentTime() time.Time {
	if ns := p.fixedNowUnixNano.Load(); ns != math.MinInt64 {
		return time.Unix(0, ns).UTC()
	}
	return p.now()
}
