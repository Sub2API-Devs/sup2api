// Command grok-hub runs the standalone hub for Grok subscription accounts: proxy, token refresh and console in one
// binary, together with the TLS helper it embeds.
package main

import (
	"context"

	grokbridge "github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubmain"
)

func main() {
	hubmain.Main(hubmain.Hub[*config.Config]{Identity: identity.GrokIdentity, LoadConfig: config.FromEnv, Start: start})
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

	compression := &grokbridge.Compression{}
	br, err := grokbridge.Start(ctx, bridge.Config{
		CLIBin:            cfg.CLIBin,
		StateDir:          cfg.StateDir,
		AllowPrivate:      cfg.AllowPrivateUpstream,
		AllowPrivateProxy: cfg.AllowPrivateProxy,
		MaxBodyBytes:      int64(cfg.MaxBodyMB) << 20,
		Logger:            rt.Log,
	}, compression)
	if err != nil {
		return none, err
	}
	rt.OnShutdown("bridge", func(context.Context) error { return br.Close() })

	api, err := startAPI(ctx, rt, cfg, st, br, compression)
	if err != nil {
		return none, err
	}
	return hubmain.Service{Handler: api.Handler(), LogAttrs: []any{"cli_version", br.Health().Version}}, nil
}

// startAPI starts the engine and the HTTP API on top of the open store, bridge and Valkey.
func startAPI(ctx context.Context, rt *hubmain.Runtime, cfg *config.Config, st *store.Store, br *bridge.Client, compression *grokbridge.Compression) (*httpapi.Server, error) {
	enf, err := authz.NewEnforcer(ctx, st)
	if err != nil {
		return nil, err
	}
	eng, err := engine.New(ctx, engine.Config{
		Endpoints:            cfg.Endpoints,
		Store:                st,
		Valkey:               rt.Valkey,
		Bridge:               br,
		Logger:               rt.Log,
		AllowPrivateProxy:    cfg.AllowPrivateProxy,
		OnRequestCompression: compression.Enable,
	})
	if err != nil {
		return nil, err
	}
	eng.Start()
	rt.OnShutdown("engine", eng.Shutdown)

	api, err := httpapi.NewServer(httpapi.Config{
		Store:             st,
		Valkey:            rt.Valkey,
		Enforcer:          enf,
		Engine:            eng,
		MaxBodyMB:         cfg.MaxBodyMB,
		TrustedProxies:    cfg.TrustedProxies,
		AllowPrivateProxy: cfg.AllowPrivateProxy,
		Logger:            rt.Log,
	})
	if err != nil {
		return nil, err
	}
	rt.OnShutdown("api", api.Shutdown)
	return api, nil
}
