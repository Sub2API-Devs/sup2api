package httpapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
)

const wsDownstreamWriteTimeout = 30 * time.Second

type wsInterruptFrame struct {
	Type       string `json:"type"`
	ResponseID string `json:"response_id"`
	Mode       string `json:"mode"`
}

func validateInitialClientWSFrame(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !gjson.ValidBytes(trimmed) {
		return nil, errors.New("WebSocket frame must be a valid JSON object")
	}
	root := gjson.ParseBytes(trimmed)
	if !root.IsObject() {
		return nil, errors.New("WebSocket frame must be a valid JSON object")
	}
	tField := root.Get("type")
	if tField.Type != gjson.String {
		return nil, errors.New("WebSocket frame is missing string \"type\" field")
	}
	evType := strings.TrimSpace(tField.Str)
	if evType != "response.create" {
		return nil, fmt.Errorf("initial WebSocket frame type must be \"response.create\", got %q", evType)
	}
	return trimmed, nil
}

func cloneWithTurnStateHeader(cleanHeaders map[string]string, turnState string) map[string]string {
	var turnHeaders map[string]string
	if len(cleanHeaders) > 0 {
		turnHeaders = make(map[string]string, len(cleanHeaders)+1)
		for k, v := range cleanHeaders {
			if !strings.EqualFold(strings.TrimSpace(k), "x-codex-turn-state") {
				turnHeaders[k] = v
			}
		}
	}
	if turnState == "" {
		return turnHeaders
	}
	if turnHeaders == nil {
		turnHeaders = make(map[string]string, 1)
	}
	turnHeaders["x-codex-turn-state"] = turnState
	return turnHeaders
}

func (s *Server) maybeShapeClientWSFrame(
	ctx context.Context,
	acc engine.AccountRuntimeInfo,
	meta engine.RelayMeta,
	turnHeaders map[string]string,
	msg []byte,
	handshake *engine.WSHandshakeLineage,
	turn1Pending bool,
) ([]byte, bool, error) {
	trimmed := bytes.TrimSpace(msg)
	if len(trimmed) == 0 || !gjson.ValidBytes(trimmed) {
		return nil, false, errors.New("WebSocket frame must be a valid JSON object")
	}
	root := gjson.ParseBytes(trimmed)
	if !root.IsObject() {
		return nil, false, errors.New("WebSocket frame must be a valid JSON object")
	}
	tField := root.Get("type")
	if tField.Type != gjson.String {
		return nil, false, errors.New("WebSocket frame is missing string \"type\" field")
	}
	switch evType := strings.TrimSpace(tField.Str); evType {
	case "response.create":
		isPrewarmFrame := root.Get("generate").Type == gjson.False
		matchTurn1 := turn1Pending && !isPrewarmFrame
		startsNewTurn := !turn1Pending && !isPrewarmFrame && !isWSToolContinuationFrame(root)
		frameHeaders := turnHeaders
		if startsNewTurn {
			frameHeaders = cloneWithTurnStateHeader(turnHeaders, "")
		}
		frameMeta := meta
		if !matchTurn1 && !turn1Pending {
			frameMeta.UpstreamModel = ""
		}
		shaped, err := s.eng.ShapeWSTurnFrameWithLineage(ctx, acc, frameMeta, frameHeaders, trimmed, handshake, matchTurn1)
		if err == nil && startsNewTurn {
			// Only a turn that runs ends the previous one's turn state.
			delete(turnHeaders, "x-codex-turn-state")
		}
		return shaped, matchTurn1, err
	case "response.interrupt", "response.cancel":
		respID := strings.TrimSpace(root.Get("response_id").Str)
		mode := strings.TrimSpace(root.Get("mode").Str)
		clean, err := json.Marshal(wsInterruptFrame{
			Type:       "response.interrupt",
			ResponseID: respID,
			Mode:       cmp.Or(mode, "discard_partial_items"),
		})
		return clean, false, err
	default:
		return nil, false, fmt.Errorf("unsupported WebSocket frame type %q", evType)
	}
}

