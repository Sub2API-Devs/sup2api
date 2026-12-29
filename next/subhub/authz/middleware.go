package authz

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

// KeyResolver resolves API keys from PostgreSQL on Valkey cache misses.
type KeyResolver interface {
	ResolveAPIKeyByHash(ctx context.Context, keyHash string) (*store.ResolvedAPIKey, error)
}

// SessionCache accesses Valkey for opaque admin sessions and cached API keys.
type SessionCache interface {
	GetSession(ctx context.Context, rawToken string, slideTTL time.Duration) (*valkey.SessionData, error)
	GetCachedAPIKey(ctx context.Context, keyOrHash string) (*valkey.CachedAPIKey, error)
	SetCachedAPIKey(ctx context.Context, keyOrHash string, entry valkey.CachedAPIKey, ttl time.Duration) error
}

// UserChecker resolves live role and active status for a console session user ID.
type UserChecker func(ctx context.Context, userID int64) (role string, active bool, err error)

// Config wires AuthMiddleware and RequirePermission dependencies.
type Config struct {
	// Prefixes tell the three token kinds apart. All are required.
	Prefixes        crypto.KeyPrefixes
	Enforcer        DecisionEnforcer
	Keys            KeyResolver
	Cache           SessionCache
	UserChecker     UserChecker
	OnInternalError func(ctx context.Context, path string, err error)
	SessionSlide    time.Duration
	APIKeyCacheTTL  time.Duration
}

// Service provides ready-to-mount Gin authentication and RBAC authorization middlewares.
type Service struct {
	prefixes        crypto.KeyPrefixes
	enforcer        DecisionEnforcer
	keys            KeyResolver
	cache           SessionCache
	userChecker     UserChecker
	onInternalError func(ctx context.Context, path string, err error)
	sessionSlide    time.Duration
	apiKeyCacheTTL  time.Duration
}

// NewService constructs a middleware Service from cfg.
func NewService(cfg Config) *Service {
	slide := cfg.SessionSlide
	if slide <= 0 {
		slide = DefaultSessionSlide
	}
	keyTTL := cfg.APIKeyCacheTTL
	if keyTTL <= 0 {
		keyTTL = DefaultAPIKeyCacheTTL
	}
	return &Service{
		prefixes:        cfg.Prefixes,
		enforcer:        cfg.Enforcer,
		keys:            cfg.Keys,
		cache:           cfg.Cache,
		userChecker:     cfg.UserChecker,
		onInternalError: cfg.OnInternalError,
		sessionSlide:    slide,
		apiKeyCacheTTL:  keyTTL,
	}
}

// AuthenticateToken validates a session token, admin key or account key using
// Valkey session/key caches with PostgreSQL fallback, returning (principal, 0, "", "")
// on success or (nil, httpStatus, errorCode, message) on authentication failure.
func (s *Service) AuthenticateToken(ctx context.Context, rawTok string) (*Principal, int, string, string) {
	p, st, code, msg, internalErr := s.authenticateTokenInternal(ctx, rawTok)
	if internalErr != nil && s.onInternalError != nil {
		s.onInternalError(ctx, "", internalErr)
	}
	return p, st, code, msg
}

func (s *Service) authenticateTokenInternal(ctx context.Context, rawTok string) (*Principal, int, string, string, error) {
	rawTok = strings.TrimSpace(rawTok)
	if rawTok == "" {
		return nil, http.StatusUnauthorized, "unauthorized", "Missing authentication token / 缺少鉴权令牌", nil
	}
	switch {
	case hasPrefix(rawTok, s.prefixes.Session):
		p, st, msg, internalErr := s.authenticateSession(ctx, rawTok)
		if st == http.StatusServiceUnavailable {
			return nil, st, "service_unavailable", msg, internalErr
		}
		if st != 0 {
			return nil, st, "unauthorized", msg, nil
		}
		return p, 0, "", "", nil
	case hasPrefix(rawTok, s.prefixes.Admin):
		p, st, code, msg := s.authenticateAPIKeyWithCode(ctx, rawTok, crypto.KeyKindAdmin)
		return p, st, code, msg, nil
	case hasPrefix(rawTok, s.prefixes.Account):
		p, st, code, msg := s.authenticateAPIKeyWithCode(ctx, rawTok, crypto.KeyKindAccount)
		return p, st, code, msg, nil
	default:
		return nil, http.StatusUnauthorized, "unauthorized", "Unrecognized authentication token prefix / 无法识别的令牌前缀", nil
	}
}

