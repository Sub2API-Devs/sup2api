package httpapi

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/valkey"
)

type adminLoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type createAPIKeyRequest struct {
	Name string `json:"name"`
}

func (s *Server) registerAdminAndOAuthRoutes() {
	s.router.POST("/api/v1/admin/login", s.handleAdminLogin)

	api := s.router.Group("/api/v1")
	api.Use(s.authSvc.AuthMiddleware())

	api.POST("/admin/logout", s.handleAdminLogout)
	api.GET("/admin/me", s.authSvc.RequirePermission(authz.ResourceAdmin, authz.ActionRead), s.handleAdminMe)
	api.GET("/overview", s.authSvc.RequirePermission(authz.ResourceOverview, authz.ActionRead), s.handleOverview)

	s.registerOAuthRoutes(api)

	api.GET("/accounts", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionRead), s.handleListAccounts)
	api.POST("/accounts/import", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleImportAccount)
	api.POST("/accounts/summaries", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionRead), s.handleAccountSummaries)
	api.GET("/accounts/:id", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionRead), s.handleGetAccount)
	api.PATCH("/accounts/:id", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handlePatchAccount)
	api.DELETE("/accounts/:id", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleDeleteAccount)
	api.POST("/accounts/:id/rotate-key", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleRotateAccountKey)
	api.POST("/accounts/:id/reveal-key", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleRevealAccountKey)
	api.POST("/accounts/:id/test", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleTestAccount)
	api.POST("/accounts/:id/refresh-usage", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleRefreshAccountUsage)
	api.POST("/accounts/:id/reset-credits/consume", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleAdminConsumeResetCredit)

	api.GET("/api-keys", s.authSvc.RequirePermission(authz.ResourceAPIKeys, authz.ActionRead), s.handleListAPIKeys)
	api.POST("/api-keys", s.authSvc.RequirePermission(authz.ResourceAPIKeys, authz.ActionWrite), s.handleCreateAPIKey)
	api.DELETE("/api-keys/:id", s.authSvc.RequirePermission(authz.ResourceAPIKeys, authz.ActionWrite), s.handleDeleteAPIKey)

	api.GET("/settings", s.authSvc.RequirePermission(authz.ResourceSettings, authz.ActionRead), s.handleGetSettings)
	api.PUT("/settings", s.authSvc.RequirePermission(authz.ResourceSettings, authz.ActionWrite), s.handlePutSettings)
}

func (s *Server) handleAdminLogin(c *gin.Context) {
	var req adminLoginRequest
	if !bindRequiredJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	clientIP := c.ClientIP()
	allowed, rlErr := s.valkey.CheckLoginAllowed(ctx, clientIP, req.Username)
	if rlErr != nil {
		respondError(c, http.StatusServiceUnavailable, "service_unavailable", "Session store unavailable / 会话存储不可用")
		return
	}
	if !allowed {
		respondError(c, http.StatusTooManyRequests, "rate_limited", "Too many failed login attempts, please try again later / 登录失败次数过多，请稍后再试")
		return
	}

	user, err := s.store.AuthenticateUser(ctx, req.Username, req.Password)
	if err != nil {
		if errors.Is(err, store.ErrInvalidCredentials) || errors.Is(err, store.ErrUserDisabled) {
			_ = s.valkey.RecordLoginFailure(ctx, clientIP, req.Username, valkey.DefaultLoginLockoutWindow)
			respondError(c, http.StatusUnauthorized, "invalid_credentials", "Invalid username or password / 用户名或密码错误")
			return
		}
		s.respondEngineError(c, err)
		return
	}
	_ = s.valkey.ClearLoginFailures(ctx, clientIP, req.Username)

	tok, err := s.valkey.CreateSession(ctx, user.ID, user.Role, s.sessionTTL)
	if err != nil {
		respondError(c, http.StatusServiceUnavailable, "service_unavailable", "Session store unavailable / 会话存储不可用")
		return
	}
	respondData(c, http.StatusOK, gin.H{
		"token": tok,
		"user": gin.H{
			"id":       user.ID,
			"username": user.Username,
			"role":     user.Role,
		},
	})
}

func (s *Server) handleAdminLogout(c *gin.Context) {
	p, ok := authz.PrincipalFrom(c)
	if !ok {
		respondError(c, http.StatusUnauthorized, "unauthorized", "Authentication required / 需要登录")
		return
	}
	if p.Kind != authz.PrincipalSession {
		respondError(c, http.StatusForbidden, "forbidden", "Console session required / 仅支持控制台会话登出")
		return
	}
	if p.RawToken != "" {
		if err := s.valkey.DeleteSession(c.Request.Context(), p.RawToken); err != nil {
			respondError(c, http.StatusServiceUnavailable, "service_unavailable", "Session store unavailable / 会话存储不可用")
			return
		}
	}
	respondData(c, http.StatusOK, gin.H{"ok": true})
}

