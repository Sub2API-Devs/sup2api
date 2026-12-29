// Package httpapi serves grok-hub: the data plane, the API of a single account, the management API and the console.
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/webui"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	sessionTTL     = 24 * time.Hour
	apiKeyCacheTTL = 5 * time.Minute
	maxControlBody = 1 << 20
)

// Config holds what a Server needs. All but Logger and the limits is required.
type Config struct {
	Store             *store.Store
	Valkey            *valkey.Client
	Enforcer          authz.DecisionEnforcer
	Engine            *engine.Engine
	MaxBodyMB         int // default config.DefaultMaxBodyMB
	TrustedProxies    []string
	AllowPrivateProxy bool
	Logger            *slog.Logger
}

// Server is the HTTP side of grok-hub.
type Server struct {
	cfg    Config
	router *gin.Engine
	auth   *authz.Service
	gwSig  *hubhttp.GatewaySigVerifier
	async  *hubhttp.AsyncRunner
	log    *slog.Logger
}

// NewServer mounts all routes.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Store == nil || cfg.Valkey == nil || cfg.Enforcer == nil || cfg.Engine == nil {
		return nil, errors.New("httpapi: Store, Valkey, Enforcer and Engine are required")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.MaxBodyMB <= 0 {
		cfg.MaxBodyMB = config.DefaultMaxBodyMB
	}
	router, err := hubhttp.NewRouter(cfg.TrustedProxies)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:    cfg,
		router: router,
		gwSig:  hubhttp.NewGatewaySigVerifier(identity.GrokIdentity, cfg.Store),
		async:  hubhttp.NewAsyncRunner(),
		log:    cfg.Logger,
	}
	s.auth = authz.NewService(authz.Config{
		Enforcer:       cfg.Enforcer,
		Keys:           cfg.Store,
		Cache:          cfg.Valkey,
		UserChecker:    hubhttp.StoreUserChecker(cfg.Store.BaseStore),
		Prefixes:       crypto.KeyPrefixesFor(identity.GrokIdentity),
		SessionSlide:   sessionTTL,
		APIKeyCacheTTL: apiKeyCacheTTL,
		OnInternalError: func(ctx context.Context, path string, err error) {
			s.log.ErrorContext(ctx, "grok-hub: authentication", "path", path, "error", err.Error())
		},
	})
	router.GET("/healthz", hubhttp.Healthz(cfg.Store, cfg.Valkey, cfg.Engine.BridgeHealthy))
	s.registerDataplane()
	s.registerSelf()
	s.registerAdmin()
	// Registered after the routes, it only runs for requests none of them took.
	router.Use(unknownGrokPath)
	webui.RegisterSPA(router)
	return s, nil
}

// unknownGrokPath answers for /grok, which the shared console handler does not know as an API path: it would send the
// console's page.
func unknownGrokPath(c *gin.Context) {
	path := c.Request.URL.Path
	if c.FullPath() != "" || (path != "/grok" && !strings.HasPrefix(path, "/grok/")) {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": gin.H{"code": "not_found", "message": "route not found"}})
}

// Handler returns the handler to serve.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cut := new(bool)
		s.router.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), cutKey{}, cut)))
		if *cut {
			panic(http.ErrAbortHandler)
		}
	})
}

type cutKey struct{}

// cutConnection makes the connection break off once the handler returns. After the status was sent, only that can tell
// the caller that data is missing. A panic of the handler itself would end in gin's recovery.
func cutConnection(ctx context.Context) {
	if cut, ok := ctx.Value(cutKey{}).(*bool); ok {
		*cut = true
	}
}

// Shutdown waits for the bookkeeping still running.
func (s *Server) Shutdown(ctx context.Context) error { return s.async.Shutdown(ctx) }

// touchKey records that the caller's API key was used.
func (s *Server) touchKey(c *gin.Context) {
	p, ok := authz.PrincipalFrom(c)
	if !ok || p.APIKeyID <= 0 {
		return
	}
	id := p.APIKeyID
	s.async.Go(func(ctx context.Context) { _ = s.cfg.Store.TouchAPIKey(ctx, id, time.Now().UTC()) })
}
