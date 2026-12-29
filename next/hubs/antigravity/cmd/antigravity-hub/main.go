// Command antigravity-hub runs the standalone Google AI Pro / Ultra (Antigravity)
// dual-channel (uTLS / agy ACP) subscription hub and embedded Vue 3 admin console.
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	subhubconfig "github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	startupTimeout = 30 * time.Second
	cleanupTimeout = 20 * time.Second
)

func main() {
	log := newLogger(slog.LevelInfo)
	cfg, err := config.FromEnv()
	if err == nil {
		log = newLogger(subhubconfig.ParseLogLevel(cfg.LogLevel))
		err = run(cfg, log)
	}
	if err != nil {
		log.Error(identity.Identity.ServiceName+" exited with error", "error", err.Error())
		os.Exit(1)
	}
}

func newLogger(level slog.Level) *slog.Logger {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)
	return log
}

type hub struct {
	closers []hubhttp.Closer
	lease   *valkey.SingletonLeaseGuard
	valkey  *valkey.Client
}

func (h *hub) onShutdown(c hubhttp.Closer) { h.closers = append([]hubhttp.Closer{c}, h.closers...) }

func (h *hub) abort() {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	for _, c := range h.closers {
		_ = c.Close(ctx)
	}
	if h.lease != nil {
		_ = h.lease.Close()
	}
	if h.valkey != nil {
		_ = h.valkey.Close()
	}
}

func run(cfg *config.Config, log *slog.Logger) error {
	proc := hubhttp.NewProcess()
	defer proc.Stop()
	startupCtx, cancel := context.WithTimeout(context.Background(), startupTimeout)
	defer cancel()

	h := &hub{}
	opts, err := h.start(startupCtx, proc, cfg, log)
	if err != nil {
		h.abort()
		return err
	}
	return hubhttp.RunServer(proc, opts)
}

func (h *hub) start(ctx context.Context, proc *hubhttp.Process, cfg *config.Config, log *slog.Logger) (hubhttp.RunOptions, error) {
	var none hubhttp.RunOptions
	cipher, err := crypto.NewCipher(cfg.MasterKey)
	if err != nil {
		return none, err
	}
	if h.valkey, err = valkey.OpenFromConfig(cfg.Config); err != nil {
		return none, err
	}
	if err := h.valkey.Ping(ctx); err != nil {
		return none, hubcore.WrapConnError("valkey ping failed", err, cfg.RedisURL)
	}
	if h.lease, err = hubhttp.AcquireSingletonLease(ctx, proc, h.valkey, cfg.Config, log); err != nil {
		return none, err
	}

	st, err := store.Open(store.Options{
		DatabaseURL:      cfg.DatabaseURL,
		Schema:           cfg.DBSchema,
		MaxConns:         cfg.PGMaxConns,
		Cipher:           cipher,
		OnKeyInvalidated: h.valkey.InvalidateAPIKeys,
	})
	if err != nil {
		return none, err
	}
	h.onShutdown(hubhttp.CloseFunc("store", st.Close))
	if err := hubhttp.BootstrapStore(ctx, st.BaseStore, cfg.Config, log); err != nil {
		return none, err
	}

	api, err := h.startEngineAndAPI(ctx, cfg, st, log)
	if err != nil {
		return none, err
	}
	return hubhttp.RunOptions{
		ServiceName: identity.Identity.ServiceName,
		Addr:        cfg.ListenAddr,
		Handler:     api.Handler(),
		Logger:      log,
		LogAttrs:    []any{"schema", cfg.DBSchema},
		Closers:     h.closers,
		Lease:       h.lease,
		Valkey:      h.valkey,
	}, nil
}

func (h *hub) startEngineAndAPI(ctx context.Context, cfg *config.Config, st *store.Store, log *slog.Logger) (*httpapi.Server, error) {
	enf, err := authz.NewEnforcer(ctx, st)
	if err != nil {
		return nil, err
	}
	savedSettings, err := st.GetHubSettings(ctx)
	if err != nil {
		return nil, err
	}

	trPool := transport.NewPool(transport.PoolOptions{
		AllowPrivate:      cfg.AllowPrivateUpstream,
		AllowPrivateProxy: cfg.AllowPrivateProxy,
	})
	acpPool := acp.NewPool(acp.PoolConfig{
		StateDir: cfg.StateDir,
	})
	accounts := httpapi.NewStoreAccountBackend(st)

	eng, err := engine.New(engine.Config{
		Transport:     trPool,
		ACP:           acpPool,
		Accounts:      accounts,
		OAuthSessions: h.valkey,
		SessionSealer: st.OAuthSessions(),
		Endpoints: engine.Endpoints{
			OAuthAuthorizeURL: cfg.OAuthAuthorizeURL,
			OAuthTokenURL:     cfg.OAuthTokenURL,
			OAuthUserInfoURL:  cfg.OAuthUserInfoURL,
			UpstreamBaseURL:   cfg.UpstreamBaseURL,
		},
		CLIBin:          cfg.CLIBin,
		StateDir:        cfg.StateDir,
		AllowPrivate:    cfg.AllowPrivateUpstream,
		InitialSettings: savedSettings,
		Logger:          log,
	})
	if err != nil {
		_ = acpPool.Close(ctx)
		_ = trPool.Close(ctx)
		return nil, err
	}
	h.onShutdown(hubhttp.Closer{Name: "engine", Close: eng.Shutdown})

	api, err := httpapi.NewServer(ctx, httpapi.Config{
		Store:             st,
		Valkey:            h.valkey,
		Enforcer:          enf,
		Engine:            eng,
		AccountBackend:    accounts,
		MaxBodyMB:         cfg.MaxBodyMB,
		TrustedProxies:    cfg.TrustedProxies,
		AllowPrivateProxy: cfg.AllowPrivateProxy,
		SkipSettingsSync:  true,
		Logger:            log,
	})
	if err != nil {
		return nil, err
	}
	h.onShutdown(hubhttp.Closer{Name: "api", Close: api.Shutdown})
	return api, nil
}
