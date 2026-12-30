package httpapi

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

// DefaultSessionTTL is how long an unused console session lasts.
const DefaultSessionTTL = 24 * time.Hour

// Console is what MountConsole needs. All but SessionTTL, OnKeyDeleted and TestProxy is required.
type Console struct {
	Store      *store.BaseStore
	Valkey     *valkey.Client
	Auth       *authz.Service
	GatewaySig *GatewaySigVerifier
	Async      *AsyncRunner
	SessionTTL time.Duration // default DefaultSessionTTL

	// Overview returns the figures of the first page.
	Overview func(ctx context.Context) (any, error)
	// Settings returns the settings in force.
	Settings func() any
	// UpdateSettings checks, stores and applies changed settings. It never runs twice at once: each request changes
	// some fields of the current settings, so two at once would undo each other. InvalidSettings refuses them.
	UpdateSettings func(ctx context.Context, raw []byte) error
	// OnKeyDeleted ends what a deleted management key still has open.
	OnKeyDeleted func(keyID int64)
	// TestProxy probes the real upstream through the Hub's own subprocess helper, by a candidate proxy URL or the proxy
	// of a saved account. Without it POST /api/v1/proxies/test answers 501 proxy_test_not_configured.
	TestProxy func(ctx context.Context, in ProxyTestInput) (*ProxyTestResult, error)
	// RespondError answers a request that failed with an error of the Hub or its store.
	RespondError func(c *gin.Context, err error)
}

// InvalidSettings is the answer to settings that break a rule.
func InvalidSettings(err error) error {
	return &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: "invalid_settings", Message: EnsureBilingual(err.Error(), "设置参数无效")}
}

// API is the management API. Its routes require a console session or a key.
type API struct {
	Console
	group      *gin.RouterGroup
	settingsMu sync.Mutex
}

// MountConsole mounts what the management API of every Hub has: login, the caller's own identity, the overview,
// management keys, settings and the proxy test. The Hub adds its own routes with Allow.
func MountConsole(router *gin.Engine, console Console) *API {
	console.SessionTTL = cmp.Or(console.SessionTTL, DefaultSessionTTL)
	a := &API{Console: console, group: router.Group("/api/v1", console.Auth.AuthMiddleware())}
	router.POST("/api/v1/admin/login", a.login)
	a.group.POST("/admin/logout", a.logout)

	const read, write = authz.ActionRead, authz.ActionWrite
	// Management keys may ask who they are too, and have no right to ResourceAdmin.
	a.Allow(http.MethodGet, "/admin/me", authz.ResourceOverview, read, a.me)
	a.Allow(http.MethodGet, "/overview", authz.ResourceOverview, read, a.overview)
	a.Allow(http.MethodGet, "/api-keys", authz.ResourceAPIKeys, read, a.listKeys)
	a.Allow(http.MethodPost, "/api-keys", authz.ResourceAPIKeys, write, a.createKey)
	a.Allow(http.MethodDelete, "/api-keys/:id", authz.ResourceAPIKeys, write, a.deleteKey)
	a.Allow(http.MethodGet, "/settings", authz.ResourceSettings, read, a.getSettings)
	a.Allow(http.MethodPut, "/settings", authz.ResourceSettings, write, a.putSettings)
	a.Allow(http.MethodPost, "/proxies/test", authz.ResourceAccounts, write, a.testProxy)
	return a
}

// Allow mounts a route below /api/v1 for callers with the permission (resource, action), and records the use of their
// key.
func (a *API) Allow(method, path, resource, action string, handler gin.HandlerFunc) {
	a.group.Handle(method, path, a.Auth.RequirePermission(resource, action), func(c *gin.Context) {
		p, _ := authz.PrincipalFrom(c)
		a.Async.TouchKey(a.Store, p)
		handler(c)
	})
}

// TouchKey records in the background that the key of p was used just now.
func (a *AsyncRunner) TouchKey(st *store.BaseStore, p *authz.Principal) {
	if p == nil || p.APIKeyID <= 0 {
		return
	}
	id := p.APIKeyID
	a.Go(func(ctx context.Context) { _ = st.TouchAPIKey(ctx, id, time.Now().UTC()) })
}

func (a *API) fail(c *gin.Context, err error) {
	var hub *hubcore.HubError
	if errors.As(err, &hub) {
		WriteHubError(c, hub)
		return
	}
	a.RespondError(c, err)
}

func sessionStoreDown(c *gin.Context) {
	RespondError(c, http.StatusServiceUnavailable, hubcore.CodeServiceUnavailable, "Session store unavailable / 会话存储不可用")
}

