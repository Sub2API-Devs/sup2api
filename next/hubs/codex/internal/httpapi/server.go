package httpapi

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/webui"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	defaultAPIKeyCacheTTL        = 5 * time.Minute
	defaultWSFirstFrameTimeout   = 15 * time.Second
	defaultMaxDataplaneBodyBytes = int64(config.DefaultMaxBodyMB) << 20
)

// Config holds dependencies for building the codex-hub HTTP/WebSocket Server.
type Config struct {
	Store               *store.Store
	Valkey              *valkey.Client
	Enforcer            authz.DecisionEnforcer
	Engine              *engine.Engine
	AccountBackend      *StoreAccountBackend
	SessionTTL          time.Duration
	APIKeyCacheTTL      time.Duration
	WSFirstFrameTimeout time.Duration
	MaxBodyMB           int
	MaxBodyBytes        int64
	TrustedProxies      []string
	AllowPrivateProxy   bool
	// SkipSettingsSync leaves out the read of the saved settings in NewServer. It is false only in unit tests that build
	// the engine without them: the production entry always sets it, having passed them as the engine's InitialSettings.
	SkipSettingsSync bool
	Logger           *slog.Logger
}

// Server mounts the pure Codex data plane, single-account self API, admin/OAuth
// REST API, and embedded Vue 3 + Element Plus SPA onto a Gin engine.
type Server struct {
	router              *gin.Engine
	store               *store.Store
	valkey              *valkey.Client
	access              *hubhttp.DataplaneAuth
	authSvc             *authz.Service
	eng                 *engine.Engine
	backend             *StoreAccountBackend
	sessionTTL          time.Duration
	wsFirstFrameTimeout time.Duration
	maxBodyLimit        int64
	allowPrivateProxy   bool
	log                 *slog.Logger
	wsSessions          *hubhttp.WSRegistry
	gwSig               *hubhttp.GatewaySigVerifier
	async               *hubhttp.AsyncRunner
}

// NewServer constructs and initializes the Gin HTTP/WS server, loading persisted
// HubSettings from PostgreSQL into Engine on startup.
func NewServer(ctx context.Context, cfg Config) (*Server, error) {
	if cfg.Store == nil {
		return nil, errors.New("httpapi: Store is required")
	}
	if cfg.Valkey == nil {
		return nil, errors.New("httpapi: Valkey is required")
	}
	if cfg.Enforcer == nil {
		return nil, errors.New("httpapi: Enforcer is required")
	}
	if cfg.Engine == nil {
		return nil, errors.New("httpapi: Engine is required")
	}

	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	backend := cfg.AccountBackend
	if backend == nil {
		backend = NewStoreAccountBackend(cfg.Store)
	}
	sessTTL := cmp.Or(cfg.SessionTTL, hubhttp.DefaultSessionTTL)
	keyTTL := cmp.Or(cfg.APIKeyCacheTTL, defaultAPIKeyCacheTTL)
	wsFirstFrameTTL := cmp.Or(cfg.WSFirstFrameTimeout, defaultWSFirstFrameTimeout)
	maxBody := resolveMaxDataplaneBodyBytes(cfg.MaxBodyBytes, cfg.MaxBodyMB)

	cfg.Store.SetNewAccountIdentity(cfg.Engine.NewAccountIdentity)
	if !cfg.SkipSettingsSync {
		if err := SyncSettingsFromStore(ctx, cfg.Store, cfg.Engine); err != nil {
			return nil, err
		}
	}

	authSvc := authz.NewService(authz.Config{
		Enforcer:        cfg.Enforcer,
		Keys:            cfg.Store,
		Cache:           cfg.Valkey,
		UserChecker:     hubhttp.StoreUserChecker(cfg.Store.BaseStore),
		Prefixes:        crypto.KeyPrefixesFor(identity.CodexIdentity),
		OnInternalError: makeAuthInternalErrorLogger(log),
		SessionSlide:    sessTTL,
		APIKeyCacheTTL:  keyTTL,
	})

	r, err := hubhttp.NewRouter(cfg.TrustedProxies)
	if err != nil {
		return nil, err
	}

	s := &Server{
		router:              r,
		store:               cfg.Store,
		valkey:              cfg.Valkey,
		access:              &hubhttp.DataplaneAuth{Identity: identity.CodexIdentity, Auth: authSvc, Enforcer: cfg.Enforcer},
		authSvc:             authSvc,
		eng:                 cfg.Engine,
		backend:             backend,
		sessionTTL:          sessTTL,
		wsFirstFrameTimeout: wsFirstFrameTTL,
		maxBodyLimit:        maxBody,
		allowPrivateProxy:   cfg.AllowPrivateProxy,
		log:                 log,
		wsSessions:          hubhttp.NewWSRegistry(),
		gwSig:               hubhttp.NewGatewaySigVerifier(identity.CodexIdentity, cfg.Store),
		async:               hubhttp.NewAsyncRunner(),
	}

	s.registerRoutes()
	return s, nil
}

func resolveMaxDataplaneBodyBytes(maxBytes int64, maxMB int) int64 {
	if maxBytes > 0 {
		return maxBytes
	}
	if maxMB > 0 {
		return int64(maxMB) << 20
	}
	return defaultMaxDataplaneBodyBytes
}

func makeAuthInternalErrorLogger(log *slog.Logger) func(ctx context.Context, path string, err error) {
	return func(ctx context.Context, path string, err error) {
		if log != nil && err != nil {
			log.ErrorContext(ctx, "codex-hub internal error", "path", path, "error", err.Error())
		}
	}
}

// Handler returns the http.Handler for net/http or httptest servers.
func (s *Server) Handler() http.Handler { return hubhttp.AbortableHandler(s.router) }

func (s *Server) maxBodyBytes() int64 {
	if s == nil || s.maxBodyLimit <= 0 {
		return defaultMaxDataplaneBodyBytes
	}
	return s.maxBodyLimit
}

// Shutdown revokes active WebSocket sessions and waits for in-flight asynchronous updates to drain.
func (s *Server) Shutdown(ctx context.Context) error {
	s.wsSessions.Shutdown()
	return s.async.Shutdown(ctx)
}

func (s *Server) bridgeHealthy() bool {
	br := s.eng.Bridge()
	return br != nil && br.Health().Healthy
}

func (s *Server) registerRoutes() {
	s.router.GET("/healthz", hubhttp.Healthz(s.store, s.valkey, s.bridgeHealthy))
	s.registerDataplaneRoutes()
	s.registerSelfRoutes()
	s.registerAdminAndOAuthRoutes()
	webui.RegisterSPA(s.router)
}
