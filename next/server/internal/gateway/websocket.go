package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// WebSocket endpoints (manifest kind "websocket", CONTRACTS §35,
// docs/OPENAI-RESPONSES-WEBSOCKET.md). The client upgrades once; every
// message carrying a model at request.modelPath is a turn, served on the
// upstream WebSocket and account the first turn chose (a turn after that
// connection ended opens a new one, websocket_reconnect.go), metered with the
// usage.sse rules (matched by the message "type") and recorded and billed on
// its own, exactly like a streaming HTTP request.
//
// Every turn's message, after the hooks, the model mappings and the
// overrides as on HTTP, goes through the account type's Execute (CONTRACTS
// §83.6, design §4.8): the plugin relays the turn's final message without
// waiting. The first turn's relay also opens the upstream connection (its
// URL and handshake headers); a later turn's only gives its message, sent
// as it is on the open connection.

// wsLimits are the session limits. They are fields only so tests can
// shorten them. A session has no idle timeout: it stays open, on its account
// and upstream connection, until the client disconnects (or the node drains
// or a ping to the client goes unanswered; an upstream connection ending only
// ends that connection); keepalive pings on both connections keep proxies
// from dropping it and find dead peers.
type wsLimits struct {
	ping        time.Duration // keepalive ping interval on both connections; 0 = none
	pingTimeout time.Duration // a ping unanswered this long closes that connection
	slotWait    time.Duration // later turns wait this long for the account
	auth        time.Duration // re-authenticating the key before a turn
	drainGrace  time.Duration // a turn in progress when draining starts
	drainPoll   time.Duration
	// held, for tests, is called when the session holds a message for the
	// turn after a bridged one (see run), with the session's present.
	held func(present context.Context)
}

func defaultWSLimits() wsLimits {
	return wsLimits{ping: 30 * time.Second, pingTimeout: 30 * time.Second, slotWait: 10 * time.Second, auth: 10 * time.Second,
		drainGrace: 30 * time.Second,
		drainPoll:  500 * time.Millisecond}
}

// Close codes of the client connection.
const (
	wsCloseRestart = websocket.StatusCode(1012) // Service Restart: reconnect
)

// terminalEvents end a turn.
var terminalEvents = map[string]bool{
	"response.completed": true, "response.incomplete": true, "response.failed": true, "error": true,
}

// serveWebSocket authenticates, upgrades and runs one session. Failures
// before the upgrade are ordinary HTTP errors in the endpoint's format.
func (g *Gateway) serveWebSocket(ctx context.Context, cl *call) {
	if !strings.EqualFold(cl.c.GetHeader("Upgrade"), "websocket") {
		writeError(cl.c, cl.format, &gwError{Status: http.StatusUpgradeRequired, Code: core.ErrInvalidArgument.Code,
			Message: "this endpoint requires a WebSocket upgrade"})
		return
	}
	key := cl.apiKey()
	if key == "" {
		writeError(cl.c, cl.format, fromCore(core.ErrUnauthenticated.WithMessage("missing api key"), ""))
		return
	}
	ip := cl.c.ClientIP()
	p, err := g.d.Auth.Authenticate(core.WithClientIP(ctx, ip), key)
	if err != nil {
		writeError(cl.c, cl.format, fromCore(core.AsError(err), ""))
		return
	}
	cl.principal = p
	if g.draining() {
		writeError(cl.c, cl.format, fromCore(core.ErrUnavailable.WithMessage("node is draining"), ""))
		return
	}
	// The open sessions of a key are counted cluster-wide, without a limit.
	ctx, release, _, err := core.AcquireSlot(ctx, g.d.Slots, "ws", p.KeyID, 0, cl.rid)
	if err != nil {
		writeError(cl.c, cl.format, fromCore(core.ErrUnavailable.WithCause(err), ""))
		return
	}
	defer release()
	activity := &inboundActivity{}
	conn, err := websocket.Accept(hijackActivityWriter{ResponseWriter: cl.c.Writer, activity: activity}, cl.c.Request, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		slog.InfoContext(ctx, "gateway: websocket upgrade failed", "request_id", cl.rid, "err", err)
		return
	}
	conn.SetReadLimit(cl.bodyLimit())
	s := &wsSession{g: g, base: cl, client: conn, activity: activity, id: cl.rid, key: key, ip: ip}
	s.run(ctx)
}

func (g *Gateway) draining() bool { return g.d.Draining != nil && g.d.Draining() }

