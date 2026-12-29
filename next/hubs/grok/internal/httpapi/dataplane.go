package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strconv"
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

const (
	typeAuthentication = "authentication_error"
	typePermission     = "permission_error"
	copyBuffer         = 32 << 10
)

// hiddenResponseHeaders belong to one connection or to the Hub's own login at xAI.
var hiddenResponseHeaders = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true, "Te": true,
	"Trailer": true, "Transfer-Encoding": true, "Upgrade": true, "Content-Length": true, "Set-Cookie": true, "Alt-Svc": true,
}

func (s *Server) registerDataplane() {
	v1 := s.router.Group("/v1", s.dataplaneAuth)
	v1.POST("/responses", s.forward(grok.KindResponses, store.ResourceResponses, "/responses"))
	v1.POST("/chat/completions", s.forward(grok.KindChat, store.ResourceChat, "/chat/completions"))
	v1.POST("/images/generations", s.forward(grok.KindImages, store.ResourceImages, "/images/generations"))
	v1.POST("/images/edits", s.forward(grok.KindImages, store.ResourceImages, "/images/edits"))
	v1.GET("/models", s.forward(grok.KindModels, store.ResourceModels, "/models"))

	for _, group := range []*gin.RouterGroup{v1, s.router.Group("/grok/v1", noStore, s.dataplaneAuth)} {
		for _, action := range []string{"/videos/generations", "/videos/edits", "/videos/extensions"} {
			group.POST(action, s.forward(grok.KindVideos, store.ResourceMedia, action))
		}
		group.GET("/videos/:id", s.forward(grok.KindVideoStatus, store.ResourceMedia, ""))
		group.POST("/tts", s.forward(grok.KindTTS, store.ResourceMedia, "/tts"))
		group.POST("/stt", s.forward(grok.KindSTT, store.ResourceMedia, "/stt"))
	}
}

// noStore covers /grok/v1, which the shared security headers do not know as an API path.
func noStore(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Next()
}

func refuse(c *gin.Context, status int, errType, code, msg string) {
	hubhttp.WriteHubError(c, &hubcore.HubError{HTTPStatus: status, Type: errType, Code: code, Message: msg})
	c.Abort()
}

func (s *Server) dataplaneAuth(c *gin.Context) {
	token := authz.ExtractToken(c)
	if token == "" {
		refuse(c, http.StatusUnauthorized, typeAuthentication, "unauthorized", "Missing API key / 缺少 API Key")
		return
	}
	p, status, code, msg := s.auth.AuthenticateToken(c.Request.Context(), token)
	if status != 0 {
		errType := typeAuthentication
		if status >= 500 {
			errType = hubcore.TypeServer
		}
		refuse(c, status, errType, code, msg)
		return
	}
	authz.SetPrincipal(c, p)
	c.Next()
}

// targetAccount returns the account of a data-plane call: the one of the account key, or the one a manager names.
func (s *Server) targetAccount(c *gin.Context, p *authz.Principal, resource string) (int64, bool) {
	action := authz.ActionInvoke
	if !p.IsAccountKey() {
		resource, action = authz.ResourceAccounts, authz.ActionWrite
	}
	allowed, err := s.cfg.Enforcer.Enforce(p.Subject(), resource, action)
	if err != nil {
		refuse(c, http.StatusServiceUnavailable, hubcore.TypeServer, "service_unavailable", "Authorization check failed / 权限校验失败")
		return 0, false
	}
	named := strings.TrimSpace(c.GetHeader(identity.GrokIdentity.HeaderAccountID()))
	if !allowed || (named == "" && !p.IsAccountKey()) {
		refuse(c, http.StatusForbidden, typePermission, "account_key_required", "An account key is required / 需要使用单号密钥调用")
		return 0, false
	}
	if named == "" {
		return p.AccountID, true
	}
	id, err := strconv.ParseInt(named, 10, 64)
	if err != nil || id <= 0 {
		refuse(c, http.StatusBadRequest, hubcore.TypeInvalidRequest, hubcore.CodeInvalidRequest, "Invalid account ID header / 账号标识无效")
		return 0, false
	}
	if !p.CanAccessAccount(id) {
		refuse(c, http.StatusForbidden, typePermission, "cross_account_denied", "The key belongs to another account / 禁止跨账号调用")
		return 0, false
	}
	return id, true
}

func (s *Server) loadTarget(c *gin.Context, p *authz.Principal, resource string) (*store.AccountRuntime, bool) {
	id, ok := s.targetAccount(c, p, resource)
	if !ok {
		return nil, false
	}
	acc, err := s.cfg.Store.GetAccountRuntime(c.Request.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		refuse(c, http.StatusNotFound, hubcore.TypeInvalidRequest, hubcore.CodeAccountNotFound, "Account not found / 账号不存在")
		return nil, false
	}
	if err != nil {
		s.log.Error("grok-hub: load account", "account_id", id, "error", err.Error())
		refuse(c, http.StatusServiceUnavailable, hubcore.TypeServer, "account_load_failed", "The account cannot be loaded / 读取账号失败")
		return nil, false
	}
	// The key cache may be a moment behind a rotation.
	if p.IsAccountKey() && p.APIKeyID != acc.ActiveAPIKeyID {
		refuse(c, http.StatusUnauthorized, typeAuthentication, hubcore.CodeInvalidAPIKey, "Invalid or revoked API key / API Key 无效或已吊销")
		return nil, false
	}
	return acc, true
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
		body, ok := readBody(c, int64(s.cfg.MaxBodyMB)<<20)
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
		if !hiddenResponseHeaders[http.CanonicalHeaderKey(name)] {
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
			cutConnection(c.Request.Context())
			return
		}
	}
}
