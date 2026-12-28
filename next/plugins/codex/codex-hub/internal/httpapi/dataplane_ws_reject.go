package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
)

func asRequestParamError(err error) (*engine.RequestParamError, bool) {
	var paramErr *engine.RequestParamError
	return paramErr, errors.As(err, &paramErr)
}

// rejectWSTurn answers a turn refused for one of its parameters with a status 400
// error event and leaves the connection open: nothing of the turn was sent or
// reserved, so the next response.create can run. False for any other error.
func rejectWSTurn(ctx context.Context, conn *websocket.Conn, err error) bool {
	paramErr, ok := asRequestParamError(err)
	if !ok {
		return false
	}
	frame, _ := json.Marshal(map[string]any{
		"type":   "error",
		"status": http.StatusBadRequest,
		"error": map[string]any{
			"type":    "invalid_request_error",
			"code":    paramErr.Code,
			"message": paramErr.Message,
			"param":   paramErr.Param,
		},
	})
	writeCtx, cancel := context.WithTimeout(ctx, wsDownstreamWriteTimeout)
	defer cancel()
	// A failed write closes the connection; the next read reports it.
	_ = conn.Write(writeCtx, websocket.MessageText, frame)
	return true
}

// openDirectClientWS reads the client's first turn and opens the upstream with
// it. Turns refused for a parameter are answered one by one until a turn can
// run. False means the connection has been closed.
func (s *Server) openDirectClientWS(
	ctx context.Context,
	downConn *websocket.Conn,
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	meta engine.RelayMeta,
	cleanHeaders map[string]string,
	isProbe bool,
) (sess *engine.UpstreamWSSession, refusal *engine.UpstreamHTTPResult, firstFrame []byte, ok bool) {
	rejected := false
	for {
		frame, readOK := s.readDirectClientWSFrame(ctx, downConn, p)
		if !readOK {
			return nil, nil, nil, false
		}
		if rejected && isWSInterruptFrame(frame) {
			continue // the turn it would interrupt never started
		}
		cleanFrame, frameErr := validateInitialClientWSFrame(frame)
		if frameErr != nil {
			s.touchPrincipalKey(p)
			_ = writeWSErrorAndClose(ctx, downConn, http.StatusBadRequest, "invalid_frame", ensureBilingual(frameErr.Error(), "WebSocket 消息帧格式无效"))
			return nil, nil, nil, false
		}
		sess, refusal, err := s.eng.OpenResponsesWS(ctx, acc, meta, cleanHeaders, cleanFrame)
		if err == nil {
			return sess, refusal, frame, true
		}
		if !rejectWSTurn(ctx, downConn, err) {
			s.handleDirectWSDialFailure(ctx, downConn, p, acc, err, isProbe)
			return nil, nil, nil, false
		}
		s.touchPrincipalKey(p)
		// The handshake's model header described the refused turn only.
		rejected, meta.UpstreamModel = true, ""
	}
}

func (s *Server) readDirectClientWSFrame(ctx context.Context, downConn *websocket.Conn, p *authz.Principal) ([]byte, bool) {
	readCtx, cancel := context.WithTimeout(ctx, s.wsFirstFrameTimeout)
	defer cancel()
	msgType, frame, err := downConn.Read(readCtx)
	if err != nil {
		_ = downConn.Close(sanitizeWSCloseCode(websocket.CloseStatus(err)), "")
		return nil, false
	}
	if msgType != websocket.MessageText {
		s.touchPrincipalKey(p)
		_ = downConn.Close(websocket.StatusUnsupportedData, "binary frames not supported")
		return nil, false
	}
	return frame, true
}

func isWSInterruptFrame(frame []byte) bool {
	switch strings.TrimSpace(gjson.GetBytes(frame, "type").Str) {
	case "response.interrupt", "response.cancel":
		return true
	default:
		return false
	}
}
