package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// MaxControlBody bounds the body of a management request.
const MaxControlBody = 1 << 20

const controlReadTimeout = 30 * time.Second

// ReadBody reads the body of a data-plane call, at most limit bytes, and answers the request when that fails.
func ReadBody(c *gin.Context, limit int64) ([]byte, bool) {
	return readBody(c, limit, hubcore.HubError{HTTPStatus: http.StatusBadRequest, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeInvalidRequest})
}

// ReadControlBody is ReadBody for a management request.
func ReadControlBody(c *gin.Context) ([]byte, bool) {
	rc := http.NewResponseController(c.Writer)
	_ = rc.SetReadDeadline(time.Now().Add(controlReadTimeout))
	defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	return readBody(c, MaxControlBody, hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: "invalid_json"})
}

func readBody(c *gin.Context, limit int64, failure hubcore.HubError) ([]byte, bool) {
	if c.Request.Body == nil {
		return nil, true
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
	if err == nil {
		return body, true
	}
	if errors.Is(err, ErrBodyBudget) {
		WriteHubError(c, BodyBudgetError())
		return nil, false
	}
	failure.Message = "Failed to read request body / 读取请求体失败"
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		failure.HTTPStatus, failure.Code = http.StatusRequestEntityTooLarge, "payload_too_large"
		failure.Message = "Request body exceeds maximum size / 请求体超出大小上限"
	}
	WriteHubError(c, &failure)
	return nil, false
}

// BindJSON decodes a management request into dst and answers the request when that fails. An empty body leaves dst as
// it is.
func BindJSON(c *gin.Context, dst any) bool { return bindJSON(c, dst, false) }

// BindRequiredJSON is BindJSON that refuses an empty body.
func BindRequiredJSON(c *gin.Context, dst any) bool { return bindJSON(c, dst, true) }

func bindJSON(c *gin.Context, dst any, required bool) bool {
	body, ok := ReadControlBody(c)
	if !ok {
		return false
	}
	body = bytes.TrimSpace(body)
	switch {
	case len(body) == 0 && !required:
		return true
	case len(body) == 0:
		RespondError(c, http.StatusBadRequest, "invalid_json", "Request body is required / 请求体不能为空")
		return false
	case json.Unmarshal(body, dst) != nil:
		RespondError(c, http.StatusBadRequest, "invalid_json", "Invalid JSON body or field type / JSON 格式或字段类型错误")
		return false
	}
	return true
}

// IDParam returns the path parameter id, a positive number, and answers the request when it is none.
func IDParam(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(c.Param("id")), 10, 64)
	if err != nil || id <= 0 {
		RespondError(c, http.StatusBadRequest, "invalid_id", "Invalid ID / ID 无效")
		return 0, false
	}
	return id, true
}

// PositiveQuery returns a query parameter that is a positive number, else fallback.
func PositiveQuery(c *gin.Context, name string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(c.Query(name)))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}
