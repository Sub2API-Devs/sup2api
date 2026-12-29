package httpapi

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/webui"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	subhubconfig "github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	defaultSessionTTL            = 24 * time.Hour
	healthCheckTimeout           = 3 * time.Second
	defaultAPIKeyCacheTTL        = 5 * time.Minute
	maxControlBodyBytes          = 2 << 20
	defaultMaxDataplaneBodyBytes = int64(subhubconfig.DefaultMaxBodyMB) << 20
)

// Config holds dependencies for constructing the antigravity-hub HTTP Server.
type Config struct {
	Store             *store.Store
	Valkey            *valkey.Client
	Enforcer          authz.DecisionEnforcer
	Engine            *engine.Engine
	AccountBackend    *StoreAccountBackend
	SessionTTL        time.Duration
	APIKeyCacheTTL    time.Duration
	MaxBodyMB         int
	MaxBodyBytes      int64
	TrustedProxies    []string
	AllowPrivateProxy bool
	SkipSettingsSync  bool
	Logger            *slog.Logger
}

// Server mounts the Gemini data plane, single-account self API, admin/OAuth API, and embedded SPA.
type Server struct {
	router            *gin.Engine
	store             *store.Store
	valkey            *valkey.Client
	enforcer          authz.DecisionEnforcer
	authSvc           *authz.Service
	eng               *engine.Engine
	backend           *StoreAccountBackend
	sessionTTL        time.Duration
	maxBodyLimit      int64
	allowPrivateProxy bool
	log               *slog.Logger
	gwSig             *hubhttp.GatewaySigVerifier
	async             *hubhttp.AsyncRunner
	settingsWriteMu   sync.Mutex // one settings change at a time: check, store, apply
	onboardMu         sync.Mutex // one new authorization at a time, so that no Google account is added twice
}

// NewServer constructs and initializes the antigravity-hub Gin HTTP server.
func NewServer(ctx context.Context, cfg Config) (*Server, error) {
	if cfg.Store == nil || cfg.Valkey == nil || cfg.Enforcer == nil || cfg.Engine == nil {
		return nil, errors.New("httpapi: Store, Valkey, Enforcer, and Engine are required")
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	backend := cfg.AccountBackend
	if backend == nil {
		backend = NewStoreAccountBackend(cfg.Store)
	}
	sessTTL := cmp.Or(cfg.SessionTTL, defaultSessionTTL)
	keyTTL := cmp.Or(cfg.APIKeyCacheTTL, defaultAPIKeyCacheTTL)
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 && cfg.MaxBodyMB > 0 {
		maxBody = int64(cfg.MaxBodyMB) << 20
	}
	if maxBody <= 0 {
		maxBody = defaultMaxDataplaneBodyBytes
	}

	if !cfg.SkipSettingsSync {
		if err := SyncSettingsFromStore(ctx, cfg.Store, cfg.Engine); err != nil {
			return nil, err
		}
	}

	authSvc := authz.NewService(authz.Config{
		Enforcer:       cfg.Enforcer,
		Keys:           cfg.Store,
		Cache:          cfg.Valkey,
		UserChecker:    hubhttp.StoreUserChecker(cfg.Store.BaseStore),
		Prefixes:       crypto.KeyPrefixesFor(identity.Identity),
		SessionSlide:   sessTTL,
		APIKeyCacheTTL: keyTTL,
		OnInternalError: func(ctx context.Context, path string, err error) {
			log.ErrorContext(ctx, "antigravity-hub auth error", "path", path, "error", err.Error())
		},
	})

	r, err := hubhttp.NewRouter(cfg.TrustedProxies)
	if err != nil {
		return nil, err
	}
	r.Use(v1NoStoreMiddleware())

	s := &Server{
		router:            r,
		store:             cfg.Store,
		valkey:            cfg.Valkey,
		enforcer:          cfg.Enforcer,
		authSvc:           authSvc,
		eng:               cfg.Engine,
		backend:           backend,
		sessionTTL:        sessTTL,
		maxBodyLimit:      maxBody,
		allowPrivateProxy: cfg.AllowPrivateProxy,
		log:               log,
		gwSig:             hubhttp.NewGatewaySigVerifier(identity.Identity, cfg.Store),
		async:             hubhttp.NewAsyncRunner(),
	}
	s.registerRoutes()
	return s, nil
}

// v1NoStoreMiddleware enforces Cache-Control: no-store on all /v1beta, /v1beta/*, /v1, /v1/* paths (§2.3 #16).
func v1NoStoreMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		p := c.Request.URL.Path
		if p == "/v1beta" || strings.HasPrefix(p, "/v1beta/") || p == "/v1" || strings.HasPrefix(p, "/v1/") {
			c.Header("Cache-Control", "no-store")
		}
		c.Next()
	}
}

// Router returns the underlying Gin engine.
func (s *Server) Router() *gin.Engine { return s.router }

// Handler returns the http.Handler for net/http or httptest servers.
func (s *Server) Handler() http.Handler { return s.router }

// Shutdown drains asynchronous API key touch operations.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.async.Shutdown(ctx)
}

func (s *Server) registerRoutes() {
	s.router.GET("/healthz", s.handleHealthz)
	s.registerDataplaneRoutes()
	s.registerSelfRoutes()
	s.registerAdminAndOAuthRoutes()
	webui.RegisterSPA(s.router)
}

