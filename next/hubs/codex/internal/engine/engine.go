package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	codexbridge "github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/clientsim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	defaultProactiveRefreshInterval = 2 * time.Minute
	defaultProactiveRefreshWindow   = 10 * time.Minute
	defaultEnsureValidWindow        = 5 * time.Minute
	defaultKVSweepInterval          = 60 * time.Second
)

// Config configures the single-instance codex-hub simulation, OAuth, refresh, and telemetry Engine.
type Config struct {
	Endpoints                Endpoints
	Bridge                   *bridge.Client
	BridgeConfig             bridge.Config
	Accounts                 AccountBackend
	Persistence              PersistenceKV
	OAuthSessions            OAuthSessionStore
	SessionSealer            SessionSealer
	Locker                   DistributedLocker
	InitialSettings          json.RawMessage
	ProactiveRefreshInterval time.Duration
	ProactiveRefreshWindow   time.Duration
	EnsureValidWindow        time.Duration
	KVSweepInterval          time.Duration
	DisableProactiveLoop     bool // neither refreshes tokens nor looks up proxy time zones in the background
	// ProxyPolicy checks a proxy URL against the address policy of the hub and returns it normalized and in a form
	// for display. TestProxy refuses to run without it.
	ProxyPolicy      func(rawURL string) (normalized, display string, err error)
	AutoResetDelay   *time.Duration
	UsageRetryDelays []time.Duration
	Clock            func() time.Time
	Logger           *slog.Logger
}

// Engine is the high-level single-client Codex 0.180.0 wire simulation, OAuth,
// singleflight token refresh, quota/reset-credit, and background telemetry facade.
type Engine struct {
	cfg             Config
	ep              Endpoints
	clock           func() time.Time
	log             *slog.Logger
	accounts        AccountBackend
	persistence     PersistenceKV
	oauthStore      OAuthSessionStore
	sealer          SessionSealer
	locker          DistributedLocker
	refreshInterval time.Duration
	refreshWindow   time.Duration
	ensureWindow    time.Duration
	sweepInterval   time.Duration

	serverTimezone    *time.Location
	proxyTimezoneWake chan struct{}

	settings    atomic.Pointer[persona.Settings]
	host        *LocalHost
	bridge      *bridge.Client
	ownsBr      bool
	sim         *clientsim.Simulator
	acctSvc     *account.Service
	quotaWriter *quotaSnapshotWorker

	usageCacheMu sync.RWMutex
	usageCache   map[int64]cachedUsageEntry

	refresher *hubcore.TokenRefresher

	lifecycleMu sync.Mutex
	started     bool
	closed      bool
	bgCtx       context.Context
	bgCancel    context.CancelFunc
	bgWG        sync.WaitGroup
}

// New validates initial settings and constructs a decoupled single-instance Engine.
func New(cfg Config) (*Engine, error) {
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	initialSettings := persona.DefaultSettings()
	if len(cfg.InitialSettings) > 0 {
		parsed, _, err := persona.ParseAndValidateSettings(cfg.InitialSettings)
		if err != nil {
			return nil, err
		}
		initialSettings = parsed
	}

	e := &Engine{
		cfg:             cfg,
		ep:              cfg.Endpoints.Normalized(),
		clock:           clock,
		log:             log,
		accounts:        cfg.Accounts,
		persistence:     cfg.Persistence,
		oauthStore:      cfg.OAuthSessions,
		sealer:          cfg.SessionSealer,
		locker:          cfg.Locker,
		refreshInterval: cmp.Or(cfg.ProactiveRefreshInterval, defaultProactiveRefreshInterval),
		refreshWindow:   cmp.Or(cfg.ProactiveRefreshWindow, defaultProactiveRefreshWindow),
		ensureWindow:    cmp.Or(cfg.EnsureValidWindow, defaultEnsureValidWindow),
		sweepInterval:   cmp.Or(cfg.KVSweepInterval, defaultKVSweepInterval),
		bridge:          cfg.Bridge,
		usageCache:      make(map[int64]cachedUsageEntry),

		serverTimezone:    codexprim.ServerTimezone(),
		proxyTimezoneWake: make(chan struct{}, 1),
	}
	e.settings.Store(initialSettings)
	refresher, err := hubcore.NewTokenRefresher(hubcore.TokenRefresherConfig{
		Backend:      refreshBackend{e},
		Refresh:      e.requestRefresh,
		EnsureWindow: e.ensureWindow,
		Now:          e.now,
		OnRejected:   e.onRefreshRejected,
	})
	if err != nil {
		return nil, err
	}
	e.refresher = refresher
	e.quotaWriter = newQuotaSnapshotWorker(e.accounts)

	e.sim = clientsim.New(clientsim.Config{
		Endpoints:       e.ep,
		OfficialVersion: OfficialVersion,
		Clock:           e.now,
		Settings:        e.Settings,
		OnAccountPlanVerified: func(ctx context.Context, accountID int64, planType string) {
			e.onPlanVerified(ctx, accountID, planType)
		},
		OnRateLimitsObserved: func(accountID int64, obs account.ObservedRateLimits) {
			e.observeRateLimits(accountID, obs)
		},
	})

	e.acctSvc = account.NewService(account.ServiceConfig{
		Endpoints:           e.ep,
		Host:                func() pluginsdk.Host { return e.host },
		Settings:            e.Settings,
		Now:                 e.now,
		Log:                 func() *slog.Logger { return e.log },
		DecorateAux:         e.sim.AuxDecorator(),
		RecordAuxCookies:    e.sim.AuxCookieRecorder(),
		OnSessionReset:      e.sim.RotateSessionSlots,
		ExecuteResetConsume: e.executeAutoResetConsume,
		AutoResetDelay:      cfg.AutoResetDelay,
	})
	return e, nil
}

