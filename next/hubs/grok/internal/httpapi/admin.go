package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

func (s *Server) registerAdmin() {
	s.router.POST("/api/v1/admin/login", s.login)

	api := s.router.Group("/api/v1")
	api.Use(s.auth.AuthMiddleware())
	// allow mounts a route that needs the permission (resource, action).
	allow := func(method, path, resource, action string, handler gin.HandlerFunc) {
		api.Handle(method, path, s.auth.RequirePermission(resource, action), func(c *gin.Context) {
			s.touchKey(c)
			handler(c)
		})
	}
	const read, write = authz.ActionRead, authz.ActionWrite

	api.POST("/admin/logout", s.logout)
	// Management keys may ask who they are too. They have no right to ResourceAdmin.
	allow("GET", "/admin/me", authz.ResourceOverview, read, s.me)
	allow("GET", "/overview", authz.ResourceOverview, read, s.overview)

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

	allow("GET", "/api-keys", authz.ResourceAPIKeys, read, s.listAPIKeys)
	allow("POST", "/api-keys", authz.ResourceAPIKeys, write, s.createAPIKey)
	allow("DELETE", "/api-keys/:id", authz.ResourceAPIKeys, write, s.deleteAPIKey)

	allow("GET", "/settings", authz.ResourceSettings, read, s.getSettings)
	allow("PUT", "/settings", authz.ResourceSettings, write, s.putSettings)
}

func sessionStoreDown(c *gin.Context) {
	hubhttp.RespondError(c, http.StatusServiceUnavailable, "service_unavailable", "Session store unavailable / 会话存储不可用")
}

func (s *Server) login(c *gin.Context) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !bindJSON(c, &req) {
		return
	}
	ctx, ip := c.Request.Context(), c.ClientIP()
	allowed, err := s.cfg.Valkey.CheckLoginAllowed(ctx, ip, req.Username)
	if err != nil {
		sessionStoreDown(c)
		return
	}
	if !allowed {
		hubhttp.RespondError(c, http.StatusTooManyRequests, "rate_limited", "Too many failed logins; try again later / 登录失败次数过多，请稍后再试")
		return
	}
	user, err := s.cfg.Store.AuthenticateUser(ctx, req.Username, req.Password)
	if errors.Is(err, store.ErrInvalidCredentials) || errors.Is(err, store.ErrUserDisabled) {
		_ = s.cfg.Valkey.RecordLoginFailure(ctx, ip, req.Username, valkey.DefaultLoginLockoutWindow)
		hubhttp.RespondError(c, http.StatusUnauthorized, "invalid_credentials", "Invalid username or password / 用户名或密码错误")
		return
	}
	if err != nil {
		s.respondError(c, err)
		return
	}
	_ = s.cfg.Valkey.ClearLoginFailures(ctx, ip, req.Username)
	token, err := s.cfg.Valkey.CreateSession(ctx, user.ID, user.Role, sessionTTL)
	if err != nil {
		sessionStoreDown(c)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{"token": token, "user": gin.H{"id": user.ID, "username": user.Username, "role": user.Role}})
}

func (s *Server) logout(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	if p == nil || p.Kind != authz.PrincipalSession {
		hubhttp.RespondError(c, http.StatusForbidden, "forbidden", "Only console sessions can log out / 仅支持控制台会话登出")
		return
	}
	if err := s.cfg.Valkey.DeleteSession(c.Request.Context(), p.RawToken); err != nil {
		sessionStoreDown(c)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{"ok": true})
}

func (s *Server) me(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	if p.Kind != authz.PrincipalSession {
		hubhttp.RespondData(c, http.StatusOK, gin.H{"id": 0, "username": "api-key", "role": "admin", "kind": string(p.Kind)})
		return
	}
	user, err := s.cfg.Store.GetUserByID(c.Request.Context(), p.UserID)
	if errors.Is(err, store.ErrNotFound) {
		hubhttp.RespondError(c, http.StatusUnauthorized, "unauthorized", "The user no longer exists / 用户不存在")
		return
	}
	if err != nil {
		s.respondError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{"id": user.ID, "username": user.Username, "role": user.Role})
}

func (s *Server) overview(c *gin.Context) {
	ctx := c.Request.Context()
	stats, err := s.cfg.Store.GetAccountStats(ctx)
	if err != nil {
		s.respondError(c, err)
		return
	}
	sessions, err := s.cfg.Engine.TotalActiveSessions(ctx)
	if err != nil {
		s.respondError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"total_accounts":  stats.TotalAccounts,
		"active":          stats.ByStatus[store.StatusActive],
		"active_sessions": sessions,
		"rate_limited":    stats.ByStatus[store.StatusRateLimited],
		"auth_expired":    stats.ByStatus[store.StatusAuthExpired],
		"error":           stats.ByStatus[store.StatusError],
	})
}

func (s *Server) listAPIKeys(c *gin.Context) {
	keys, err := s.cfg.Store.ListAdminAPIKeys(c.Request.Context())
	if err != nil {
		s.respondError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{"items": keys})
}

func (s *Server) createAPIKey(c *gin.Context) {
	var req struct {
		Name string `json:"name"`
	}
	if !bindJSON(c, &req) {
		return
	}
	if req.Name = strings.TrimSpace(req.Name); req.Name == "" {
		hubhttp.RespondError(c, http.StatusBadRequest, "missing_name", "A name is required / 请输入管理 API Key 名称")
		return
	}
	view, raw, err := s.cfg.Store.CreateAdminAPIKey(c.Request.Context(), req.Name, "")
	if err != nil {
		s.respondError(c, err)
		return
	}
	s.gwSig.Invalidate()
	hubhttp.RespondData(c, http.StatusCreated, gin.H{
		"id": view.ID, "name": view.Name, "kind": view.Kind, "key_prefix": view.KeyPrefix,
		"api_key": raw, "status": view.Status, "created_at": view.CreatedAt,
	})
}

func (s *Server) deleteAPIKey(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	err := s.cfg.Store.DeleteAPIKey(c.Request.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		hubhttp.RespondError(c, http.StatusNotFound, "not_found", "API key not found / API Key 不存在")
		return
	}
	if err != nil {
		s.respondError(c, err)
		return
	}
	s.gwSig.Invalidate()
	hubhttp.RespondData(c, http.StatusOK, gin.H{"deleted": true, "id": id})
}

func (s *Server) getSettings(c *gin.Context) {
	hubhttp.RespondData(c, http.StatusOK, s.cfg.Engine.SettingsView())
}

func (s *Server) putSettings(c *gin.Context) {
	body, ok := readBody(c, maxControlBody)
	if !ok {
		return
	}
	if err := s.cfg.Engine.UpdateSettings(c.Request.Context(), body); err != nil {
		s.respondError(c, err)
		return
	}
	s.getSettings(c)
}
