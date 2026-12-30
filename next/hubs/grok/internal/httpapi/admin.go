package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

func (s *Server) registerAdmin() {
	api := hubhttp.MountConsole(s.router, hubhttp.Console{
		Store: s.cfg.Store.BaseStore, Valkey: s.cfg.Valkey, Auth: s.auth, GatewaySig: s.gwSig, Async: s.async,
		Overview:       s.overview,
		Settings:       func() any { return s.cfg.Engine.SettingsView() },
		UpdateSettings: s.cfg.Engine.UpdateSettings,
		TestProxy:      s.testProxy,
		RespondError:   s.respondError,
	})
	allow := api.Allow
	const read, write = authz.ActionRead, authz.ActionWrite

	for _, prefix := range []string{"/oauth/grok", "/oauth"} {
		allow("POST", prefix+"/start", authz.ResourceOAuth, write, s.startPKCE)
		allow("POST", prefix+"/exchange", authz.ResourceOAuth, write, s.exchangePKCE)
	}
	allow("POST", "/oauth/device/start", authz.ResourceOAuth, write, s.startDevice)
	allow("POST", "/oauth/device/poll", authz.ResourceOAuth, write, s.pollDevice)
	allow("POST", "/oauth/sso/convert", authz.ResourceOAuth, write, s.convertSSO)

	allow("GET", "/accounts", authz.ResourceAccounts, read, s.listAccounts)
	allow("POST", "/accounts/import", authz.ResourceAccounts, write, s.importAccount)
	allow("POST", "/accounts/summaries", authz.ResourceAccounts, read, s.accountSummaries)
	allow("GET", "/accounts/:id", authz.ResourceAccounts, read, s.withAccount(s.getAccount))
	allow("PATCH", "/accounts/:id", authz.ResourceAccounts, write, s.withAccount(s.patchAccount))
	allow("DELETE", "/accounts/:id", authz.ResourceAccounts, write, s.withAccount(s.deleteAccount))
	allow("POST", "/accounts/:id/rotate-key", authz.ResourceAccounts, write, s.withAccount(s.rotateKey))
	allow("POST", "/accounts/:id/reveal-key", authz.ResourceAccounts, write, s.withAccount(s.revealKey))
	allow("POST", "/accounts/:id/test", authz.ResourceAccounts, write, s.withAccount(s.testAccount))
	allow("POST", "/accounts/:id/refresh-usage", authz.ResourceAccounts, write, s.withAccount(s.refreshUsage))
}

func (s *Server) testProxy(ctx context.Context, in hubhttp.ProxyTestInput) (*hubhttp.ProxyTestResult, error) {
	res, err := s.cfg.Engine.TestProxy(ctx, engine.ProxyProbeInput{ProxyURL: in.ProxyURL, AccountID: in.AccountID})
	if err != nil {
		return nil, err // store.ErrNotFound is the shared one, which the console answers with 404
	}
	out := hubhttp.ProxyTestResult(*res)
	return &out, nil
}

func (s *Server) overview(ctx context.Context) (any, error) {
	stats, err := s.cfg.Store.GetAccountStats(ctx)
	if err != nil {
		return nil, err
	}
	return gin.H{
		"total_accounts":  stats.TotalAccounts,
		"active":          stats.ByStatus[store.StatusActive],
		"active_sessions": s.cfg.Engine.TotalActiveSessions(ctx),
		"rate_limited":    stats.ByStatus[store.StatusRateLimited],
		"auth_expired":    stats.ByStatus[store.StatusAuthExpired],
		"error":           stats.ByStatus[store.StatusError],
	}, nil
}
