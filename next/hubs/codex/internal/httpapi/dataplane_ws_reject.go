package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

func asRequestParamError(err error) (*engine.RequestParamError, bool) {
	var paramErr *engine.RequestParamError
	return paramErr, errors.As(err, &paramErr)
}

// rejectWSTurn answers a turn refused for one of its parameters (status 400) or
// for want of in-flight body budget (503) with an error event and leaves the
// connection open: nothing of the turn was sent or reserved, so the next
// response.create can run. False for any other error, nil included; writeErr
// means the client is gone.
func rejectWSTurn(ctx context.Context, conn *websocket.Conn, err error) (rejected bool, writeErr error) {
	if errors.Is(err, hubhttp.ErrBodyBudget) {
		e := hubhttp.BodyBudgetError()
		return true, writeWSErrorEvent(ctx, conn, wsErrorEvent{status: e.HTTPStatus, errType: e.Type, code: e.Code, message: e.Message})
	}
	paramErr, ok := asRequestParamError(err)
	if !ok {
		return false, nil
	}
	return true, writeWSErrorEvent(ctx, conn, wsErrorEvent{
		status:  http.StatusBadRequest,
		errType: "invalid_request_error",
		code:    paramErr.Code,
		message: paramErr.Message,
		param:   paramErr.Param,
	})
}

// wsRefusedTurnsWaitFactor bounds, in first-frame timeouts, how long a connection
// may go on without a turn that can run: it holds one of the account's slots.
const wsRefusedTurnsWaitFactor = 4

// openDirectClientWS reads the client's first turn and opens the upstream with
// it; hold is the turn's share of the in-flight body budget. Refused turns are
// answered one by one until a turn can run, each giving the client the
// first-frame timeout again within a fixed total. False means the connection has
// been closed.
func (s *Server) openDirectClientWS(
	ctx context.Context,
	downConn *websocket.Conn,
	hold *hubhttp.BodyHold,
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	meta engine.RelayMeta,
	cleanHeaders map[string]string,
	isProbe bool,
) (sess *engine.UpstreamWSSession, refusal *engine.UpstreamHTTPResult, firstFrame []byte, ok bool) {
	start := time.Now()
	deadline, last := start.Add(s.wsFirstFrameTimeout), start.Add(wsRefusedTurnsWaitFactor*s.wsFirstFrameTimeout)
	touchKey := sync.OnceFunc(func() { s.touchPrincipalKey(p) }) // a database write: not per refused turn
	rejected := false
	for {
		frame, gotFrame, readOK := readDirectClientWSFrame(ctx, downConn, deadline)
		if !readOK {
			if gotFrame {
				touchKey()
			}
			return nil, nil, nil, false
		}
		if rejected && isWSInterruptFrame(frame) {
			continue // the turn it would interrupt never started
		}
		cleanFrame, frameErr := validateInitialClientWSFrame(frame)
		if frameErr != nil {
			touchKey()
			_ = writeWSErrorAndClose(ctx, downConn, http.StatusBadRequest, "invalid_frame", hubhttp.EnsureBilingual(frameErr.Error(), "WebSocket 消息帧格式无效"))
			return nil, nil, nil, false
		}
		err := hold.Take(len(frame))
		if err == nil {
			sess, refusal, err = s.eng.OpenResponsesWS(ctx, acc, meta, cleanHeaders, cleanFrame)
		}
		if err == nil {
			return sess, refusal, frame, true
		}
		isRefusal, writeErr := rejectWSTurn(ctx, downConn, err)
		if !isRefusal {
			s.handleDirectWSDialFailure(ctx, downConn, p, touchKey, acc, err, isProbe)
			return nil, nil, nil, false
		}
		hold.Release()
		touchKey()
		if writeErr != nil {
			return nil, nil, nil, false
		}
		rejected = true
		if gjson.GetBytes(cleanFrame, "generate").Type != gjson.False {
			// The handshake's model header described the refused turn only; a
			// refused prewarm leaves it to the turn.
			meta.UpstreamModel = ""
		}
		if deadline = time.Now().Add(s.wsFirstFrameTimeout); deadline.After(last) {
			deadline = last
		}
	}
}

// readDirectClientWSFrame reads one text frame. At the deadline it closes the
// connection with a close code, which a canceled read context would not send.
func readDirectClientWSFrame(ctx context.Context, downConn *websocket.Conn, deadline time.Time) (frame []byte, got, ok bool) {
	timer := time.AfterFunc(time.Until(deadline), func() {
		_ = downConn.Close(websocket.StatusTryAgainLater, "no turn started in time; reconnect")
	})
	msgType, frame, err := downConn.Read(ctx)
	expired := !timer.Stop()
	if err != nil || expired {
		_ = downConn.Close(sanitizeWSCloseCode(websocket.CloseStatus(err)), "")
		return nil, false, false
	}
	if msgType != websocket.MessageText {
		_ = downConn.Close(websocket.StatusUnsupportedData, "binary frames not supported")
		return nil, true, false
	}
	return frame, true, true
}

func isWSInterruptFrame(frame []byte) bool {
	if !gjson.ValidBytes(frame) {
		return false
	}
	switch strings.TrimSpace(gjson.GetBytes(frame, "type").Str) {
	case "response.interrupt", "response.cancel":
		return true
	default:
		return false
	}
}