// wsSession is one client connection.
type wsSession struct {
	g      *Gateway
	base   *call // the upgrade request: endpoint, headers; its principal is refreshed every turn
	client *websocket.Conn
	// activity is when the client last sent anything (heartbeat).
	activity *inboundActivity
	// present ends when the client is gone. What a turn only waits for on
	// the client's behalf (the upstream handshake) ends with it; recording
	// the turn goes on under the session's context.
	present context.Context
	id      string
	// key and ip are the upgrade request's API key and client address; every
	// turn authenticates with them again (refresh).
	key, ip string

	// The upstream connection and the account the first turn chose; every
	// later turn of the session uses them. pacct is the account as the
	// plugin was handed it when the connection opened: its proxy is the one
	// the connection goes through, so every later turn is handed it too
	// (CONTRACTS §124).
	up              *websocket.Conn
	ref             *core.AccountRef
	acc             *core.Account
	rt              *typeRoute
	pacct           *pluginv1.Account
	routes          map[core.AccountTypeKey]*typeRoute
	session         string
	upIn            chan wsMessage
	upEnded         *atomic.Bool       // set as soon as reading up fails
	upStop          context.CancelFunc // stops up's reader and pinger (dropUpstream)
	quotaGeneration int64
	// opening is the first turn's message as the plugin relayed it with the
	// handshake; that turn sends it, later turns ask the plugin again.
	opening []byte
	// owner is the account the session first opened its upstream on: the
	// upgrade request's account-bound headers stay its, even when a later
	// turn reconnects on another (attemptHeaders, CONTRACTS §141.4).
	owner int64
	// mode is how the session serves its turns, decided by the first; a
	// bridged session's turns go over HTTP (websocket_bridge.go).
	mode   wsMode
	bridge wsBridge
	// bridging is the bridged turn in progress (websocket_bridge.go), nil
	// when none: it runs on a goroutine of its own, so the session loop goes
	// on reading the client, answering its pings and watching the drain.
	bridging *bridgeRun
}

type wsMessage struct {
	typ  websocket.MessageType
	data []byte
	err  error
}

// wsTurn is one response in progress.
type wsTurn struct {
	cl      *call
	usage   *usageAcc
	lease   context.Context // the account slot lease
	release func()          // the slots of the account and of the caller
}