func (a *API) login(c *gin.Context) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !BindRequiredJSON(c, &req) {
		return
	}
	ctx, ip := c.Request.Context(), c.ClientIP()
	allowed, err := a.Valkey.CheckLoginAllowed(ctx, ip, req.Username)
	if err != nil {
		sessionStoreDown(c)
		return
	}
	if !allowed {
		RespondError(c, http.StatusTooManyRequests, hubcore.CodeRateLimited, "Too many failed logins; try again later / 登录失败次数过多，请稍后再试")
		return
	}
	user, err := a.Store.AuthenticateUser(ctx, req.Username, req.Password)
	if errors.Is(err, store.ErrInvalidCredentials) || errors.Is(err, store.ErrUserDisabled) {
		_ = a.Valkey.RecordLoginFailure(ctx, ip, req.Username, valkey.DefaultLoginLockoutWindow)
		RespondError(c, http.StatusUnauthorized, "invalid_credentials", "Invalid username or password / 用户名或密码错误")
		return
	}
	if err != nil {
		a.fail(c, err)
		return
	}
	_ = a.Valkey.ClearLoginFailures(ctx, ip, req.Username)
	token, err := a.Valkey.CreateSession(ctx, user.ID, user.Role, a.SessionTTL)
	if err != nil {
		sessionStoreDown(c)
		return
	}
	RespondData(c, http.StatusOK, gin.H{"token": token, "user": gin.H{"id": user.ID, "username": user.Username, "role": user.Role}})
}

func (a *API) logout(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	if p == nil || p.Kind != authz.PrincipalSession {
		RespondError(c, http.StatusForbidden, "forbidden", "Only console sessions can log out / 仅支持控制台会话登出")
		return
	}
	if err := a.Valkey.DeleteSession(c.Request.Context(), p.RawToken); err != nil {
		sessionStoreDown(c)
		return
	}
	RespondData(c, http.StatusOK, gin.H{"ok": true})
}

func (a *API) me(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	if p.Kind != authz.PrincipalSession {
		RespondData(c, http.StatusOK, gin.H{"id": 0, "username": "api-key", "role": store.RoleAdmin, "kind": string(p.Kind)})
		return
	}
	user, err := a.Store.GetUserByID(c.Request.Context(), p.UserID)
	if errors.Is(err, store.ErrNotFound) {
		RespondError(c, http.StatusUnauthorized, "unauthorized", "The user no longer exists / 用户不存在")
		return
	}
	if err != nil {
		a.fail(c, err)
		return
	}
	RespondData(c, http.StatusOK, gin.H{"id": user.ID, "username": user.Username, "role": user.Role})
}

func (a *API) overview(c *gin.Context) {
	figures, err := a.Overview(c.Request.Context())
	if err != nil {
		a.fail(c, err)
		return
	}
	RespondData(c, http.StatusOK, figures)
}

func (a *API) listKeys(c *gin.Context) {
	keys, err := a.Store.ListAdminAPIKeys(c.Request.Context())
	if err != nil {
		a.fail(c, err)
		return
	}
	RespondData(c, http.StatusOK, gin.H{"items": keys})
}

func (a *API) createKey(c *gin.Context) {
	var req struct {
		Name string `json:"name"`
	}
	if !BindRequiredJSON(c, &req) {
		return
	}
	if req.Name = strings.TrimSpace(req.Name); req.Name == "" {
		RespondError(c, http.StatusBadRequest, "missing_name", "A name is required / 请输入管理 API Key 名称")
		return
	}
	view, raw, err := a.Store.CreateAdminAPIKey(c.Request.Context(), req.Name, "")
	if err != nil {
		a.fail(c, err)
		return
	}
	a.GatewaySig.Invalidate()
	RespondData(c, http.StatusCreated, gin.H{
		"id": view.ID, "name": view.Name, "kind": view.Kind, "key_prefix": view.KeyPrefix,
		"api_key": raw, "status": view.Status, "created_at": view.CreatedAt,
	})
}

func (a *API) deleteKey(c *gin.Context) {
	id, ok := IDParam(c)
	if !ok {
		return
	}
	err := a.Store.DeleteAPIKey(c.Request.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		RespondError(c, http.StatusNotFound, "not_found", "API key not found / API Key 不存在")
		return
	}
	if err != nil {
		a.fail(c, err)
		return
	}
	a.GatewaySig.Invalidate()
	if a.OnKeyDeleted != nil {
		a.OnKeyDeleted(id)
	}
	RespondData(c, http.StatusOK, gin.H{"deleted": true, "id": id})
}

func (a *API) getSettings(c *gin.Context) { RespondData(c, http.StatusOK, a.Settings()) }

func (a *API) putSettings(c *gin.Context) {
	raw, ok := ReadControlBody(c)
	if !ok {
		return
	}
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	if err := a.UpdateSettings(c.Request.Context(), raw); err != nil {
		a.fail(c, err)
		return
	}
	a.getSettings(c)
}
