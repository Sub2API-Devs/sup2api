package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const copyBuffer = 32 << 10

// hiddenResponseHeaders belong to the Hub's own connection and login at xAI, next to the hop-by-hop headers.
var hiddenResponseHeaders = map[string]bool{"Content-Length": true, "Set-Cookie": true, "Alt-Svc": true}

func (s *Server) registerDataplane() {
	v1 := s.router.Group("/v1", s.access.Middleware)
	v1.POST("/responses", s.forward(grok.KindResponses, store.ResourceResponses, "/responses"))
	v1.POST("/chat/completions", s.forward(grok.KindChat, store.ResourceChat, "/chat/completions"))
	v1.POST("/images/generations", s.forward(grok.KindImages, store.ResourceImages, "/images/generations"))
	v1.POST("/images/edits", s.forward(grok.KindImages, store.ResourceImages, "/images/edits"))
	v1.GET("/models", s.forward(grok.KindModels, store.ResourceModels, "/models"))

	for _, group := range []*gin.RouterGroup{v1, s.router.Group("/grok/v1", s.access.Middleware)} {
		for _, action := range []string{"/videos/generations", "/videos/edits", "/videos/extensions"} {
			group.POST(action, s.forward(grok.KindVideos, store.ResourceMedia, action))
		}
		group.GET("/videos/:id", s.forward(grok.KindVideoStatus, store.ResourceMedia, ""))
		group.POST("/tts", s.forward(grok.KindTTS, store.ResourceMedia, "/tts"))
		group.POST("/stt", s.forward(grok.KindSTT, store.ResourceMedia, "/stt"))
	}
}

func (s *Server) loadTarget(c *gin.Context, p *authz.Principal, resource string) (*store.AccountRuntime, bool) {
	id, ok := s.access.Target(c, p, resource)
	if !ok {
		return nil, false
	}
	acc, err := s.cfg.Engine.LoadAccount(c.Request.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		hubhttp.Refuse(c, http.StatusNotFound, hubcore.TypeInvalidRequest, hubcore.CodeAccountNotFound, "Account not found / 账号不存在")
		return nil, false
	}
	if err != nil {
		s.log.Error("grok-hub: load account", "account_id", id, "error", err.Error())
		hubhttp.Refuse(c, http.StatusServiceUnavailable, hubcore.TypeServer, "account_load_failed", "The account cannot be loaded / 读取账号失败")
		return nil, false
	}
	return acc, s.access.CheckActiveKey(c, p, acc.ActiveAPIKeyID)
}

// forward relays one data-plane operation. An empty path is the status of the video named in the URL.
func (s *Server) forward(kind grok.Kind, resource, path string) gin.HandlerFunc {
	return func(c *gin.Context) {
		s.touchKey(c)
		p, _ := authz.PrincipalFrom(c)
		acc, ok := s.loadTarget(c, p, resource)
		if !ok {
			return
		}
		body, ok := hubhttp.ReadBody(c, int64(s.cfg.MaxBodyMB)<<20)
		if !ok {
			return
		}
		req := s.forwardRequest(c, p, acc)
		req.Kind, req.Path, req.Body = kind, path, body
		if path == "" {
			req.Path = grok.VideoStatusPath(c.Param("id"))
		}
		answer, err := s.cfg.Engine.Forward(c.Request.Context(), req)
		if err != nil {
			s.respondError(c, err)
			return
		}
		relay(c, answer)
	}
}

// forwardRequest reads who is calling. What the gateway says about its caller only counts with a valid signature.
func (s *Server) forwardRequest(c *gin.Context, p *authz.Principal, acc *store.AccountRuntime) engine.ForwardRequest {
	id, header := identity.GrokIdentity, c.Request.Header
	claims := s.gwSig.Enforce(c.Request.Context(), header, p, hubhttp.ParseCallerClaims(id, header))
	if claims.APIKeyID == 0 {
		claims.APIKeyID = p.APIKeyID
	}
	return engine.ForwardRequest{
		Account:            acc,
		Header:             header,
		Caller:             hubcore.CallerScope{UserID: claims.UserID, APIKeyID: claims.APIKeyID},
		SessionFingerprint: claims.SessionFingerprint,
		Probe:              claims.IsProbe,
		UpstreamModel:      strings.TrimSpace(header.Get(id.HeaderUpstreamModel())),
	}
}

// relay streams an answer to the caller.
func relay(c *gin.Context, answer *engine.Answer) {
	defer answer.Body.Close()
	for name, values := range answer.Header {
		if !hiddenResponseHeaders[http.CanonicalHeaderKey(name)] && !hubcore.IsHopByHopHeader(name) {
			c.Writer.Header()[http.CanonicalHeaderKey(name)] = values
		}
	}
	c.Writer.WriteHeader(answer.Status)
	c.Writer.WriteHeaderNow()
	buf := make([]byte, copyBuffer)
	for {
		n, err := answer.Body.Read(buf)
		if n > 0 {
			if _, werr := c.Writer.Write(buf[:n]); werr != nil {
				return
			}
			c.Writer.Flush()
		}
		if err == io.EOF {
			return
		}
		if err != nil {
			hubhttp.AbortChunkedStream(c)
			return
		}
	}
}
