package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/coder/websocket"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// An upstream WebSocket connection may end before its client's (Responses
// WebSocket: the upstream's 60-minute connection limit, CONTRACTS §142). The
// session then forgets it and keeps the client connection: the next turn
// opens a new upstream connection the way the first did (connect: scheduling,
// sticky binding, handshake). The core never sends a turn again on the
// client's behalf; whatever the upstream said about the turn (its error
// event) has been relayed like any other message.

// dropUpstream closes the session's upstream connection, if any, and forgets
// it; the next turn connects again. Its reader and pinger stop with it (a
// message the reader still held is dropped with the connection).
func (s *wsSession) dropUpstream() {
	if s.up != nil {
		_ = s.up.CloseNow()
	}
	if s.upStop != nil {
		s.upStop()
	}
	s.up, s.upIn, s.upEnded, s.upStop = nil, nil, nil, nil
}

// upstreamLost handles the end of the upstream connection: a turn still in
// progress fails as an upstream failure and the client is told so in an
// error event; the client connection stays open for the next turn.
func (s *wsSession) upstreamLost(ctx context.Context, turn *wsTurn, err error) {
	s.dropUpstream()
	if turn == nil {
		return
	}
	s.finish(ctx, turn, wsOutcome{status: http.StatusBadGateway, errType: errTypeUpstream,
		msg: "upstream connection closed: " + truncateUTF8(err.Error(), 300)})
	s.sendError(ctx, &gwError{Status: http.StatusBadGateway, Code: codeUpstreamError,
		Message: "upstream connection closed; send the request again"})
}

// watchUpstream starts reading the session's new upstream connection up into
// s.upIn and pinging it. upEnded is set as soon as a read fails, before the
// session loop hears of it, so that a turn starting in between connects
// again instead of writing to a connection that has ended.
func (s *wsSession) watchUpstream(ctx context.Context, up *websocket.Conn) {
	ended := &atomic.Bool{}
	ctx, s.upStop = context.WithCancel(ctx)
	s.upIn, s.upEnded = make(chan wsMessage, 1), ended
	go s.read(ctx, up, s.upIn, func() { ended.Store(true) })
	go s.heartbeat(ctx, up, nil)
}

// upstreamOpen reports whether the session has an upstream connection a
// turn can go out on; one that has ended is dropped first.
func (s *wsSession) upstreamOpen() bool {
	if s.up != nil && s.upEnded.Load() {
		s.dropUpstream()
	}
	return s.up != nil
}

// nativeRouteGone reports whether a native session whose upstream connection
// has ended can no longer connect natively: its account type stopped serving
// the endpoint as it is (the plugin's native WebSocket switched off, its
// transport bridge restarting; core.ServesNatively, CONTRACTS §157.5). The
// session then ends with wsCloseRestart before the turn starts: the client's
// next session is routed by the present judgement (the HTTP bridge, say),
// where connecting again here would find no account to dial.
func (s *wsSession) nativeRouteGone() bool {
	return s.mode == wsNative && s.rt != nil && !s.upstreamOpen() && !core.ServesNatively(s.rt.binding, s.base.ep)
}

// localTransportFailure fails over an attempt (an HTTP request or a
// WebSocket handshake) the account type's transport bridge refused locally
// (core.ErrUpstreamTransportLocal: the helper's connection limits or shared
// state, the bridge not serving the upgrade now):
// nothing reached the upstream and the account is not to blame, so the
// plugin is not asked, no account is cooled down and, under a failure
// policy, no account rule runs (pluginUnavailable, planAvailabilityFailure).
func localTransportFailure(ctx context.Context, cl *call, accountID int64, err error) attemptResult {
	slog.WarnContext(ctx, "gateway: upstream request refused by the transport bridge", "request_id", cl.rid, "account", accountID, "err", err)
	e := pluginUnavailable(core.ErrPluginUnavailable.WithCause(err))
	e.LocalFailure, e.LocalTransport = true, true
	cl.rec.ErrorMessage = truncateUTF8(err.Error(), 1000)
	return attemptResult{kind: attemptFailover, err: e}
}