func (s *Server) handleAdminMe(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	if p.Kind != authz.PrincipalSession || p.UserID <= 0 {
		respondData(c, http.StatusOK, gin.H{
			"id":       int64(0),
			"username": "api-key",
			"role":     "admin",
		})
		return
	}
	user, err := s.store.GetUserByID(c.Request.Context(), p.UserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respondError(c, http.StatusUnauthorized, "unauthorized", "User no longer exists / 用户不存在")
			return
		}
		s.respondEngineError(c, err)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(user.Status), store.StatusActive) {
		respondError(c, http.StatusForbidden, "user_disabled", "User account is disabled / 管理员账号已被禁用")
		return
	}
	respondData(c, http.StatusOK, gin.H{
		"id":       user.ID,
		"username": user.Username,
		"role":     user.Role,
	})
}

func (s *Server) handleOverview(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	ctx := c.Request.Context()
	stats, err := s.store.GetOverviewStats(ctx)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	accounts, err := s.store.ListAccountStatuses(ctx)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	var telemetryOnline int64
	for _, a := range accounts {
		if strings.EqualFold(a.Status, store.StatusDisabled) {
			continue
		}
		ts := s.eng.AccountTelemetryStatus(a.ID)
		if ts.TelemetryActive || ts.ActiveSessions > 0 {
			telemetryOnline++
		}
	}

	respondData(c, http.StatusOK, gin.H{
		"total_accounts":   stats.TotalAccounts,
		"active":           stats.ActiveAccounts,
		"telemetry_online": telemetryOnline,
		"rate_limited":     stats.RateLimitedAccounts,
		"auth_expired":     stats.AuthExpiredAccounts,
		"error":            stats.ErrorAccounts,
		"disabled":         stats.DisabledAccounts,
	})
}

func (s *Server) handleListAPIKeys(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	keys, err := s.store.ListAdminAPIKeys(c.Request.Context())
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	respondData(c, http.StatusOK, gin.H{"items": keys})
}

func (s *Server) handleCreateAPIKey(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	var req createAPIKeyRequest
	if !bindRequiredJSON(c, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		respondError(c, http.StatusBadRequest, "missing_name", "API key name is required / 请输入管理 API Key 名称")
		return
	}
	view, raw, err := s.store.CreateAdminAPIKey(c.Request.Context(), name, "")
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	if s.gwSig != nil {
		s.gwSig.invalidate()
	}
	respondData(c, http.StatusCreated, gin.H{
		"id":         view.ID,
		"name":       view.Name,
		"kind":       view.Kind,
		"key_prefix": view.KeyPrefix,
		"api_key":    raw,
		"status":     view.Status,
		"created_at": view.CreatedAt,
	})
}

func (s *Server) handleDeleteAPIKey(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	if err := s.store.DeleteAPIKey(c.Request.Context(), id); err != nil {
		s.respondEngineError(c, err)
		return
	}
	if s.gwSig != nil {
		s.gwSig.invalidate()
	}
	s.revokeAPIKeySessions(id)
	respondData(c, http.StatusOK, gin.H{"deleted": true, "id": id})
}

func (s *Server) handleGetSettings(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)
	respondData(c, http.StatusOK, formatSettingsResponse(s.eng.Settings()))
}

func (s *Server) handlePutSettings(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	rawBody, err := readControlBody(c)
	if err != nil {
		respondControlReadError(c, err)
		return
	}
	cleaned := NormalizeSettingsJSON(rawBody)
	norm, err := s.eng.ValidateSettings(cleaned)
	if err != nil {
		respondError(c, http.StatusBadRequest, "invalid_settings", ensureBilingual(err.Error(), "设置参数无效"))
		return
	}
	toSave := cleaned
	if len(norm) > 0 {
		toSave = norm
	}

	ctx := c.Request.Context()
	if err := s.store.SaveHubSettings(ctx, toSave); err != nil {
		s.respondEngineError(c, err)
		return
	}
	if err := s.eng.UpdateSettings(ctx, toSave); err != nil {
		respondError(c, http.StatusBadRequest, "invalid_settings", ensureBilingual(err.Error(), "设置参数无效"))
		return
	}
	respondData(c, http.StatusOK, formatSettingsResponse(s.eng.Settings()))
}

func formatSettingsResponse(cur *engine.Settings) gin.H {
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
	}
}

func bindRequiredJSON(c *gin.Context, dst any) bool {
	raw, err := readControlBody(c)
	if err != nil {
		respondControlReadError(c, err)
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		respondError(c, http.StatusBadRequest, "invalid_json", "Request body is required / 请求体不能为空")
		return false
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		respondError(c, http.StatusBadRequest, "invalid_json", "Invalid JSON payload / JSON 格式错误")
		return false
	}
	return true
}

func parseIDParam(c *gin.Context, name string) (int64, bool) {
	raw := strings.TrimSpace(c.Param(name))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		respondError(c, http.StatusBadRequest, "invalid_id", "Invalid numeric ID parameter / ID 参数无效")
		return 0, false
	}
	return id, true
}

func parsePositiveIntQuery(c *gin.Context, name string, fallback int) int {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}
