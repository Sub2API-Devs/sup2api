// Package engine runs grok-hub's accounts: it keeps their tokens fresh, sends every call to xAI as the one client the
// account appears to be, and translates what comes back into the standard error contract.
package engine

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/session"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	refreshTick        = time.Minute
	proactiveWindow    = 15 * time.Minute
	proactiveJitter    = time.Minute // accounts imported together must not refresh together
	proactiveParallel  = 4
	bookkeepingTimeout = 5 * time.Second
	defaultSSOPollGap  = 2 * time.Second
)

// Config wires an Engine. Store, Valkey and Bridge are required.
type Config struct {
	Endpoints grok.Endpoints
	Store     *store.Store
	Valkey    *valkey.Client
	Bridge    *bridge.Client
	Logger    *slog.Logger
	Now       func() time.Time
	// AllowPrivateProxy lets TestProxy try proxies on private addresses, like the setting of the same name elsewhere.
	AllowPrivateProxy bool
	// OnRequestCompression receives the setting whether large requests are compressed, at the start and on a change.
	OnRequestCompression func(enabled bool)
	// SSOPollGap is the wait between two token requests of a web login conversion (default 2 seconds).
	SSOPollGap time.Duration
}

// Engine is safe for concurrent use.
type Engine struct {
	cfg      Config
	log      *slog.Logger
	sessions *session.Store
	flows    *valkey.SealedFlowStore
	tokens   *hubcore.TokenRefresher
	settings atomic.Pointer[Settings]

	generations hubcore.Generations
	// settingsMu makes saving and publishing settings one step.
	settingsMu sync.Mutex

	tasks tasks
}

// New loads the saved settings and sessions. Start runs the background work.
func New(ctx context.Context, cfg Config) (*Engine, error) {
	if cfg.Store == nil || cfg.Valkey == nil || cfg.Bridge == nil {
		return nil, errors.New("engine: Store, Valkey and Bridge are required")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.OnRequestCompression == nil {
		cfg.OnRequestCompression = func(bool) {}
	}
	if cfg.SSOPollGap <= 0 {
		cfg.SSOPollGap = defaultSSOPollGap
	}
	e := &Engine{cfg: cfg, log: cfg.Logger, tasks: newTasks(), flows: valkey.NewSealedFlowStore(cfg.Valkey, cfg.Store.OAuthSessions())}
	raw, err := cfg.Store.GetHubSettings(ctx)
	if err != nil {
		return nil, err
	}
	settings, err := cfg.parseSettings(Settings{}, raw)
	if err != nil {
		return nil, err
	}
	e.publish(&settings)
	if e.sessions, err = session.Open(ctx, cfg.Valkey, cfg.Store.SessionSealer(), cfg.Now, cfg.Logger); err != nil {
		return nil, err
	}
	e.tokens, err = hubcore.NewTokenRefresher(hubcore.TokenRefresherConfig{
		Backend: tokenBackend{e},
		Refresh: e.refreshToken,
		Now:     cfg.Now,
		// Not a new generation: the call that ran into this still has its outcome to record.
		OnAccessLost: e.sessions.Purge,
	})
	return e, err
}

// Start runs the token refresh and the cleanup of expired sessions until Shutdown.
func (e *Engine) Start() {
	e.tasks.run(func(ctx context.Context) { every(ctx, refreshTick, e.refreshExpiring) })
	e.tasks.run(func(ctx context.Context) {
		every(ctx, session.SweepInterval, func(context.Context) { e.sessions.Sweep() })
	})
}

func every(ctx context.Context, interval time.Duration, run func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run(ctx)
		}
	}
}

// Shutdown ends the background work and waits for it and for running token refreshes, until they are saved. Call it
// before closing the bridge and the store.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.tasks.close()
	return errors.Join(e.tokens.Close(ctx), e.tasks.wait(ctx))
}

// WaitIdle waits for the work requests left behind, such as the usage query of a new login. After Start it returns
// only once Shutdown was called.
func (e *Engine) WaitIdle(ctx context.Context) error { return e.tasks.wait(ctx) }

// BridgeHealthy reports whether calls can be sent.
func (e *Engine) BridgeHealthy() bool { return e.cfg.Bridge.Health().Healthy }

// AccountChanged must be called after an account was authorized again, edited or deleted. sessionReset drops its
// conversations, and what the calls still running would write back.
func (e *Engine) AccountChanged(ctx context.Context, accountID int64, sessionReset bool) {
	e.tokens.Forget(accountID)
	if sessionReset {
		_ = e.generations.Advance(accountID, func() (bool, error) { return true, nil },
			func(uint64) { e.sessions.Purge(ctx, accountID) })
	}
}

// ActiveSessions counts the conversations an account has open.
func (e *Engine) ActiveSessions(ctx context.Context, accountID int64) int {
	return e.sessions.ActiveSessions(ctx, accountID, e.Settings().sessionTTL())
}

// clientOf returns the identity an account's calls carry.
func (e *Engine) clientOf(o store.ClientOverrides) grok.ClientIdentity {
	own := grok.ClientIdentity{Version: o.ClientVersion, Identifier: o.ClientIdentifier, UserAgent: o.UserAgent}
	return own.Resolve(e.Settings().client())
}

// baseURLOf returns the API root for a call of an account.
func (e *Engine) baseURLOf(o store.ClientOverrides, kind grok.Kind) string {
	return e.cfg.Endpoints.TargetBaseURL(cmp.Or(o.BaseURL, e.Settings().DefaultBaseURL), kind)
}

// cookieScopeOf separates the helper's connections per account and login.
func cookieScopeOf(acc *store.AccountRuntime) string {
	return "account:" + strconv.FormatInt(acc.ID, 10) + ":" + hubcore.ShortSHA256Hex(acc.UserID, 8)
}

// TotalActiveSessions counts the conversations open on all accounts.
func (e *Engine) TotalActiveSessions(ctx context.Context) int {
	return e.sessions.TotalActiveSessions(ctx, e.Settings().sessionTTL())
}