func copySafeWSHandshakeHeaders(dst, src http.Header) {
	for k, vals := range src {
		if !isSafeWSHandshakeHeader(k) {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func isSafeWSHandshakeHeader(k string) bool {
	lower := strings.ToLower(strings.TrimSpace(k))
	return strings.HasPrefix(lower, "x-codex-") || strings.HasPrefix(lower, "openai-") || lower == "x-request-id"
}

func isWSToolContinuationFrame(root gjson.Result) bool {
	input := root.Get("input")
	if !input.IsArray() {
		return false
	}
	items := input.Array()
	for i := len(items) - 1; i >= 0; i-- {
		typ := strings.ToLower(strings.TrimSpace(items[i].Get("type").Str))
		role := strings.ToLower(strings.TrimSpace(items[i].Get("role").Str))
		if isWSTurnMetadataItem(typ, role) {
			continue
		}
		return isWSToolContinuationItemType(typ)
	}
	return false
}

func isWSTurnMetadataItem(typ, role string) bool {
	if typ == "additional_tools" || typ == "configuration_update" {
		return true
	}
	return (typ == "" || typ == "message") && (role == "developer" || role == "system")
}

func isWSToolContinuationItemType(typ string) bool {
	switch typ {
	case "function_call_output", "custom_tool_call_output", "mcp_approval_response",
		"mcp_tool_call_output", "local_shell_call_output", "tool_search_output",
		"computer_call_output", "compaction", "compaction_summary":
		return true
	default:
		return false
	}
}

func upstreamErrToDownstreamCloseCode(err error, pumpCtx context.Context) websocket.StatusCode {
	code := websocket.CloseStatus(err)
	if code == -1 && pumpCtx.Err() == nil {
		return websocket.StatusInternalError
	}
	return sanitizeWSCloseCode(code)
}

func sanitizeWSCloseCode(code websocket.StatusCode) websocket.StatusCode {
	if code < 1000 || code >= 5000 {
		return websocket.StatusNormalClosure
	}
	if code >= 1015 && code < 3000 {
		return websocket.StatusNormalClosure
	}
	switch code {
	case websocket.StatusNoStatusRcvd, websocket.StatusAbnormalClosure, 1004, websocket.StatusTLSHandshake:
		return websocket.StatusNormalClosure
	default:
		return code
	}
}

func writeWSErrorAndClose(ctx context.Context, conn *websocket.Conn, httpStatus int, code, message string) error {
	return writeWSErrorWithTypeAndClose(ctx, conn, httpStatus, "upstream_error", code, message)
}

func writeWSErrorWithTypeAndClose(ctx context.Context, conn *websocket.Conn, httpStatus int, errType, code, message string) error {
	return writeWSErrorShieldedAndClose(ctx, conn, httpStatus, errType, code, message, false)
}

type wsErrorEvent struct {
	status    int
	errType   string
	code      string
	message   string
	param     string // omitted when empty
	shield429 bool
}

// writeWSErrorEvent sends an error event and leaves the connection open. A failed
// write closes the connection; the next read reports it.
func writeWSErrorEvent(ctx context.Context, conn *websocket.Conn, ev wsErrorEvent) {
	errObj := map[string]any{
		"type":    ev.errType,
		"code":    ev.code,
		"message": ev.message,
	}
	if ev.param != "" {
		errObj["param"] = ev.param
	}
	doc := map[string]any{
		"type":   "error",
		"status": ev.status,
		"error":  errObj,
	}
	if ev.shield429 {
		doc[wsRateLimitShieldField] = engine.RateLimitShieldAutoReset
		errObj[wsRateLimitShieldField] = engine.RateLimitShieldAutoReset
	}
	frame, _ := json.Marshal(doc)
	writeCtx, cancel := context.WithTimeout(ctx, wsDownstreamWriteTimeout)
	defer cancel()
	_ = conn.Write(writeCtx, websocket.MessageText, frame)
}

func writeWSErrorShieldedAndClose(ctx context.Context, conn *websocket.Conn, httpStatus int, errType, code, message string, shield429 bool) error {
	writeWSErrorEvent(ctx, conn, wsErrorEvent{status: httpStatus, errType: errType, code: code, message: message, shield429: shield429})
	return conn.Close(websocket.StatusPolicyViolation, "")
}

func extractWSHttpRefusalMessage(status int, body []byte) string {
	if len(body) > 0 && gjson.ValidBytes(body) {
		for _, p := range []string{"error.message", "detail", "message"} {
			if msg := strings.TrimSpace(gjson.GetBytes(body, p).Str); msg != "" {
				return msg
			}
		}
	}
	return fmt.Sprintf("upstream rejected WebSocket handshake with HTTP %d", status)
}
