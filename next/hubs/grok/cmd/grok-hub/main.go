// Command grok-hub runs the standalone hub for Grok subscription accounts: proxy, token refresh and console in one
// binary, together with the TLS helper it embeds.
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	grokbridge "github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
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
		log.Error(identity.GrokIdentity.ServiceName+" exited with error", "error", err.Error())
		os.Exit(1)
	}
}

func newLogger(level slog.Level) *slog.Logger {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)
	return log
}

// hub holds what is running so far. A failed start closes it in the order of a regular shutdown.
type hub struct {
	closers []hubhttp.Closer // latest start first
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

	compression := &grokbridge.Compression{}
	br, err := grokbridge.Start(ctx, bridge.Config{
		CLIBin:            cfg.CLIBin,
		StateDir:          cfg.StateDir,
		AllowPrivate:      cfg.AllowPrivateUpstream,
		AllowPrivateProxy: cfg.AllowPrivateProxy,
		MaxBodyBytes:      int64(cfg.MaxBodyMB) << 20,
		Logger:            log,
	}, compression)
	if err != nil {
		return none, err
	}
	h.onShutdown(hubhttp.CloseFunc("bridge", br.Close))

	api, err := h.startAPI(ctx, cfg, st, br, compression, log)
	if err != nil {
		return none, err
	}
	return hubhttp.RunOptions{
		ServiceName: identity.GrokIdentity.ServiceName,
		Addr:        cfg.ListenAddr,
		Handler:     api.Handler(),
		Logger:      log,
		LogAttrs:    []any{"schema", cfg.DBSchema, "cli_version", br.Health().Version},
		Closers:     h.closers,
		Lease:       h.lease,
		Valkey:      h.valkey,
	}, nil
}

// startAPI starts the engine and the HTTP API on top of the open store, bridge and Valkey.
func (h *hub) startAPI(ctx context.Context, cfg *config.Config, st *store.Store, br *bridge.Client, compression *grokbridge.Compression, log *slog.Logger) (*httpapi.Server, error) {
	enf, err := authz.NewEnforcer(ctx, st)
	if err != nil {
		return nil, err
	}
	eng, err := engine.New(ctx, engine.Config{Endpoints: cfg.Endpoints, Store: st, Valkey: h.valkey, Bridge: br, Logger: log, OnRequestCompression: compression.Enable})
	if err != nil {
		return nil, err
	}
	eng.Start()
	h.onShutdown(hubhttp.Closer{Name: "engine", Close: eng.Shutdown})

	api, err := httpapi.NewServer(httpapi.Config{
		Store:             st,
		Valkey:            h.valkey,
		Enforcer:          enf,
		Engine:            eng,
		MaxBodyMB:         cfg.MaxBodyMB,
		TrustedProxies:    cfg.TrustedProxies,
		AllowPrivateProxy: cfg.AllowPrivateProxy,
		Logger:            log,
	})
	if err != nil {
		return nil, err
	}
	h.onShutdown(hubhttp.Closer{Name: "api", Close: api.Shutdown})
	return api, nil
}
