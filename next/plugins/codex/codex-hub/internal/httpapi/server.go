package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/valkey"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/webui"
)

const (
	defaultSessionTTL            = 24 * time.Hour
	defaultAPIKeyCacheTTL        = 5 * time.Minute
	defaultWSFirstFrameTimeout   = 15 * time.Second
	asyncWorkerConcurrency       = 64
	asyncTaskTimeout             = 5 * time.Second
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
	SkipSettingsSync    bool
	Logger              *slog.Logger
}

// Server mounts the pure Codex data plane, single-account self API, admin/OAuth
// REST API, and embedded Vue 3 + Element Plus SPA onto a Gin engine.
type Server struct {
	router              *gin.Engine
	store               *store.Store
	valkey              *valkey.Client
	enforcer            authz.DecisionEnforcer
	authSvc             *authz.Service
	eng                 *engine.Engine
	backend             *StoreAccountBackend
	sessionTTL          time.Duration
	wsFirstFrameTimeout time.Duration
	maxBodyLimit        int64
	allowPrivateProxy   bool
	log                 *slog.Logger
	wsSessions          *wsSessionRegistry
	gwSig               *gatewaySigVerifier

	// bgMu makes "not closing, so bgWG.Add" and "closing" exclusive: once Shutdown
	// waits on bgWG, no task can be added to it.
	bgMu    sync.Mutex
	closing bool
	bgSem   chan struct{}
	bgWG    sync.WaitGroup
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
	sessTTL := cmp.Or(cfg.SessionTTL, defaultSessionTTL)
	keyTTL := cmp.Or(cfg.APIKeyCacheTTL, defaultAPIKeyCacheTTL)
	wsFirstFrameTTL := cmp.Or(cfg.WSFirstFrameTimeout, defaultWSFirstFrameTimeout)
	maxBody := resolveMaxDataplaneBodyBytes(cfg.MaxBodyBytes, cfg.MaxBodyMB)

	if !cfg.SkipSettingsSync {
		if err := SyncSettingsFromStore(ctx, cfg.Store, cfg.Engine); err != nil {
			return nil, err
		}
	}

	authSvc := authz.NewService(authz.Config{
		Enforcer:        cfg.Enforcer,
		Keys:            cfg.Store,
		Cache:           cfg.Valkey,
		UserChecker:     makeStoreUserChecker(cfg.Store),
		OnInternalError: makeAuthInternalErrorLogger(log),
		SessionSlide:    sessTTL,
		APIKeyCacheTTL:  keyTTL,
	})

	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	trustedProxies := cfg.TrustedProxies
	if trustedProxies == nil {
		trustedProxies = []string{"127.0.0.1", "::1"}
	}
	if err := r.SetTrustedProxies(trustedProxies); err != nil {
		return nil, fmt.Errorf("httpapi: invalid TrustedProxies: %w", err)
	}
	r.Use(gin.Recovery(), securityHeadersMiddleware())

	s := &Server{
		router:              r,
		store:               cfg.Store,
		valkey:              cfg.Valkey,
		enforcer:            cfg.Enforcer,
		authSvc:             authSvc,
		eng:                 cfg.Engine,
		backend:             backend,
		sessionTTL:          sessTTL,
		wsFirstFrameTimeout: wsFirstFrameTTL,
		maxBodyLimit:        maxBody,
		allowPrivateProxy:   cfg.AllowPrivateProxy,
		log:                 log,
		wsSessions:          newWSSessionRegistry(),
		gwSig:               newGatewaySigVerifier(cfg.Store),
		bgSem:               make(chan struct{}, asyncWorkerConcurrency),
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

func makeStoreUserChecker(st *store.Store) authz.UserChecker {
	return func(ctx context.Context, userID int64) (string, bool, error) {
		u, err := st.GetUserByID(ctx, userID)
		if err != nil {
			return "", false, err
		}
		active := strings.EqualFold(strings.TrimSpace(u.Status), store.StatusActive)
		return u.Role, active, nil
	}
}

func makeAuthInternalErrorLogger(log *slog.Logger) func(ctx context.Context, path string, err error) {
	return func(ctx context.Context, path string, err error) {
		if log != nil && err != nil {
			log.ErrorContext(ctx, "codex-hub internal error", "path", path, "error", err.Error())
		}
	}
}

// Router returns the underlying Gin engine.
func (s *Server) Router() *gin.Engine { return s.router }

// Handler returns the http.Handler for net/http or httptest servers.
func (s *Server) Handler() http.Handler { return s.router }

func (s *Server) maxBodyBytes() int64 {
	if s == nil || s.maxBodyLimit <= 0 {
		return defaultMaxDataplaneBodyBytes
	}
	return s.maxBodyLimit
}

// Shutdown revokes active WebSocket sessions and waits for in-flight asynchronous updates to drain.
func (s *Server) Shutdown(ctx context.Context) error {
	s.bgMu.Lock()
	s.closing = true
	s.bgMu.Unlock()
	if s.wsSessions != nil {
		s.wsSessions.shutdown()
	}
	done := make(chan struct{})
	go func() {
		s.bgWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// runAsync runs fn in the background. It never blocks: fn is dropped when every
// slot is taken or the server is shutting down.
func (s *Server) runAsync(fn func(ctx context.Context)) {
	if !s.beginAsync() {
		return
	}
	go func() {
		defer s.bgWG.Done()
		defer func() { <-s.bgSem }()
		ctx, cancel := context.WithTimeout(context.Background(), asyncTaskTimeout)
		defer cancel()
		fn(ctx)
	}()
}

// beginAsync takes a background slot and registers the task with bgWG.
func (s *Server) beginAsync() bool {
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	if s.closing {
		return false
	}
	select {
	case s.bgSem <- struct{}{}:
		s.bgWG.Add(1)
		return true
	default:
		return false
	}
}

func (s *Server) registerRoutes() {
	s.router.GET("/healthz", s.handleHealthz)
	s.registerDataplaneRoutes()
	s.registerSelfRoutes()
	s.registerAdminAndOAuthRoutes()
	webui.RegisterSPA(s.router)
}