// hasPrefix never matches an unconfigured prefix.
func hasPrefix(token, prefix string) bool { return prefix != "" && strings.HasPrefix(token, prefix) }

func (s *Service) authenticateAPIKeyWithCode(ctx context.Context, rawTok, expectedKind string) (*Principal, int, string, string) {
	p, st, msg := s.authenticateAPIKey(ctx, rawTok, expectedKind)
	if st == http.StatusServiceUnavailable {
		return nil, st, "service_unavailable", msg
	}
	if st != 0 {
		return nil, st, "invalid_api_key", msg
	}
	return p, 0, "", ""
}

// AuthMiddleware returns a Gin middleware that authenticates session tokens, admin keys and account keys.
func (s *Service) AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		principal, status, code, msg, internalErr := s.authenticateTokenInternal(c.Request.Context(), ExtractToken(c))
		if status != 0 {
			if internalErr != nil && s.onInternalError != nil && c.Request != nil {
				s.onInternalError(c.Request.Context(), c.Request.URL.Path, internalErr)
			}
			abortJSON(c, status, code, msg)
			return
		}
		SetPrincipal(c, principal)
		c.Next()
	}
}

func (s *Service) authenticateSession(ctx context.Context, rawTok string) (*Principal, int, string, error) {
	if s.cache == nil {
		return nil, http.StatusServiceUnavailable, "Session store unavailable / 会话存储不可用", nil
	}
	sess, err := s.cache.GetSession(ctx, rawTok, s.sessionSlide)
	if err != nil {
		if errors.Is(err, valkey.ErrNotFound) {
			return nil, http.StatusUnauthorized, "Invalid or expired session / 会话无效或已过期", nil
		}
		return nil, http.StatusServiceUnavailable, "Session store error / 会话存储异常", nil
	}
	role := strings.TrimSpace(sess.Role)
	if sess.UserID <= 0 || role == "" {
		return nil, http.StatusUnauthorized, "Invalid session payload / 会话数据无效", nil
	}
	if s.userChecker != nil {
		liveRole, active, uErr := s.userChecker(ctx, sess.UserID)
		if uErr != nil {
			if errors.Is(uErr, store.ErrNotFound) {
				return nil, http.StatusUnauthorized, "Invalid or expired session / 会话无效或已过期", nil
			}
			return nil, http.StatusServiceUnavailable, "User store error / 用户存储异常", uErr
		}
		liveRole = strings.TrimSpace(liveRole)
		if !active || liveRole == "" {
			return nil, http.StatusUnauthorized, "Invalid or expired session / 会话无效或已过期", nil
		}
		role = liveRole
	}
	return &Principal{
		Kind:     PrincipalSession,
		UserID:   sess.UserID,
		Role:     role,
		RawToken: rawTok,
	}, 0, "", nil
}

