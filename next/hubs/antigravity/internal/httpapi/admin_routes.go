package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

func (s *Server) registerAdminAndOAuthRoutes() {
	api := hubhttp.MountConsole(s.router, hubhttp.Console{
		Store: s.store.BaseStore, Valkey: s.valkey, Auth: s.authSvc, GatewaySig: s.gwSig, Async: s.async, SessionTTL: s.sessionTTL,
		Overview:       s.overview,
		Settings:       func() any { return s.eng.Settings() },
		UpdateSettings: s.updateSettings,
		RespondError:   s.respondControlError,
	})
	api.Allow("POST", "/oauth/google/start", authz.ResourceOAuth, authz.ActionWrite, s.handleOAuthGoogleStart)
	api.Allow("POST", "/oauth/google/exchange", authz.ResourceOAuth, authz.ActionWrite, s.handleOAuthGoogleExchange)

	api.Allow("GET", "/accounts", authz.ResourceAccounts, authz.ActionRead, s.handleListAccounts)
	api.Allow("POST", "/accounts/import", authz.ResourceAccounts, authz.ActionWrite, s.handleImportAccount)
	api.Allow("POST", "/accounts/summaries", authz.ResourceAccounts, authz.ActionRead, s.handleAccountSummaries)
	api.Allow("GET", "/accounts/:id", authz.ResourceAccounts, authz.ActionRead, s.handleGetAccount)
	api.Allow("PATCH", "/accounts/:id", authz.ResourceAccounts, authz.ActionWrite, s.handlePatchAccount)
	api.Allow("DELETE", "/accounts/:id", authz.ResourceAccounts, authz.ActionWrite, s.handleDeleteAccount)
	api.Allow("POST", "/accounts/:id/rotate-key", authz.ResourceAccounts, authz.ActionWrite, s.handleRotateAccountKey)
	api.Allow("POST", "/accounts/:id/reveal-key", authz.ResourceAccounts, authz.ActionWrite, s.handleRevealAccountKey)
	api.Allow("POST", "/accounts/:id/test", authz.ResourceAccounts, authz.ActionWrite, s.handleAdminTestAccount)
	api.Allow("POST", "/accounts/:id/refresh-usage", authz.ResourceAccounts, authz.ActionWrite, s.handleRefreshAccountUsage)
	api.Allow("POST", "/accounts/:id/check-egress", authz.ResourceAccounts, authz.ActionWrite, s.handleCheckAccountEgress)

	api.Allow("POST", "/egress/check", authz.ResourceAccounts, authz.ActionWrite, s.handleAdhocEgressCheck)
	api.Allow("POST", "/proxies/test", authz.ResourceAccounts, authz.ActionWrite, s.handleProxyTest)
}

func (s *Server) overview(ctx context.Context) (any, error) {
	stats, err := s.store.GetOverviewStats(ctx)
	if err != nil {
		return nil, err
	}
	return gin.H{
		"total_accounts":        stats.TotalAccounts,
		"active":                stats.ActiveAccounts,
		"active_sessions":       s.eng.ActiveSessionsCount(),
		"rate_limited":          stats.RateLimitedAccounts,
		"auth_expired":          stats.AuthExpiredAccounts,
		"error":                 stats.ErrorAccounts,
		"verification_required": stats.VerificationRequired,
		"banned":                stats.BannedAccounts,
	}, nil
}

func (s *Server) updateSettings(ctx context.Context, raw []byte) error {
	canonical, err := s.eng.ValidateSettings(raw)
	if err != nil {
		return hubhttp.InvalidSettings(err)
	}
	if err := s.store.SaveHubSettings(ctx, canonical); err != nil {
		return err
	}
	if err := s.eng.UpdateSettings(canonical); err != nil {
		return hubhttp.InvalidSettings(err)
	}
	return nil
}
