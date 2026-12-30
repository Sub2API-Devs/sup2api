package httpapi

import (
	"context"
	"net/http"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

// pumpClientToUpstreamWS shapes the client's frames and sends them upstream. Each frame holds its size in the
// in-flight body budget until it is sent.
func (s *Server) pumpClientToUpstreamWS(
	pumpCtx context.Context,
	downConn *websocket.Conn,
	sess *engine.UpstreamWSSession,
	acc engine.AccountRuntimeInfo,
	meta engine.RelayMeta,
	turnHeaders map[string]string,
	preInitialized bool,
) {
	turn1Pending := preInitialized && sess.HandshakeLineage != nil && !sess.HandshakeLineage.IsPrewarm
	hold := hubhttp.HoldBody(pumpCtx)
	defer hold.Release()
	for {
		hold.Release()
		typ, msg, err := downConn.Read(pumpCtx)
		if err != nil {
			_ = sess.Close(sanitizeWSCloseCode(websocket.CloseStatus(err)), "")
			return
		}
		if typ != websocket.MessageText {
			_ = downConn.Close(websocket.StatusUnsupportedData, "binary frames not supported")
			_ = sess.Close(websocket.StatusNormalClosure, "")
			return
		}
		toSend, consumedTurn1, shapeErr := s.holdAndShapeClientWSFrame(pumpCtx, hold, acc, meta, turnHeaders, msg, sess.HandshakeLineage, turn1Pending)
		if consumedTurn1 {
			turn1Pending = false
		}
		if rejected, writeErr := rejectWSTurn(pumpCtx, downConn, shapeErr); rejected {
			if writeErr != nil {
				_ = sess.Close(websocket.StatusNormalClosure, "")
				return
			}
			if consumedTurn1 {
				// The handshake was made for the refused turn: what follows is a
				// new turn, maybe of another conversation.
				delete(turnHeaders, "x-codex-turn-state")
				sess.DiscardHandshakeTurn(pumpCtx)
			}
			continue
		}
		if shapeErr != nil {
			_ = writeWSErrorAndClose(pumpCtx, downConn, http.StatusBadRequest, "invalid_frame", hubhttp.EnsureBilingual(clientErrorText(shapeErr), "WebSocket 消息帧格式无效"))
			_ = sess.Close(websocket.StatusNormalClosure, "")
			return
		}
		if wErr := sess.WriteTextFrame(pumpCtx, toSend); wErr != nil {
			_ = downConn.Close(upstreamErrToDownstreamCloseCode(wErr, pumpCtx), "")
			return
		}
	}
}

// holdAndShapeClientWSFrame is maybeShapeClientWSFrame for a frame the in-flight
// body budget has room for. An interrupt passes without: it ends a turn.
func (s *Server) holdAndShapeClientWSFrame(
	ctx context.Context,
	hold *hubhttp.BodyHold,
	acc engine.AccountRuntimeInfo,
	meta engine.RelayMeta,
	turnHeaders map[string]string,
	msg []byte,
	handshake *engine.WSHandshakeLineage,
	turn1Pending bool,
) ([]byte, bool, error) {
	if err := hold.Take(len(msg)); err != nil && !isWSInterruptFrame(msg) {
		return nil, turn1Pending && gjson.GetBytes(msg, "generate").Type != gjson.False, err
	}
	return s.maybeShapeClientWSFrame(ctx, acc, meta, turnHeaders, msg, handshake, turn1Pending)
}
