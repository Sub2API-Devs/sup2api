package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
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

	api.GET("/api-keys", s.authSvc.RequirePermission(authz.ResourceAPIKeys, authz.ActionRead), s.handleListAPIKeys)
	api.POST("/api-keys", s.authSvc.RequirePermission(authz.ResourceAPIKeys, authz.ActionWrite), s.handleCreateAPIKey)
	api.DELETE("/api-keys/:id", s.authSvc.RequirePermission(authz.ResourceAPIKeys, authz.ActionWrite), s.handleDeleteAPIKey)

	api.GET("/settings", s.authSvc.RequirePermission(authz.ResourceSettings, authz.ActionRead), s.handleGetSettings)
	api.PUT("/settings", s.authSvc.RequirePermission(authz.ResourceSettings, authz.ActionWrite), s.handlePutSettings)

	api.POST("/oauth/google/start", s.authSvc.RequirePermission(authz.ResourceOAuth, authz.ActionWrite), s.handleOAuthGoogleStart)
	api.POST("/oauth/google/exchange", s.authSvc.RequirePermission(authz.ResourceOAuth, authz.ActionWrite), s.handleOAuthGoogleExchange)

	api.GET("/accounts", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionRead), s.handleListAccounts)
	api.POST("/accounts/import", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleImportAccount)
	api.POST("/accounts/summaries", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionRead), s.handleAccountSummaries)
	api.GET("/accounts/:id", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionRead), s.handleGetAccount)
	api.PATCH("/accounts/:id", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handlePatchAccount)
	api.DELETE("/accounts/:id", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleDeleteAccount)
	api.POST("/accounts/:id/rotate-key", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleRotateAccountKey)
	api.POST("/accounts/:id/reveal-key", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleRevealAccountKey)
	api.POST("/accounts/:id/test", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleAdminTestAccount)
	api.POST("/accounts/:id/refresh-usage", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleRefreshAccountUsage)
	api.POST("/accounts/:id/check-egress", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleCheckAccountEgress)

	api.POST("/egress/check", s.authSvc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), s.handleAdhocEgressCheck)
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
		hubhttp.RespondError(c, http.StatusServiceUnavailable, "service_unavailable", "Session store unavailable / 会话存储不可用")
		return
	}
	if !allowed {
		hubhttp.RespondError(c, http.StatusTooManyRequests, "rate_limited", "Too many failed login attempts, please try again later / 登录失败次数过多，请稍后再试")
		return
	}

	user, err := s.store.AuthenticateUser(ctx, req.Username, req.Password)
	if err != nil {
		if errors.Is(err, store.ErrInvalidCredentials) || errors.Is(err, store.ErrUserDisabled) {
			_ = s.valkey.RecordLoginFailure(ctx, clientIP, req.Username, valkey.DefaultLoginLockoutWindow)
			hubhttp.RespondError(c, http.StatusUnauthorized, "invalid_credentials", "Invalid username or password / 用户名或密码错误")
			return
		}
		s.respondControlError(c, err)
		return
	}
	_ = s.valkey.ClearLoginFailures(ctx, clientIP, req.Username)

	tok, err := s.valkey.CreateSession(ctx, user.ID, user.Role, s.sessionTTL)
	if err != nil {
		hubhttp.RespondError(c, http.StatusServiceUnavailable, "service_unavailable", "Session store unavailable / 会话存储不可用")
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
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
		hubhttp.RespondError(c, http.StatusUnauthorized, "unauthorized", "Authentication required / 需要登录")
		return
	}
	if p.Kind != authz.PrincipalSession {
		hubhttp.RespondError(c, http.StatusForbidden, "forbidden", "Console session required / 仅支持控制台会话登出")
		return
	}
	if p.RawToken != "" {
		if err := s.valkey.DeleteSession(c.Request.Context(), p.RawToken); err != nil {
			hubhttp.RespondError(c, http.StatusServiceUnavailable, "service_unavailable", "Session store unavailable / 会话存储不可用")
			return
		}
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{"ok": true})
}

func (s *Server) handleAdminMe(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	if p.Kind != authz.PrincipalSession || p.UserID <= 0 {
		hubhttp.RespondData(c, http.StatusOK, gin.H{
			"id":       int64(0),
			"username": "api-key",
			"role":     "admin",
		})
		return
	}
	user, err := s.store.GetUserByID(c.Request.Context(), p.UserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			hubhttp.RespondError(c, http.StatusUnauthorized, "unauthorized", "User no longer exists / 用户不存在")
			return
		}
		s.respondControlError(c, err)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(user.Status), store.StatusActive) {
		hubhttp.RespondError(c, http.StatusForbidden, "user_disabled", "User account is disabled / 管理员账号已被禁用")
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"id":       user.ID,
		"username": user.Username,
		"role":     user.Role,
	})
}

func (s *Server) handleOverview(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	stats, err := s.store.GetOverviewStats(c.Request.Context())
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"total_accounts":        stats.TotalAccounts,
		"active":                stats.ActiveAccounts,
		"active_sessions":       s.eng.ActiveSessionsCount(),
		"rate_limited":          stats.RateLimitedAccounts,
		"auth_expired":          stats.AuthExpiredAccounts,
		"error":                 stats.ErrorAccounts,
		"verification_required": stats.VerificationRequired,
		"banned":                stats.BannedAccounts,
	})
}

func (s *Server) handleListAPIKeys(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	keys, err := s.store.ListAdminAPIKeys(c.Request.Context())
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{"items": keys})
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
		hubhttp.RespondError(c, http.StatusBadRequest, "missing_name", "API key name is required / 请输入管理 API Key 名称")
		return
	}
	view, raw, err := s.store.CreateAdminAPIKey(c.Request.Context(), name, "")
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	s.gwSig.Invalidate()
	hubhttp.RespondData(c, http.StatusCreated, gin.H{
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
		s.respondControlError(c, err)
		return
	}
	s.gwSig.Invalidate()
	hubhttp.RespondData(c, http.StatusOK, gin.H{"deleted": true, "id": id})
}

func (s *Server) handleGetSettings(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)
	hubhttp.RespondData(c, http.StatusOK, s.eng.Settings())
}

func (s *Server) handlePutSettings(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	rawBody, err := readBoundedBody(c, maxControlBodyBytes)
	if err != nil {
		if isMaxBytesError(err) {
			hubhttp.RespondError(c, http.StatusRequestEntityTooLarge, "payload_too_large", "Request body exceeds maximum size / 请求体超出大小上限")
			return
		}
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Failed to read request body / 读取请求体失败")
		return
	}
	// Each request changes some fields of the current settings, so two at once would undo each other.
	s.settingsWriteMu.Lock()
	defer s.settingsWriteMu.Unlock()
	canonical, err := s.eng.ValidateSettings(rawBody)
	if err != nil {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_settings", hubhttp.EnsureBilingual(err.Error(), "设置参数无效"))
		return
	}
	if err := s.store.SaveHubSettings(c.Request.Context(), canonical); err != nil {
		s.respondControlError(c, err)
		return
	}
	if err := s.eng.UpdateSettings(canonical); err != nil {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_settings", hubhttp.EnsureBilingual(err.Error(), "设置参数无效"))
		return
	}
	hubhttp.RespondData(c, http.StatusOK, s.eng.Settings())
}
