// Command codex-hub runs the standalone Codex 0.180.0 single-client proxy,
// background telemetry engine, and Vue 3 + Element Plus administration console.
package main

import (
	"context"

	codexbridge "github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubmain"
)

func main() {
	hubmain.Main(hubmain.Hub[*config.Config]{Identity: identity.CodexIdentity, LoadConfig: config.FromEnv, Start: start})
}

func start(ctx context.Context, rt *hubmain.Runtime, cfg *config.Config) (hubmain.Service, error) {
	var none hubmain.Service
	st, err := store.Open(store.Options{
		DatabaseURL:      cfg.DatabaseURL,
		Schema:           cfg.DBSchema,
		MaxConns:         cfg.PGMaxConns,
		Cipher:           rt.Cipher,
		OnKeyInvalidated: rt.Valkey.InvalidateAPIKeys,
	})
	if err != nil {
		return none, err
	}
	if err := rt.UseStore(ctx, st.BaseStore); err != nil {
		return none, err
	}

	br, err := codexbridge.Start(ctx, bridge.Config{
		CLIBin:            cfg.CLIBin,
		StateDir:          cfg.StateDir,
		AllowPrivate:      cfg.AllowPrivateUpstream,
		AllowPrivateProxy: cfg.AllowPrivateProxy,
		MaxBodyBytes:      int64(cfg.MaxBodyMB) << 20,
		Logger:            rt.Log,
	})
	if err != nil {
		return none, err
	}
	rt.OnShutdown("bridge", func(context.Context) error { return br.Close() })

	api, err := startAPI(ctx, rt, cfg, st, br)
	if err != nil {
		return none, err
	}
	return hubmain.Service{Handler: api.Handler(), LogAttrs: []any{"cli_version", br.Health().Version}}, nil
}

// startAPI starts the engine and the HTTP API on top of the open store, bridge and Valkey.
func startAPI(ctx context.Context, rt *hubmain.Runtime, cfg *config.Config, st *store.Store, br *bridge.Client) (*httpapi.Server, error) {
	enf, err := authz.NewEnforcer(ctx, st)
	if err != nil {
		return nil, err
	}
	savedSettings, err := st.GetHubSettings(ctx)
	if err != nil {
		return nil, err
	}
	accounts, kv := httpapi.NewStoreAccountBackend(st), httpapi.NewValkeyEngineAdapter(rt.Valkey)
	eng, err := engine.New(engine.Config{
		Endpoints:       engine.Endpoints{Auth: cfg.AuthBaseURL, ChatGPT: cfg.ChatGPTBaseURL},
		Bridge:          br,
		Accounts:        accounts,
		Persistence:     kv,
		OAuthSessions:   kv,
		SessionSealer:   st.OAuthSessions(),
		Locker:          kv,
		InitialSettings: savedSettings,
		ProxyPolicy:     httpapi.BuildProxyPolicy(cfg.AllowPrivateProxy),
		Logger:          rt.Log,
	})
	if err != nil {
		return nil, err
	}
	st.SetNewAccountIdentity(eng.NewAccountIdentity)
	if err := eng.Start(ctx); err != nil {
		return nil, err
	}
	rt.OnShutdown("engine", eng.Shutdown)

	api, err := httpapi.NewServer(ctx, httpapi.Config{
		Store:             st,
		Valkey:            rt.Valkey,
		Enforcer:          enf,
		Engine:            eng,
		AccountBackend:    accounts,
		MaxBodyMB:         cfg.MaxBodyMB,
		TrustedProxies:    cfg.TrustedProxies,
		AllowPrivateProxy: cfg.AllowPrivateProxy,
		SkipSettingsSync:  true,
		Logger:            rt.Log,
	})
	if err != nil {
		return nil, err
	}
	rt.OnShutdown("api", api.Shutdown)
	return api, nil
}