// Start initializes LocalHost (preloading durable Valkey state), starts the CLI bridge
// if not externally provided, activates the 0.180.0 Simulator, and starts background loops.
func (e *Engine) Start(ctx context.Context) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	if e.closed {
		return errors.New("engine: cannot restart a shut down engine")
	}
	if e.started {
		return nil
	}

	host, err := NewLocalHost(LocalHostConfig{
		Bridge:          e.bridge,
		Accounts:        e.accounts,
		Persistence:     e.persistence,
		Locker:          e.locker,
		Clock:           e.now,
		Logger:          e.log,
		RefreshOn401:    e.refreshAccountOn401,
		RefreshQuota:    e.refreshQuotaByID,
		EnqueueQuota:    e.enqueueQuotaSnapshot,
		DirectForbidden: e.directForbidden,
	})
	if err != nil {
		return err
	}
	if err := host.Preload(ctx); err != nil {
		_ = host.Close()
		return err
	}

	if err := e.attachOrStartBridge(ctx, host); err != nil {
		_ = host.Close()
		return err
	}
	e.host = host

	if err := e.sim.Init(ctx, host); err != nil {
		if e.ownsBr && e.bridge != nil {
			_ = e.bridge.Close()
			e.bridge = nil
		}
		_ = host.Close()
		e.host = nil
		return err
	}
	e.syncAccountTelemetryModes(ctx)
	e.sim.Configure(ctx, e.Settings())
	e.acctSvc.SyncAccountPolicies(ctx)

	e.bgCtx, e.bgCancel = context.WithCancel(context.Background())
	e.quotaWriter.start(e.bgCtx, &e.bgWG)
	e.startBackgroundLoops()
	e.started = true
	return nil
}

func (e *Engine) attachOrStartBridge(ctx context.Context, host *LocalHost) error {
	if e.bridge == nil {
		bCfg := e.cfg.BridgeConfig
		if bCfg.Logger == nil {
			bCfg.Logger = e.log
		}
		bCfg.OnStdoutLine = composeBridgeStdoutHook(e.sim.ObserveBridgeLine, bCfg.OnStdoutLine)
		br, err := codexbridge.Start(ctx, bCfg)
		if err != nil {
			return err
		}
		e.bridge = br
		e.ownsBr = true
	} else {
		e.bridge.SetOnStdoutLine(composeBridgeStdoutHook(e.sim.ObserveBridgeLine, e.bridge.OnStdoutLine()))
	}
	host.SetBridge(e.bridge)
	return nil
}

func (e *Engine) startBackgroundLoops() {
	if e.sweepInterval > 0 {
		e.bgWG.Add(1)
		go func() {
			defer e.bgWG.Done()
			e.runKVSweepLoop()
		}()
	}
	if !e.cfg.DisableProactiveLoop && e.accounts != nil && e.refreshInterval > 0 {
		e.bgWG.Add(1)
		go func() {
			defer e.bgWG.Done()
			e.runProactiveRefreshLoop()
		}()
	}
	if !e.cfg.DisableProactiveLoop && e.accounts != nil {
		e.bgWG.Go(e.runProxyTimezoneLoop)
	}
}

func (e *Engine) runKVSweepLoop() {
	ticker := time.NewTicker(e.sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-e.bgCtx.Done():
			return
		case <-ticker.C:
			if e.host != nil {
				e.host.SweepExpired(e.now())
			}
		}
	}
}

// Shutdown drains background refresh, automation, quota writer, telemetry shards, CLI bridge, and LocalHost cleanly.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.lifecycleMu.Lock()
	if e.closed {
		e.lifecycleMu.Unlock()
		return nil
	}
	e.closed = true
	bgCancel := e.bgCancel
	br := e.bridge
	ownsBr := e.ownsBr
	host := e.host
	e.lifecycleMu.Unlock()

	e.acctSvc.Shutdown(ctx)
	if bgCancel != nil {
		bgCancel()
	}
	e.bgWG.Wait()
	refreshErr := e.refresher.Close(ctx) // needs the bridge and the store
	if e.quotaWriter != nil {
		e.quotaWriter.drain(ctx)
	}

	e.sim.StopBackground()
	var brErr error
	if ownsBr && br != nil {
		brErr = br.Close()
	}
	simErr := e.sim.Shutdown(ctx)
	var hostErr error
	if host != nil {
		hostErr = host.Close()
	}
	return errors.Join(refreshErr, simErr, brErr, hostErr)
}
