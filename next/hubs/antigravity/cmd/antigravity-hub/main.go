// Command antigravity-hub runs the standalone Google AI Pro / Ultra (Antigravity)
// dual-channel (uTLS / agy ACP) subscription hub and embedded Vue 3 admin console.
package main

import (
	"context"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubmain"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

func main() {
	hubmain.Main(hubmain.Hub[*config.Config]{Identity: identity.Identity, LoadConfig: config.FromEnv, Start: start})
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

	api, err := startAPI(ctx, rt, cfg, st)
	if err != nil {
		return none, err
	}
	return hubmain.Service{Handler: api.Handler()}, nil
}

func startAPI(ctx context.Context, rt *hubmain.Runtime, cfg *config.Config, st *store.Store) (*httpapi.Server, error) {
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
		Transport:  trPool,
		ACP:        acpPool,
		Accounts:   accounts,
		OAuthFlows: valkey.NewSealedFlowStore(rt.Valkey, st.OAuthSessions()),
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
		Logger:          rt.Log,
	})
	if err != nil {
		_ = acpPool.Close(ctx)
		_ = trPool.Close(ctx)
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
