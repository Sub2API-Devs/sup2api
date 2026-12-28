package httpapi

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

const (
	streamChunkSize                  = 32 * 1024
	maxControlBodyBytes              = 1 << 20
	defaultMultipartMemoryBytes      = 32 << 20
	maxErrorTeeBytes                 = 8 * 1024
	maxStoredErrorTextLen            = 500
	maxSSEEventBytes                 = 32 * 1024 * 1024
	msgResponsesStreamOnly           = "POST /v1/responses requires stream=true / /v1/responses 仅支持流式请求 (stream=true)"
	msgUnsupportedPreviousResponseID = "previous_response_id is not supported on stateless HTTP /v1/responses; send full input history or use WebSocket /v1/responses"
)

var hopByHopRequestHeaders = map[string]bool{
	"authorization":            true,
	"x-api-key":                true,
	"cookie":                   true,
	"user-agent":               true,
	"accept-encoding":          true,
	"host":                     true,
	"connection":               true,
	"keep-alive":               true,
	"proxy-authenticate":       true,
	"proxy-authorization":      true,
	"te":                       true,
	"trailer":                  true,
	"transfer-encoding":        true,
	"upgrade":                  true,
	"content-length":           true,
	"sec-websocket-key":        true,
	"sec-websocket-version":    true,
	"sec-websocket-extensions": true,
	"sec-websocket-protocol":   true,
}

var hopByHopResponseHeaders = map[string]bool{
	"connection":          true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"upgrade":             true,
	"content-length":      true,
	"set-cookie":          true,
}

func (s *Server) registerDataplaneRoutes() {
	v1 := s.router.Group("/v1")
	v1.Use(s.dataplaneAuthMiddleware())
	v1.POST("/responses", s.handleResponsesHTTP)
	v1.GET("/responses", s.handleResponsesWS)
	v1.POST("/images/generations", s.handleImagesHTTP)
	v1.POST("/images/edits", s.handleImagesHTTP)
}

func (s *Server) dataplaneAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		rawTok := authz.ExtractToken(c)
		if rawTok == "" {
			respondOpenAIError(c, http.StatusUnauthorized, "authentication_error", "unauthorized", "Missing authentication token / 缺少鉴权令牌")
			c.Abort()
			return
		}
		p, status, code, msg := s.authSvc.AuthenticateToken(c.Request.Context(), rawTok)
		if status != 0 {
			errType := "authentication_error"
			if status == http.StatusServiceUnavailable {
				errType = "server_error"
			}
			respondOpenAIError(c, status, errType, code, msg)
			c.Abort()
			return
		}
		authz.SetPrincipal(c, p)
		c.Next()
	}
}

func (s *Server) resolveDataplaneAccount(c *gin.Context, resource string) (*authz.Principal, *engine.AccountRuntimeInfo, bool) {
	p, ok := authz.PrincipalFrom(c)
	if !ok {
		respondOpenAIError(c, http.StatusUnauthorized, "authentication_error", "unauthorized", "Authentication required / 需要鉴权")
		return nil, nil, false
	}

	headerAccRaw := strings.TrimSpace(c.GetHeader("X-Codex-Hub-Account-Id"))
	targetAccountID, ok := s.authorizeDataplaneTarget(c, p, resource, headerAccRaw)
	if !ok {
		return nil, nil, false
	}

	acc, activeKeyID, err := s.backend.GetAccountWithActiveKey(c.Request.Context(), targetAccountID)
	if err != nil {
		if errors.Is(err, engine.ErrAccountNotFound) {
			respondOpenAIError(c, http.StatusNotFound, "invalid_request_error", "account_not_found", "Account not found / 账号不存在")
			return nil, nil, false
		}
		respondOpenAIError(c, http.StatusServiceUnavailable, "server_error", "account_load_failed", "Failed to load account / 读取账号失败")
		return nil, nil, false
	}
	if p.IsAccountKey() && (p.APIKeyID <= 0 || activeKeyID <= 0 || p.APIKeyID != activeKeyID) {
		respondOpenAIError(c, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "Invalid or revoked API key / API Key 无效或已吊销")
		return nil, nil, false
	}
	if strings.EqualFold(strings.TrimSpace(acc.Status), store.StatusDisabled) {
		respondOpenAIError(c, http.StatusForbidden, "permission_error", "account_disabled", "Account is disabled / 该账号已被禁用")
		return nil, nil, false
	}
	return p, acc, true
}

