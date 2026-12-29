package httpapi

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func (s *Server) registerDataplaneRoutes() {
	// All methods: the dispatcher answers unknown calls with 404 itself.
	s.router.Any("/v1beta/*rest", s.handleV1ModelsDispatch)
	s.router.Any("/v1/*rest", s.handleV1ModelsDispatch)
}

func writeBackendNotFound(c *gin.Context) {
	c.JSON(http.StatusNotFound, gin.H{
		"error": gin.H{
			"code":    "not_found",
			"message": "route not found",
		},
	})
}

func (s *Server) handleV1ModelsDispatch(c *gin.Context) {
	if c.Request.Method != http.MethodPost {
		writeBackendNotFound(c)
		return
	}
	model, method, ok := parseModelActionPath(c.Param("rest"))
	if !ok {
		writeBackendNotFound(c)
		return
	}

	p, rec, authOK := s.authenticateAndResolveDataplane(c)
	if !authOK {
		return
	}
	s.touchPrincipalKey(p)
	rawBody, ok := hubhttp.ReadBody(c, s.maxBodyLimit)
	if !ok {
		return
	}
	if method == "countTokens" {
		s.handleCountTokens(c, rawBody)
		return
	}

	ctx := c.Request.Context()
	claims := s.gwSig.Enforce(ctx, c.Request.Header, p, hubhttp.ParseCallerClaims(identity.Identity, c.Request.Header))
	upstreamModel := cmp.Or(strings.TrimSpace(c.GetHeader(identity.Identity.HeaderUpstreamModel())), model)
	genIn := engine.GenerateInput{
		Account:       *rec,
		Model:         model,
		UpstreamModel: upstreamModel,
		RawBody:       rawBody,
		IsProbe:       claims.IsProbe,
	}

	if method == "generateContent" {
		s.handleGenerateContent(c, genIn)
		return
	}
	s.handleStreamGenerateContent(c, genIn)
}

func parseModelActionPath(rest string) (model, method string, ok bool) {
	trimmed := strings.TrimPrefix(rest, "/")
	actionPart, hasPrefix := strings.CutPrefix(trimmed, "models/")
	if !hasPrefix {
		return "", "", false
	}
	colonIdx := strings.LastIndexByte(actionPart, ':')
	if colonIdx <= 0 {
		return "", "", false
	}
	rawModel := strings.TrimSpace(actionPart[:colonIdx])
	rawModel = strings.TrimPrefix(strings.TrimPrefix(rawModel, "/"), "models/")
	method = strings.TrimSpace(actionPart[colonIdx+1:])
	if rawModel == "" {
		return "", "", false
	}
	switch method {
	case "generateContent", "streamGenerateContent", "countTokens":
		return rawModel, method, true
	default:
		return "", "", false
	}
}

func (s *Server) handleCountTokens(c *gin.Context, rawBody []byte) {
	out, err := engine.EstimateCountTokens(rawBody)
	if err != nil {
		hubhttp.WriteHubError(c, &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Type:       hubcore.TypeInvalidRequest,
			Code:       hubcore.CodeInvalidRequest,
			Message:    "Invalid JSON payload for countTokens / countTokens 请求体 JSON 无效",
		})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", out)
}

func (s *Server) handleGenerateContent(c *gin.Context, in engine.GenerateInput) {
	out, err := s.eng.ExecuteGenerate(c.Request.Context(), in)
	if err != nil {
		s.writeDataplaneError(c, in.Account, err)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", out.Body)
}

func (s *Server) handleStreamGenerateContent(c *gin.Context, in engine.GenerateInput) {
	reqCtx := c.Request.Context()
	committed := false
	flusher, _ := c.Writer.(http.Flusher)

	_, err := s.eng.ExecuteStreamGenerate(reqCtx, in, func(frame []byte) error {
		if !committed {
			committed = true
			c.Header("Content-Type", "text/event-stream; charset=utf-8")
			c.Header("Cache-Control", "no-store")
			c.Header("Connection", "keep-alive")
			c.Header("X-Accel-Buffering", "no")
			c.Status(http.StatusOK)
		}
		if _, wErr := c.Writer.Write([]byte("data: ")); wErr != nil {
			return wErr
		}
		if _, wErr := c.Writer.Write(frame); wErr != nil {
			return wErr
		}
		if _, wErr := c.Writer.Write([]byte("\n\n")); wErr != nil {
			return wErr
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})
	if err == nil || errors.Is(reqCtx.Err(), context.Canceled) {
		return
	}
	if !committed {
		s.writeDataplaneError(c, in.Account, err)
		return
	}
	he := s.asHubError(in.Account, err)
	_, _ = c.Writer.Write([]byte("data: "))
	_, _ = c.Writer.Write(he.Envelope())
	_, _ = c.Writer.Write([]byte("\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
}

func (s *Server) authenticateAndResolveDataplane(c *gin.Context) (*authz.Principal, *engine.AccountRecord, bool) {
	p, ok := s.access.Authenticate(c)
	if !ok {
		return nil, nil, false
	}
	id, ok := s.access.Target(c, p, store.ResourceModels)
	if !ok {
		return nil, nil, false
	}
	generation := s.eng.Generation(id) // before the account is read, see there
	rec, activeKeyID, err := s.backend.GetAccountRecordWithKeyID(c.Request.Context(), id)
	if errors.Is(err, ErrAccountNotFound) {
		hubhttp.Refuse(c, http.StatusNotFound, hubcore.TypeAccount, hubcore.CodeAccountNotFound, "Account not found / 账号不存在")
		return nil, nil, false
	}
	if err != nil {
		hubhttp.Refuse(c, http.StatusServiceUnavailable, hubcore.TypeServer, "account_load_failed", "Failed to load account / 读取账号失败")
		return nil, nil, false
	}
	rec.Generation = generation
	return p, rec, s.access.CheckActiveKey(c, p, activeKeyID)
}

// extractGeminiToken also takes the key where the Google clients put it.
func extractGeminiToken(c *gin.Context) string {
	return cmp.Or(authz.ExtractToken(c), strings.TrimSpace(c.GetHeader("x-goog-api-key")))
}

func (s *Server) writeDataplaneError(c *gin.Context, acc engine.AccountRecord, err error) {
	hubhttp.WriteHubError(c, s.asHubError(acc, err))
}

func (s *Server) asHubError(acc engine.AccountRecord, err error) *hubcore.HubError {
	var he *hubcore.HubError
	if errors.As(err, &he) {
		cp := *he
		cp.Message = s.eng.Redact(cp.Message, acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken)
		return &cp
	}
	return &hubcore.HubError{
		HTTPStatus: http.StatusBadGateway,
		Type:       hubcore.TypeUpstream,
		Code:       hubcore.CodeUpstreamBadGateway,
		Message:    s.eng.Redact(err.Error(), acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken),
	}
}
