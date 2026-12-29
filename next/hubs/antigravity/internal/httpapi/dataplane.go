package httpapi

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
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
	// Catch ALL methods and subpaths under /v1beta and /v1 so unmatched calls (including GET /v1beta/...)
	// always return 404 JSON {"error":{"code":"not_found","message":"route not found"}} and NEVER fall into SPA (§2.3 #16).
	s.router.Any("/v1beta", writeBackendNotFound)
	s.router.Any("/v1beta/*rest", s.handleV1ModelsDispatch)
	s.router.Any("/v1", writeBackendNotFound)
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
	rawBody, err := readBoundedBody(c, s.maxBodyLimit)
	if err != nil {
		s.touchPrincipalKey(p)
		if isMaxBytesError(err) {
			hubhttp.WriteHubError(c, &hubcore.HubError{
				HTTPStatus: http.StatusRequestEntityTooLarge,
				Type:       hubcore.TypeInvalidRequest,
				Code:       hubcore.CodeInvalidRequest,
				Message:    "Request body exceeds maximum allowed size / 请求体超出大小上限",
			})
			return
		}
		hubhttp.WriteHubError(c, &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Type:       hubcore.TypeInvalidRequest,
			Code:       hubcore.CodeInvalidRequest,
			Message:    "Failed to read request body / 读取请求体失败",
		})
		return
	}

	s.touchPrincipalKey(p)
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
	rawTok := extractGeminiToken(c)
	if rawTok == "" {
		hubhttp.WriteHubError(c, &hubcore.HubError{
			HTTPStatus: http.StatusUnauthorized,
			Type:       hubcore.TypeInvalidRequest,
			Code:       hubcore.CodeInvalidAPIKey,
			Message:    "Missing authentication token / 缺少鉴权令牌",
		})
		return nil, nil, false
	}
	ctx := c.Request.Context()
	p, status, code, msg := s.authSvc.AuthenticateToken(ctx, rawTok)
	if status != 0 {
		errType := hubcore.TypeInvalidRequest
		if status == http.StatusServiceUnavailable {
			errType = hubcore.TypeServer
		}
		hubhttp.WriteHubError(c, &hubcore.HubError{HTTPStatus: status, Type: errType, Code: code, Message: msg})
		return nil, nil, false
	}

	targetID, ok := s.authorizeDataplaneAccountID(c, p)
	if !ok {
		return nil, nil, false
	}
	generation := s.eng.Generation(targetID) // before the account is read, see there
	rec, activeKeyID, err := s.backend.GetAccountRecordWithKeyID(ctx, targetID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			hubhttp.WriteHubError(c, &hubcore.HubError{
				HTTPStatus: http.StatusNotFound,
				Type:       hubcore.TypeAccount,
				Code:       hubcore.CodeAccountNotFound,
				Message:    "Account not found / 账号不存在",
			})
			return nil, nil, false
		}
		hubhttp.WriteHubError(c, &hubcore.HubError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       hubcore.TypeServer,
			Code:       "account_load_failed",
			Message:    "Failed to load account / 读取账号失败",
		})
		return nil, nil, false
	}
	if p.IsAccountKey() && (p.APIKeyID <= 0 || activeKeyID <= 0 || p.APIKeyID != activeKeyID) {
		hubhttp.WriteHubError(c, &hubcore.HubError{
			HTTPStatus: http.StatusUnauthorized,
			Type:       hubcore.TypeInvalidRequest,
			Code:       hubcore.CodeInvalidAPIKey,
			Message:    "Invalid or revoked API key / API Key 无效或已吊销",
		})
		return nil, nil, false
	}
	rec.Generation = generation
	return p, rec, true
}

func extractGeminiToken(c *gin.Context) string {
	if tok := authz.ExtractToken(c); tok != "" {
		return tok
	}
	if googKey := strings.TrimSpace(c.GetHeader("x-goog-api-key")); googKey != "" {
		return googKey
	}
	return ""
}

func (s *Server) authorizeDataplaneAccountID(c *gin.Context, p *authz.Principal) (int64, bool) {
	hdrAcc := strings.TrimSpace(c.GetHeader(identity.Identity.HeaderAccountID()))
	if p.IsAccountKey() {
		allowed, err := s.enforcer.Enforce(p.Subject(), store.ResourceModels, authz.ActionInvoke)
		if err != nil {
			writePolicyUnavailable(c)
			return 0, false
		}
		if !allowed {
			writeAccountKeyRequired(c)
			return 0, false
		}
		if hdrAcc != "" {
			parsed, pErr := strconv.ParseInt(hdrAcc, 10, 64)
			if pErr != nil || parsed != p.AccountID {
				hubhttp.WriteHubError(c, &hubcore.HubError{
					HTTPStatus: http.StatusForbidden,
					Type:       hubcore.TypeInvalidRequest,
					Code:       "cross_account_denied",
					Message:    "Cross-account access denied / 禁止跨账号调用",
				})
				return 0, false
			}
		}
		return p.AccountID, true
	}

	allowed, err := s.enforcer.Enforce(p.Subject(), authz.ResourceAccounts, authz.ActionWrite)
	if err != nil {
		writePolicyUnavailable(c)
		return 0, false
	}
	if !allowed || hdrAcc == "" {
		writeAccountKeyRequired(c)
		return 0, false
	}
	parsedID, pErr := strconv.ParseInt(hdrAcc, 10, 64)
	if pErr != nil || parsedID <= 0 {
		hubhttp.WriteHubError(c, &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Type:       hubcore.TypeInvalidRequest,
			Code:       hubcore.CodeInvalidRequest,
			Message:    "Invalid X-Antigravity-Hub-Account-Id header / 目标账号 ID 格式无效",
		})
		return 0, false
	}
	return parsedID, true
}

func writePolicyUnavailable(c *gin.Context) {
	hubhttp.WriteHubError(c, &hubcore.HubError{
		HTTPStatus: http.StatusServiceUnavailable,
		Type:       hubcore.TypeServer,
		Code:       "service_unavailable",
		Message:    "Permission check unavailable / 权限校验暂不可用",
	})
}

func writeAccountKeyRequired(c *gin.Context) {
	hubhttp.WriteHubError(c, &hubcore.HubError{
		HTTPStatus: http.StatusForbidden,
		Type:       hubcore.TypeInvalidRequest,
		Code:       "account_key_required",
		Message:    "Per-account API key or X-Antigravity-Hub-Account-Id required / 需要单号密钥或指定目标账号 ID",
	})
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