func (s *Server) authorizeDataplaneTarget(c *gin.Context, p *authz.Principal, resource, headerAccRaw string) (int64, bool) {
	if p.IsAccountKey() {
		return s.authorizeAccountKeyTarget(c, p, resource, headerAccRaw)
	}
	allowed, err := s.enforcer.Enforce(p.Subject(), authz.ResourceAccounts, authz.ActionWrite)
	if err != nil {
		respondOpenAIError(c, http.StatusServiceUnavailable, "server_error", "service_unavailable", "Authorization check failed / 权限校验失败")
		return 0, false
	}
	if !allowed || headerAccRaw == "" {
		respondOpenAIError(c, http.StatusForbidden, "permission_error", "account_key_required", "Bound account credentials or target account identifier required / 需要绑定账号凭证或指定目标账号标识")
		return 0, false
	}
	parsedID, parseErr := strconv.ParseInt(headerAccRaw, 10, 64)
	if parseErr != nil || parsedID <= 0 {
		respondOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "invalid_account_id", "Invalid target account identifier / 目标账号标识格式无效")
		return 0, false
	}
	return parsedID, true
}

func (s *Server) authorizeAccountKeyTarget(c *gin.Context, p *authz.Principal, resource, headerAccRaw string) (int64, bool) {
	allowed, err := s.enforcer.Enforce(p.Subject(), resource, authz.ActionInvoke)
	if err != nil {
		respondOpenAIError(c, http.StatusServiceUnavailable, "server_error", "service_unavailable", "Authorization check failed / 权限校验失败")
		return 0, false
	}
	if !allowed {
		respondOpenAIError(c, http.StatusForbidden, "permission_error", "forbidden", "Insufficient permissions / 权限不足")
		return 0, false
	}
	if headerAccRaw != "" {
		parsedID, parseErr := strconv.ParseInt(headerAccRaw, 10, 64)
		if parseErr != nil || parsedID != p.AccountID {
			respondOpenAIError(c, http.StatusForbidden, "permission_error", "cross_account_denied", "Cross-account access denied / 禁止跨账号调用")
			return 0, false
		}
	}
	return p.AccountID, true
}

func (s *Server) extractDataplaneHeaders(ctx context.Context, h http.Header, p *authz.Principal) (map[string]string, engine.RelayMeta, string, bool) {
	clean := make(map[string]string, len(h))
	var meta engine.RelayMeta
	var wsInitRaw string
	var isProbe bool

	for k, vals := range h {
		if len(vals) == 0 {
			continue
		}
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "" || strings.HasPrefix(lower, "x-sub2api-") {
			continue
		}
		if strings.HasPrefix(lower, "x-codex-hub-") {
			applyDataplaneHubHeader(lower, strings.TrimSpace(vals[0]), &meta, &wsInitRaw, &isProbe)
			continue
		}
		if hopByHopRequestHeaders[lower] {
			continue
		}
		clean[k] = strings.Join(vals, ", ")
	}

	if meta.RequestID == "" {
		meta.RequestID = strings.TrimSpace(h.Get("X-Request-Id"))
	}
	s.enforceGatewaySigPolicy(ctx, h, p, &meta, &isProbe)
	if !isProbe && meta.APIKeyID == 0 && p != nil && p.APIKeyID > 0 {
		meta.APIKeyID = p.APIKeyID
	}
	if isProbe {
		meta.SessionFingerprint = normalizeProbeFingerprint(meta.SessionFingerprint)
	}
	return clean, meta, wsInitRaw, isProbe
}

func applyDataplaneHubHeader(lower, val string, meta *engine.RelayMeta, wsInitRaw *string, isProbe *bool) {
	switch lower {
	case "x-codex-hub-client-protocol":
		meta.ClientProtocol = val
	case "x-codex-hub-session-fp":
		meta.SessionFingerprint = val
	case "x-codex-hub-session-fingerprint":
		meta.SessionFingerprint = cmp.Or(meta.SessionFingerprint, val)
	case "x-codex-hub-api-key-id":
		meta.APIKeyID, _ = strconv.ParseInt(val, 10, 64)
	case "x-codex-hub-user-id":
		meta.UserID, _ = strconv.ParseInt(val, 10, 64)
	case "x-codex-hub-request-id":
		meta.RequestID = val
	case "x-codex-hub-upstream-model":
		meta.UpstreamModel = val
	case "x-codex-hub-endpoint":
		meta.Endpoint = val
	case "x-codex-hub-is-probe":
		*isProbe = val == "1" || strings.EqualFold(val, "true")
	case "x-codex-hub-ws-init":
		*wsInitRaw = val
	}
}