func (s *Service) authenticateAPIKey(ctx context.Context, rawTok, expectedKind string) (*Principal, int, string) {
	hash := crypto.HashToken(rawTok)

	if s.cache != nil {
		if cached, err := s.cache.GetCachedAPIKey(ctx, hash); err == nil && cached != nil {
			return buildKeyPrincipal(cached.ID, cached.Kind, cached.AccountID, cached.KeyPrefix, cached.Status, rawTok, expectedKind)
		}
	}

	if s.keys == nil {
		return nil, http.StatusServiceUnavailable, "Key store unavailable / 密钥存储不可用"
	}
	resolved, err := s.keys.ResolveAPIKeyByHash(ctx, hash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, http.StatusUnauthorized, "Invalid or revoked API key / API Key 无效或已吊销"
		}
		return nil, http.StatusServiceUnavailable, "Key store error / 密钥存储异常"
	}

	if s.cache != nil {
		_ = s.cache.SetCachedAPIKey(ctx, hash, valkey.CachedAPIKey{
			ID:        resolved.ID,
			Name:      resolved.Name,
			Kind:      resolved.Kind,
			AccountID: resolved.AccountID,
			KeyPrefix: resolved.KeyPrefix,
			Status:    resolved.Status,
		}, s.apiKeyCacheTTL)
	}
	return buildKeyPrincipal(resolved.ID, resolved.Kind, resolved.AccountID, resolved.KeyPrefix, resolved.Status, rawTok, expectedKind)
}

func buildKeyPrincipal(id int64, kind string, accountID int64, prefix, status, rawTok, expectedKind string) (*Principal, int, string) {
	if status != store.StatusActive || kind != expectedKind {
		return nil, http.StatusUnauthorized, "Invalid or revoked API key / API Key 无效或已吊销"
	}
	if kind == crypto.KeyKindAccount {
		if accountID <= 0 {
			return nil, http.StatusUnauthorized, "Account API key has no bound account / 单号密钥未绑定有效账号"
		}
		return &Principal{
			Kind:      PrincipalAccountKey,
			APIKeyID:  id,
			AccountID: accountID,
			KeyPrefix: prefix,
			RawToken:  rawTok,
		}, 0, ""
	}
	return &Principal{
		Kind:      PrincipalAdminKey,
		APIKeyID:  id,
		KeyPrefix: prefix,
		RawToken:  rawTok,
	}, 0, ""
}

// RequirePermission checks Casbin RBAC for (principal.Subject(), resource, action).
// Returns 401 if unauthenticated, 503 on enforcer failure, and 403 if denied.
func (s *Service) RequirePermission(resource, action string) gin.HandlerFunc {
	return RequirePermission(s.enforcer, resource, action)
}

// RequireAccountKey ensures the request was authenticated via a per-account key
// and enforces cross-account isolation against any :id or :account_id route parameter.
func (s *Service) RequireAccountKey() gin.HandlerFunc {
	return RequireAccountKey()
}

// RequirePermission enforces Casbin RBAC using enforcer.
func RequirePermission(enforcer DecisionEnforcer, resource, action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := PrincipalFrom(c)
		if !ok {
			abortJSON(c, http.StatusUnauthorized, "unauthorized", "Authentication required / 需要登录或提供鉴权密钥")
			return
		}
		if enforcer == nil {
			abortJSON(c, http.StatusServiceUnavailable, "service_unavailable", "Authorization engine unavailable / 权限引擎不可用")
			return
		}
		allowed, err := enforcer.Enforce(p.Subject(), resource, action)
		if err != nil {
			abortJSON(c, http.StatusServiceUnavailable, "service_unavailable", "Authorization check failed / 权限校验失败")
			return
		}
		if !allowed {
			abortJSON(c, http.StatusForbidden, "forbidden", "Insufficient permissions / 权限不足")
			return
		}
		c.Next()
	}
}

// RequireAccountKey ensures the caller holds a bound account key and blocks cross-account route parameters.
func RequireAccountKey() gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := PrincipalFrom(c)
		if !ok {
			abortJSON(c, http.StatusUnauthorized, "unauthorized", "Authentication required / 需要登录或提供鉴权密钥")
			return
		}
		if !p.IsAccountKey() {
			abortJSON(c, http.StatusForbidden, "forbidden", "Per-account API key required / 需要单号专属 API Key")
			return
		}
		for _, param := range []string{"id", "account_id"} {
			raw := strings.TrimSpace(c.Param(param))
			if raw == "" {
				continue
			}
			targetID, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || !p.CanAccessAccount(targetID) {
				abortJSON(c, http.StatusForbidden, "forbidden", "Cross-account access denied / 禁止跨账号访问")
				return
			}
		}
		c.Next()
	}
}