func (s *wsSession) run(ctx context.Context) {
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	present, left := context.WithCancel(sctx)
	defer left()
	s.present = present
	in := make(chan wsMessage, 1)
	go s.read(sctx, s.client, in, left)
	go s.heartbeat(sctx, s.client, s.activity)
	defer func() {
		if s.up != nil {
			_ = s.up.CloseNow()
		}
		_ = s.client.CloseNow()
	}()

	var turn *wsTurn
	defer func() {
		if turn != nil {
			turn.release()
		}
	}()
	// A bridged turn still running when the session ends is cut (its
	// client is gone or the node drained) and waited for, so it is
	// recorded before the session's connection closes.
	defer s.stopBridging()
	poll := time.NewTicker(s.g.ws.drainPoll)
	defer poll.Stop()
	var drainDeadline time.Time
	// upstreamIdle bounds the silence of a turn in progress, as a stream's idle
	// timeout does on HTTP, so a stuck turn cannot hold its slots forever.
	upstreamIdle := time.NewTimer(time.Hour)
	upstreamIdle.Stop()
	defer upstreamIdle.Stop()
	end := func(code websocket.StatusCode, reason string) {
		_ = s.client.Close(code, reason)
	}
	// held is a message that came once a bridged turn had answered and
	// before it was recorded; it starts its turn when the run is done, and
	// no other message is read meanwhile.
	var held *wsMessage
	// startTurn starts the turn of a message from the client, or refuses
	// it; false ends the session.
	startTurn := func(m wsMessage) bool {
		if turn != nil || s.bridging != nil {
			s.sendError(sctx, &gwError{Status: http.StatusConflict, Code: "response_in_progress", Type: "invalid_request_error",
				Message: "a response is already in progress on this connection; wait for it to finish"})
			return true
		}
		if s.g.draining() {
			end(wsCloseRestart, "node is draining; reconnect")
			return false
		}
		if s.nativeRouteGone() {
			end(wsCloseRestart, "native websocket no longer served; reconnect")
			return false
		}
		// The message is checked first: one that cannot start a turn
		// costs no key lookup.
		e, code := wsMessageError(m.data), websocket.StatusCode(0)
		if e == nil {
			e, code = s.refresh(sctx)
		}
		if e != nil {
			s.sendError(sctx, e)
			if code == 0 {
				return true
			}
			end(code, truncateUTF8(e.Message, 120))
			return false
		}
		if turn = s.begin(sctx, m); turn != nil {
			upstreamIdle.Reset(turn.cl.streamIdle())
		}
		return true
	}
	for {
		inCh := in
		if held != nil {
			inCh = nil
		}
		var upIn chan wsMessage
		var lease, bridged <-chan struct{}
		if s.bridging != nil {
			bridged = s.bridging.done
		}
		if turn != nil {
			upIn = s.upIn
			lease = turn.lease.Done()
		} else if s.up != nil {
			upIn = s.upIn
		}
		select {
		case m := <-inCh:
			if m.err != nil {
				if turn != nil {
					s.finish(sctx, turn, wsOutcome{status: statusClientClosed, errType: errTypeClientCanceled, msg: "client canceled"})
				}
				return
			}
			if turn == nil && s.bridging != nil && s.bridging.answered.Load() {
				// The client has the bridged turn's last event and goes on
				// at once; the turn is still being recorded. The message
				// waits for it (held), as it would on a native turn.
				held = &m
				if s.g.ws.held != nil {
					s.g.ws.held(s.present)
				}
				continue
			}
			if s.control(sctx, m) {
				continue
			}
			if !startTurn(m) {
				return
			}
		case m := <-upIn:
			if m.err != nil {
				s.upstreamLost(sctx, turn, m.err)
				turn = nil
				upstreamIdle.Stop()
				continue
			}
			s.g.observeQuotaEvent(s.rt, s.acc.ID, m.data)
			if err := s.write(sctx, m.typ, m.data); err != nil {
				if turn != nil {
					s.finish(sctx, turn, wsOutcome{status: statusClientClosed, errType: errTypeClientCanceled, msg: "client canceled"})
				}
				return
			}
			if turn == nil {
				continue
			}
			upstreamIdle.Reset(turn.cl.streamIdle())
			if done, out := s.observe(sctx, turn, m.data); done {
				s.finish(sctx, turn, out)
				turn = nil
				upstreamIdle.Stop()
				if out.status == http.StatusUnauthorized {
					// The connection was opened with credentials the
					// upstream no longer takes: the next turn connects
					// again, after they are renewed (CONTRACTS §157.7).
					s.dropUpstream()
				}
				if !drainDeadline.IsZero() {
					end(wsCloseRestart, "node is draining; reconnect")
					return
				}
			}
		case <-bridged:
			s.bridging = nil
			if !drainDeadline.IsZero() {
				end(wsCloseRestart, "node is draining; reconnect")
				return
			}
			if m := held; m != nil {
				held = nil
				// A client gone while the message waited (its reader
				// ended present) gets no turn: it would only be recorded
				// as canceled.
				if s.present.Err() != nil {
					return
				}
				if !startTurn(*m) {
					return
				}
			}
		case <-lease:
			s.finish(sctx, turn, wsOutcome{status: http.StatusServiceUnavailable, errType: errTypeInternal, msg: "account lease lost"})
			end(websocket.StatusTryAgainLater, "account lease lost; reconnect")
			return
		case <-upstreamIdle.C:
			if turn == nil {
				continue
			}
			s.finish(sctx, turn, wsOutcome{status: http.StatusGatewayTimeout, errType: errTypeUpstream, msg: errStreamIdleTimeout.Error()})
			end(websocket.StatusTryAgainLater, "upstream went silent; reconnect")
			return
		case <-poll.C:
			if !s.g.draining() && ctx.Err() == nil {
				continue
			}
			if turn == nil && s.bridging == nil {
				end(wsCloseRestart, "node is draining; reconnect")
				return
			}
			if drainDeadline.IsZero() {
				drainDeadline = time.Now().Add(s.g.ws.drainGrace)
			} else if time.Now().After(drainDeadline) && s.bridging != nil {
				s.stopBridging()
				end(wsCloseRestart, "node is draining; reconnect")
				return
			} else if time.Now().After(drainDeadline) {
				s.finish(sctx, turn, wsOutcome{status: http.StatusServiceUnavailable, errType: errTypeInternal, msg: "node drained before the response finished"})
				end(wsCloseRestart, "node is draining; reconnect")
				return
			}
		}
	}
}

// read pumps one connection into ch until it fails; failed is called as soon
// as it does, before the session loop gets to hear of it.
func (s *wsSession) read(ctx context.Context, conn *websocket.Conn, ch chan<- wsMessage, failed func()) {
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			failed()
		}
		select {
		case ch <- wsMessage{typ: typ, data: data, err: err}:
		case <-ctx.Done():
			return
		}
		if err != nil {
			return
		}
	}
}