func normalizeProbeFingerprint(fp string) string {
	if fp == "" {
		return "probe-hub"
	}
	if strings.HasPrefix(fp, "probe-") {
		return fp
	}
	return "probe-" + fp
}

func isClientCanceled(reqCtx context.Context, err error) bool {
	return err != nil && reqCtx != nil && reqCtx.Err() != nil && errors.Is(err, context.Canceled)
}

func hasNonEmptyPreviousResponseID(rawBody []byte) bool {
	prev := gjson.GetBytes(rawBody, "previous_response_id")
	if !prev.Exists() || prev.Type == gjson.Null {
		return false
	}
	if prev.Type == gjson.String {
		return strings.TrimSpace(prev.Str) != ""
	}
	return true
}

func (s *Server) handleResponsesHTTP(c *gin.Context) {
	p, acc, ok := s.resolveDataplaneAccount(c, authz.ResourceResponses)
	if !ok {
		return
	}
	rawBody, err := s.readDataplaneBody(c)
	if err != nil {
		s.touchPrincipalKey(p)
		if isBodyTooLargeError(err) {
			respondOpenAIError(c, http.StatusRequestEntityTooLarge, "invalid_request_error", "payload_too_large", "Request body exceeds maximum allowed size / 请求体超出大小上限")
			return
		}
		respondOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "read_body_failed", "Failed to read request body / 读取请求体失败")
		return
	}

	if gjson.ValidBytes(rawBody) {
		if hasNonEmptyPreviousResponseID(rawBody) {
			s.touchPrincipalKey(p)
			respondOpenAIParamError(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id", "unsupported_parameter", msgUnsupportedPreviousResponseID)
			return
		}
		if gjson.GetBytes(rawBody, "stream").Type == gjson.False {
			s.touchPrincipalKey(p)
			respondOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "stream_required", msgResponsesStreamOnly)
			return
		}
	}

	reqCtx := c.Request.Context()
	cleanHeaders, meta, _, isProbe := s.extractDataplaneHeaders(reqCtx, c.Request.Header, p)
	meta.Endpoint = "/v1/responses"
	meta.Stream = true

	res, err := s.eng.ExecuteResponsesHTTP(reqCtx, *acc, meta, cleanHeaders, rawBody)
	s.finishDataplaneHTTP(c, p, *acc, res, err, isProbe)
}

func (s *Server) handleImagesHTTP(c *gin.Context) {
	p, acc, ok := s.resolveDataplaneAccount(c, authz.ResourceImages)
	if !ok {
		return
	}
	rawBody, err := s.readImagesRequestBody(c)
	if err != nil {
		s.touchPrincipalKey(p)
		if isBodyTooLargeError(err) {
			respondOpenAIError(c, http.StatusRequestEntityTooLarge, "invalid_request_error", "payload_too_large", "Image request exceeds size limit / 图片请求超出大小上限")
			return
		}
		respondOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "invalid_image_request", ensureBilingual(err.Error(), "图片请求参数无效"))
		return
	}

	reqCtx := c.Request.Context()
	cleanHeaders, meta, _, isProbe := s.extractDataplaneHeaders(reqCtx, c.Request.Header, p)
	meta.Endpoint = c.Request.URL.Path
	cleanHeaders["Content-Type"] = "application/json"

	res, err := s.eng.ExecuteImagesHTTP(reqCtx, *acc, meta, c.Request.URL.Path, cleanHeaders, rawBody)
	s.finishDataplaneHTTP(c, p, *acc, res, err, isProbe)
}

func (s *Server) finishDataplaneHTTP(
	c *gin.Context,
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	res *engine.UpstreamHTTPResult,
	err error,
	isProbe bool,
) {
	reqCtx := c.Request.Context()
	if err != nil {
		if isClientCanceled(reqCtx, err) || isLocalPreSendError(err) {
			s.touchPrincipalKey(p)
		} else {
			s.recordDataplaneOutcome(p, acc, statusFromDataplaneError(err), nil, nil, err, dataplaneOutcomeFlags{isProbe: isProbe})
		}
		respondDataplaneError(c, err)
		return
	}
	defer res.Close()

	body429Prefix := buffer429UpstreamBody(res)
	shield429 := s.maybeApplyRateLimitShieldWithBody(c, acc, res.StatusCode, res.Headers, body429Prefix)
	errSnippet, streamFailed := streamUpstreamHTTPResponse(c, res)
	s.recordDataplaneOutcome(p, acc, res.StatusCode, res.Headers, errSnippet, nil, dataplaneOutcomeFlags{
		isProbe:      isProbe,
		shield429:    shield429,
		streamFailed: streamFailed,
	})
}
