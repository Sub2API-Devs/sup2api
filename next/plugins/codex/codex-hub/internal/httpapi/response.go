package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

const healthCheckTimeout = 3 * time.Second

func respondData(c *gin.Context, httpStatus int, payload any) {
	c.JSON(httpStatus, gin.H{"data": payload})
}

func respondError(c *gin.Context, httpStatus int, code, message string) {
	c.JSON(httpStatus, gin.H{
		"error": gin.H{
			"code":    code,
			"message": message,
		},
	})
}

func respondOpenAIError(c *gin.Context, httpStatus int, errType, code, message string) {
	c.JSON(httpStatus, gin.H{
		"error": gin.H{
			"type":    errType,
			"code":    code,
			"message": message,
		},
	})
}

func respondOpenAIParamError(c *gin.Context, httpStatus int, errType, param, code, message string) {
	c.JSON(httpStatus, gin.H{
		"error": gin.H{
			"message": message,
			"type":    errType,
			"param":   param,
			"code":    code,
		},
	})
}

// ensureBilingual appends zhFallback to a message that carries no Chinese half of its own.
func ensureBilingual(msg, zhFallback string) string {
	clean := strings.TrimSpace(msg)
	if clean == "" {
		return zhFallback
	}
	if strings.Contains(clean, " / ") && strings.IndexFunc(clean, isHan) >= 0 {
		return clean
	}
	return clean + " / " + zhFallback
}

func isHan(r rune) bool { return unicode.Is(unicode.Han, r) }

func sanitizeStoreInvalidInputMessage(err error) string {
	raw := strings.TrimSpace(err.Error())
	raw = strings.TrimPrefix(raw, "store: invalid input:")
	raw = strings.TrimPrefix(raw, "store: invalid input")
	raw = strings.TrimPrefix(raw, "store:")
	raw = strings.TrimSpace(raw)

	switch {
	case raw == "":
		return "Invalid input parameters / 请求参数无效"
	case strings.Contains(raw, "settings_json must be a valid JSON object"):
		return "Settings must be a valid JSON object / 设置必须是有效的 JSON 对象"
	case strings.Contains(raw, "access_token is required"):
		return "access_token is required / access_token 不能为空"
	case strings.Contains(raw, "account_id does not match account_api_key"):
		return "account_id does not match account_api_key / account_id 与单号密钥不匹配"
	case strings.Contains(raw, "invalid proxy URL"):
		return ensureBilingual(raw, "代理地址格式无效")
	case strings.Contains(raw, "automation mode must be"):
		return ensureBilingual(raw, "自动策略模式必须为 inherit、on 或 off")
	case strings.Contains(raw, "auto_reset_threshold_dir must be"):
		return ensureBilingual(raw, "重置阈值方向必须为空、gte 或 lte")
	case strings.Contains(raw, "status is required"):
		return "Account status is required / 账号状态不能为空"
	case strings.Contains(raw, "admin key override"):
		return ensureBilingual(raw, "管理密钥格式无效")
	default:
		return ensureBilingual(raw, "请求参数无效")
	}
}

const authRejectedZh = "账号授权已失效，请重新授权"

// clientErrorText is err for an API client: a refresh failure in English only.
func clientErrorText(err error) string {
	var refErr *engine.RefreshError
	if errors.As(err, &refErr) {
		return refErr.ClientMessage()
	}
	return err.Error()
}

func (s *Server) respondEngineError(c *gin.Context, err error) {
	if err == nil {
		return
	}
	var refErr *engine.RefreshError
	if engine.IsAuthRejected(err) && errors.As(err, &refErr) {
		respondOpenAIError(c, http.StatusUnauthorized, "invalid_request_error", "upstream_auth_rejected", ensureBilingual(refErr.Message, authRejectedZh))
		return
	}

	var flowErr *engine.OAuthFlowError
	if errors.As(err, &flowErr) && flowErr != nil {
		if flowErr.Code == "auth_rejected" {
			respondOpenAIError(c, http.StatusUnauthorized, "invalid_request_error", "upstream_auth_rejected", flowErr.Message)
			return
		}
		st := flowErr.StatusCode
		if st <= 0 {
			st = http.StatusBadGateway
		}
		code := flowErr.Code
		if code == "" {
			code = "oauth_error"
		}
		respondError(c, st, code, ensureBilingual(flowErr.Message, "授权流程请求失败"))
		return
	}

	if errors.As(err, &refErr) && refErr != nil {
		respondError(c, http.StatusBadGateway, "refresh_failed", ensureBilingual(refErr.Message, "刷新账号凭证失败"))
		return
	}

	if errors.Is(err, store.ErrNotFound) || errors.Is(err, engine.ErrAccountNotFound) {
		respondError(c, http.StatusNotFound, "not_found", "Record not found / 记录不存在")
		return
	}
	if errors.Is(err, store.ErrInvalidInput) {
		respondError(c, http.StatusBadRequest, "invalid_input", sanitizeStoreInvalidInputMessage(err))
		return
	}
	if errors.Is(err, store.ErrDuplicate) {
		respondError(c, http.StatusConflict, "duplicate", "Duplicate record / 记录已存在")
		return
	}
	if st, ok := status.FromError(err); ok && st.Code() == codes.InvalidArgument {
		respondError(c, http.StatusBadRequest, "invalid_argument", ensureBilingual(st.Message(), "请求参数无效"))
		return
	}

	if s != nil && s.log != nil && c != nil && c.Request != nil {
		s.log.ErrorContext(c.Request.Context(), "codex-hub internal error", "path", c.Request.URL.Path, "error", err.Error())
	}
	respondError(c, http.StatusInternalServerError, "internal_error", "Internal server error / 服务内部错误")
}

