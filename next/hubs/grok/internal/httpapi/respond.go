package httpapi

import (
	"context"
	"errors"
	"net/http"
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