// handleHealthz is hubhttp.Healthz plus the channel in use, which tells an operator that auto has fallen back to utls.
func (s *Server) handleHealthz(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), healthCheckTimeout)
	defer cancel()
	dbOK, valkeyOK, bridgeOK := s.store.Ping(ctx) == nil, s.valkey.Ping(ctx) == nil, s.eng.BridgeHealthy()
	status, state := http.StatusOK, "ok"
	if !dbOK || !valkeyOK || !bridgeOK {
		status, state = http.StatusServiceUnavailable, "unhealthy"
	}
	channel, agyAvailable := s.eng.EffectiveEngine()
	c.JSON(status, gin.H{
		"status":           state,
		"db_healthy":       dbOK,
		"valkey_healthy":   valkeyOK,
		"bridge_healthy":   bridgeOK,
		"effective_engine": channel,
		"agy_available":    agyAvailable,
	})
}

func (s *Server) touchPrincipalKey(p *authz.Principal) {
	if p == nil || p.APIKeyID <= 0 {
		return
	}
	keyID := p.APIKeyID
	s.async.Go(func(ctx context.Context) {
		_ = s.store.TouchAPIKey(ctx, keyID, time.Now().UTC())
	})
}

func (s *Server) verifyTargetAccountKeyHash(c *gin.Context, accountID int64) bool {
	if strings.TrimSpace(c.GetHeader(identity.Identity.HeaderVerifyKeyHash())) == "" {
		return true
	}
	rawKey, err := s.store.RevealAccountAPIKey(c.Request.Context(), accountID)
	if err != nil {
		s.respondControlError(c, err)
		return false
	}
	return hubhttp.CheckVerifyKeyHash(c, identity.Identity, rawKey)
}

func (s *Server) checkTargetAccountKeyHashErr(ctx context.Context, expectedHeader string, accountID int64) error {
	expected := strings.ToLower(strings.TrimSpace(expectedHeader))
	if expected == "" || accountID <= 0 {
		return nil
	}
	rawKey, err := s.store.RevealAccountAPIKey(ctx, accountID)
	if err != nil {
		return err
	}
	cleanKey := strings.TrimSpace(rawKey)
	if cleanKey != "" && subtle.ConstantTimeCompare([]byte(crypto.HashToken(cleanKey)), []byte(expected)) == 1 {
		return nil
	}
	return &hubcore.HubError{
		HTTPStatus: http.StatusConflict,
		Code:       "account_key_mismatch",
		Message:    "account_api_key does not belong to target remote_account_id",
	}
}

func (s *Server) respondControlError(c *gin.Context, err error) {
	if err == nil {
		return
	}
	var he *hubcore.HubError
	if errors.As(err, &he) {
		hubhttp.WriteHubError(c, he)
		return
	}
	switch {
	case errors.Is(err, store.ErrNotFound) || errors.Is(err, ErrAccountNotFound):
		hubhttp.RespondError(c, http.StatusNotFound, "not_found", "Requested resource not found / 请求的资源不存在")
	case errors.Is(err, store.ErrInvalidInput):
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_request", hubhttp.EnsureBilingual(s.eng.Redact(err.Error(), ""), "请求参数无效"))
	case errors.Is(err, store.ErrDuplicate):
		hubhttp.RespondError(c, http.StatusConflict, "duplicate", "Resource already exists / 资源已存在")
	default:
		s.log.ErrorContext(c.Request.Context(), "antigravity-hub control error", "error", s.eng.Redact(err.Error(), ""))
		hubhttp.RespondError(c, http.StatusInternalServerError, "internal_error", "Internal server error / 服务内部错误")
	}
}

func readBoundedBody(c *gin.Context, limit int64) ([]byte, error) {
	if c.Request.Body == nil {
		return nil, nil
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	return io.ReadAll(c.Request.Body)
}

func isMaxBytesError(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

func bindRequiredJSON(c *gin.Context, dst any) bool {
	raw, err := readBoundedBody(c, maxControlBodyBytes)
	if err != nil {
		if isMaxBytesError(err) {
			hubhttp.RespondError(c, http.StatusRequestEntityTooLarge, "payload_too_large", "Request body exceeds maximum size / 请求体超出大小上限")
			return false
		}
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Failed to read request body / 读取请求体失败")
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Request body is required / 请求体不能为空")
		return false
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Invalid JSON payload / JSON 格式错误")
		return false
	}
	return true
}

func bindOptionalJSON(c *gin.Context, dst any) bool {
	raw, err := readBoundedBody(c, maxControlBodyBytes)
	if err != nil {
		if isMaxBytesError(err) {
			hubhttp.RespondError(c, http.StatusRequestEntityTooLarge, "payload_too_large", "Request body exceeds maximum size / 请求体超出大小上限")
			return false
		}
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Failed to read request body / 读取请求体失败")
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return true
	}
	if err := json.Unmarshal(trimmed, dst); err != nil && !errors.Is(err, io.EOF) {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Invalid JSON payload / JSON 格式错误")
		return false
	}
	return true
}

func parseIDParam(c *gin.Context, name string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(c.Param(name)), 10, 64)
	if err != nil || id <= 0 {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_id", "Invalid numeric ID parameter / ID 参数无效")
		return 0, false
	}
	return id, true
}

func parsePositiveIntQuery(c *gin.Context, name string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(c.Query(name)))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}