func respondDataplaneError(c *gin.Context, err error) {
	if isBodyTooLargeError(err) {
		respondOpenAIError(c, http.StatusRequestEntityTooLarge, "invalid_request_error", "payload_too_large", "Request body exceeds maximum allowed size / 请求体超出大小上限")
		return
	}
	if paramErr, ok := asRequestParamError(err); ok {
		respondOpenAIParamError(c, http.StatusBadRequest, "invalid_request_error", paramErr.Param, paramErr.Code, paramErr.Message)
		return
	}
	if st, ok := status.FromError(err); ok && st.Code() == codes.InvalidArgument {
		respondOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "invalid_request", ensureBilingual(st.Message(), "请求参数无效"))
		return
	}
	if engine.IsAuthRejected(err) {
		respondOpenAIError(c, http.StatusUnauthorized, "invalid_request_error", "upstream_auth_rejected", clientErrorText(err))
		return
	}
	if engine.IsTransientRefreshError(err) {
		respondOpenAIError(c, http.StatusServiceUnavailable, "upstream_error", "upstream_refresh_transient", "Upstream OAuth token refresh temporarily unavailable / 上游令牌刷新暂时失败，请稍后重试")
		return
	}
	if errors.Is(err, bridge.ErrLocalWSCapacity) {
		httpStatus := http.StatusServiceUnavailable
		if strings.EqualFold(strings.TrimSpace(c.GetHeader("Upgrade")), "websocket") {
			httpStatus = http.StatusUpgradeRequired
		}
		respondOpenAIError(c, httpStatus, "server_error", "local_ws_capacity", "Local WebSocket connection capacity reached / 本地 WebSocket 并发连接数已满")
		return
	}
	if errors.Is(err, bridge.ErrLocalTransport) {
		respondOpenAIError(c, http.StatusServiceUnavailable, "server_error", "local_bridge_unavailable", "Local transport bridge is unavailable / 本地传输桥暂不可用")
		return
	}
	if errors.Is(err, engine.ErrAccountNotFound) || errors.Is(err, store.ErrNotFound) {
		respondOpenAIError(c, http.StatusNotFound, "invalid_request_error", "account_not_found", "Account not found / 账号不存在")
		return
	}
	if errors.Is(err, context.Canceled) {
		c.Status(499)
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		respondOpenAIError(c, http.StatusGatewayTimeout, "upstream_error", "upstream_timeout", "Upstream request timed out / 上游请求超时")
		return
	}
	respondOpenAIError(c, http.StatusBadGateway, "upstream_error", "bad_gateway", "Upstream transport failed / 上游传输连接失败")
}

func isLocalPreSendError(err error) bool {
	if err == nil {
		return false
	}
	if isBodyTooLargeError(err) || errors.Is(err, bridge.ErrLocalWSCapacity) || errors.Is(err, bridge.ErrLocalTransport) {
		return true
	}
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.InvalidArgument
}

func isBodyTooLargeError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errPayloadTooLarge) {
		return true
	}
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

func (s *Server) handleHealthz(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), healthCheckTimeout)
	defer cancel()

	dbOK := s.store != nil && s.store.Ping(ctx) == nil
	vkOK := s.valkey != nil && s.valkey.Ping(ctx) == nil

	brHealth := bridge.HealthStatus{Healthy: false, Mode: bridge.ModeDirect}
	if s.eng != nil && s.eng.Bridge() != nil {
		brHealth = s.eng.Bridge().Health()
	}

	allOK := dbOK && vkOK && brHealth.Healthy
	httpStatus := http.StatusOK
	state := "ok"
	if !allOK {
		httpStatus = http.StatusServiceUnavailable
		state = "unhealthy"
	}

	c.JSON(httpStatus, gin.H{
		"status":         state,
		"bridge_mode":    string(brHealth.Mode),
		"bridge_healthy": brHealth.Healthy,
		"db_healthy":     dbOK,
		"valkey_healthy": vkOK,
	})
}
