package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// statusClientClosed is what nginx logs for a caller that hung up; nobody receives it.
const statusClientClosed = 499

// respondError answers a failed management or data-plane call.
func (s *Server) respondError(c *gin.Context, err error) {
	var hub *hubcore.HubError
	var flow *engine.FlowError
	switch {
	case errors.As(err, &hub):
		hubhttp.WriteHubError(c, hub)
	case errors.As(err, &flow):
		hubhttp.RespondError(c, flow.Status, flow.Code, flow.Message)
	case errors.Is(err, store.ErrNotFound):
		hubhttp.RespondError(c, http.StatusNotFound, hubcore.CodeAccountNotFound, "Account not found / 账号不存在")
	case errors.Is(err, store.ErrInvalidInput):
		_, detail, _ := strings.Cut(err.Error(), "invalid input: ")
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_input", hubhttp.EnsureBilingual(detail, "请求参数无效"))
	case errors.Is(err, store.ErrDuplicate):
		hubhttp.RespondError(c, http.StatusConflict, "duplicate", "Another account uses this agent_id / agent_id 已被其他账号使用")
	case errors.Is(err, engine.ErrInvalidSettings):
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_settings", strings.ReplaceAll(err.Error(), "\n", ": "))
	case errors.Is(err, context.Canceled):
		c.Status(statusClientClosed)
	case errors.Is(err, context.DeadlineExceeded):
		hubhttp.WriteHubError(c, &hubcore.HubError{HTTPStatus: http.StatusServiceUnavailable, Type: hubcore.TypeUpstream,
			Code: hubcore.CodeUpstreamUnavailable, Message: "xAI did not answer in time / xAI 响应超时"})
	default:
		s.log.ErrorContext(c.Request.Context(), "grok-hub: internal error", "path", c.Request.URL.Path, "error", err.Error())
		hubhttp.RespondError(c, http.StatusInternalServerError, "internal_error", "Internal server error / 服务内部错误")
	}
}

// readBody reads a request body of at most limit bytes and answers the request when that fails.
func readBody(c *gin.Context, limit int64) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
	if err == nil {
		return body, true
	}
	hub := &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeInvalidRequest,
		Message: "The request body cannot be read / 读取请求体失败"}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		hub.HTTPStatus, hub.Message = http.StatusRequestEntityTooLarge, "The request body is too large / 请求体超出大小上限"
	}
	hubhttp.WriteHubError(c, hub)
	return nil, false
}

// bindJSON decodes a management request. An empty body leaves dst as it is.
func bindJSON(c *gin.Context, dst any) bool {
	body, ok := readBody(c, maxControlBody)
	if !ok {
		return false
	}
	if body = bytes.TrimSpace(body); len(body) == 0 {
		return true
	}
	if err := json.Unmarshal(body, dst); err != nil {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Invalid JSON body or field type / JSON 格式或字段类型错误")
		return false
	}
	return true
}

func idParam(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_id", "Invalid ID / ID 无效")
		return 0, false
	}
	return id, true
}
