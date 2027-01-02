package httpapi

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

func (s *Server) registerAdminAndOAuthRoutes() {
	api := hubhttp.MountConsole(s.router, hubhttp.Console{
		Store: s.store.BaseStore, Valkey: s.valkey, Auth: s.authSvc, GatewaySig: s.gwSig, Async: s.async, SessionTTL: s.sessionTTL,
		Overview:       s.overview,
		Settings:       func() any { return formatSettingsResponse(s.eng.Settings(), s.eng.ServerTimezone()) },
		UpdateSettings: s.updateSettings,
		TestProxy:      s.handleTestProxy,
		OnKeyDeleted:   s.wsSessions.RevokeAPIKey,
		RespondError:   s.respondEngineError,
	})
	s.registerOAuthRoutes(api)

	api.Allow("GET", "/accounts", authz.ResourceAccounts, authz.ActionRead, s.handleListAccounts)
	api.Allow("POST", "/accounts/import", authz.ResourceAccounts, authz.ActionWrite, s.handleImportAccount)
	api.Allow("POST", "/accounts/summaries", authz.ResourceAccounts, authz.ActionRead, s.handleAccountSummaries)
	api.Allow("GET", "/accounts/:id", authz.ResourceAccounts, authz.ActionRead, s.handleGetAccount)
	api.Allow("PATCH", "/accounts/:id", authz.ResourceAccounts, authz.ActionWrite, s.handlePatchAccount)
	api.Allow("DELETE", "/accounts/:id", authz.ResourceAccounts, authz.ActionWrite, s.handleDeleteAccount)
	api.Allow("POST", "/accounts/:id/rotate-key", authz.ResourceAccounts, authz.ActionWrite, s.handleRotateAccountKey)
	api.Allow("POST", "/accounts/:id/reveal-key", authz.ResourceAccounts, authz.ActionWrite, s.handleRevealAccountKey)
	api.Allow("POST", "/accounts/:id/test", authz.ResourceAccounts, authz.ActionWrite, s.handleTestAccount)
	api.Allow("POST", "/accounts/:id/refresh-usage", authz.ResourceAccounts, authz.ActionWrite, s.handleRefreshAccountUsage)
	api.Allow("POST", "/accounts/:id/reset-credits/consume", authz.ResourceAccounts, authz.ActionWrite, s.handleAdminConsumeResetCredit)

}

func formatSettingsResponse(cur *engine.Settings, serverTimezone string) gin.H {
	resolved := (engine.AccountCredentials{}).ResolveAgent(cur)
	sSize, sTTL := cur.SessionPoolValues()
	tSize, tTTL := cur.TurnPoolValues()
	wsEnabled := cur.EffectiveNativeWebSocket()
	effOrig := cmp.Or(cur.Originator, resolved.Originator)
	effUA := cmp.Or(cur.UserAgent, resolved.UserAgent)

	return gin.H{
		"originator":                effOrig,
		"default_originator":        effOrig,
		"configured_originator":     cur.Originator,
		"user_agent":                effUA,
		"default_user_agent":        effUA,
		"configured_user_agent":     cur.UserAgent,
		"session_pool_size":         sSize,
		"session_ttl_minutes":       sTTL,
		"turn_pool_size":            tSize,
		"turn_ttl_minutes":          tTTL,
		"native_websocket":          wsEnabled,
		"native_websocket_enabled":  wsEnabled,
		"ws_max_connections":        cur.EffectiveWSMaxConnections(),
		"telemetry_enabled":         cur.EffectiveTelemetryEnabled(),
		"encrypted_rectify_enabled": cur.EffectiveEncryptedRectifyEnabled(),
		"auto_reset_enabled":        cur.EffectiveAutoResetEnabled(),
		"auto_reset_threshold_dir":  cur.EffectiveAutoResetThresholdDir(),
		"auto_reset_days":           cur.EffectiveAutoResetDays(),
		"auto_credits_enabled":      cur.EffectiveAutoCreditsEnabled(),
		"require_proxy":             cur.EffectiveRequireProxy(),
		"timezone":                  cur.Timezone,
		"server_timezone":           serverTimezone,
	}
}

func (s *Server) overview(ctx context.Context) (any, error) {
	stats, err := s.store.GetOverviewStats(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := s.store.ListAccountStatuses(ctx)
	if err != nil {
		return nil, err
	}
	var telemetryOnline int64
	for _, a := range accounts {
		ts := s.eng.AccountTelemetryStatus(a.ID)
		if ts.TelemetryActive || ts.ActiveSessions > 0 {
			telemetryOnline++
		}
	}
	return gin.H{
		"total_accounts":   stats.TotalAccounts,
		"active":           stats.ActiveAccounts,
		"telemetry_online": telemetryOnline,
		"rate_limited":     stats.RateLimitedAccounts,
		"auth_expired":     stats.AuthExpiredAccounts,
		"error":            stats.ErrorAccounts,
	}, nil
}

// updateSettings changes the submitted fields; what a request leaves out stays as it is stored.
func (s *Server) updateSettings(ctx context.Context, raw []byte) error {
	if err := s.eng.CheckSubmittedIdentity(raw); err != nil {
		return hubhttp.InvalidSettings(err)
	}
	stored, err := s.store.GetHubSettings(ctx)
	if err != nil {
		return err
	}
	merged := map[string]json.RawMessage{}
	for _, doc := range [][]byte{stored, raw} {
		norm, err := s.eng.ValidateSettings(doc)
		if err != nil {
			return hubhttp.InvalidSettings(err)
		}
		if len(norm) > 0 {
			doc = norm
		}
		if err := json.Unmarshal(doc, &merged); err != nil {
			return hubhttp.InvalidSettings(err)
		}
	}
	next, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	if err := s.store.SaveHubSettings(ctx, next); err != nil {
		return err
	}
	if err := s.eng.UpdateSettings(ctx, next); err != nil {
		return hubhttp.InvalidSettings(err)
	}
	return nil
}
