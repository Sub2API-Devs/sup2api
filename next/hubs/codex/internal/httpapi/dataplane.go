package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

const (
	streamChunkSize                  = 32 * 1024
	defaultMultipartMemoryBytes      = 32 << 20
	maxRefusalBodyBytes              = 1 << 20
	maxErrorTeeBytes                 = 8 * 1024
	maxStoredErrorTextLen            = 500
	maxSSEEventBytes                 = 32 * 1024 * 1024
	msgResponsesStreamOnly           = "POST /v1/responses requires stream=true / /v1/responses 仅支持流式请求 (stream=true)"
	msgUnsupportedPreviousResponseID = "previous_response_id is not supported on stateless HTTP /v1/responses; send full input history or use WebSocket /v1/responses"
)

// ownRequestHeaders belong to the caller's own connection and login, next to the hop-by-hop headers.
var ownRequestHeaders = map[string]bool{
	"authorization":            true,
	"x-api-key":                true,
	"cookie":                   true,
	"user-agent":               true,
	"accept-encoding":          true,
	"host":                     true,
	"content-length":           true,
	"sec-websocket-key":        true,
	"sec-websocket-version":    true,
	"sec-websocket-extensions": true,
	"sec-websocket-protocol":   true,
}

func (s *Server) registerDataplaneRoutes() {
	v1 := s.router.Group("/v1")
	v1.Use(s.access.Middleware)
	v1.POST("/responses", s.handleResponsesHTTP)
	v1.GET("/responses", s.handleResponsesWS)
	v1.POST("/images/generations", s.handleImagesHTTP)
	v1.POST("/images/edits", s.handleImagesHTTP)
}

func (s *Server) resolveDataplaneAccount(c *gin.Context, resource string) (*authz.Principal, *engine.AccountRuntimeInfo, bool) {
	p, _ := authz.PrincipalFrom(c)
	id, ok := s.access.Target(c, p, resource)
	if !ok {
		return nil, nil, false
	}
	acc, activeKeyID, err := s.backend.GetAccountWithActiveKey(c.Request.Context(), id)
	if errors.Is(err, engine.ErrAccountNotFound) {
		respondOpenAIError(c, http.StatusNotFound, "invalid_request_error", "account_not_found", "Account not found / 账号不存在")
		return nil, nil, false
	}
	if err != nil {
		respondOpenAIError(c, http.StatusServiceUnavailable, "server_error", "account_load_failed", "Failed to load account / 读取账号失败")
		return nil, nil, false
	}
	return p, acc, s.access.CheckActiveKey(c, p, activeKeyID)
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
	p, acc, ok := s.resolveDataplaneAccount(c, store.ResourceResponses)
	if !ok {
		return
	}
	rawBody, err := s.readDataplaneBody(c)
	if err != nil {
		s.touchPrincipalKey(p)
		if refuseOverBodyBudget(c, err) {
			return
		}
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
	p, acc, ok := s.resolveDataplaneAccount(c, store.ResourceImages)
	if !ok {
		return
	}
	rawBody, err := s.readImagesRequestBody(c)
	if err != nil {
		s.touchPrincipalKey(p)
		if refuseOverBodyBudget(c, err) {
			return
		}
		if isBodyTooLargeError(err) {
			respondOpenAIError(c, http.StatusRequestEntityTooLarge, "invalid_request_error", "payload_too_large", "Image request exceeds size limit / 图片请求超出大小上限")
			return
		}
		respondOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "invalid_image_request", hubhttp.EnsureBilingual(err.Error(), "图片请求参数无效"))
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
			s.recordDataplaneOutcome(p, acc, statusFromDataplaneError(err), nil, nil, err, dataplaneOutcomeFlags{isProbe: isProbe, proxyFailed: isProxyFailure(err)})
		}
		respondDataplaneError(c, err)
		return
	}
	defer res.Close()

	bodyPrefix := bufferRefusalBody(res)
	proxyFailed := correctProxyHTML403(res, bodyPrefix)
	if proxyFailed {
		bodyPrefix = res.BodyBytes
	}
	shield429 := s.maybeApplyRateLimitShieldWithBody(c, acc, res.StatusCode, res.Headers, bodyPrefix)
	sent := streamUpstreamHTTPResponse(c, res)
	var broken error
	if sent.broken != nil {
		broken = fmt.Errorf("upstream stream ended before completion: %w", sent.broken)
	}
	s.recordDataplaneOutcome(p, acc, res.StatusCode, res.Headers, sent.errSnippet, broken, dataplaneOutcomeFlags{
		isProbe:      isProbe,
		shield429:    shield429,
		proxyFailed:  proxyFailed,
		streamFailed: sent.failed,
	})
}
