package gateway

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// activityEpoch is what inboundActivity counts from: durations since it are
// monotonic, so a step of the wall clock changes nothing.
var activityEpoch = time.Now()

// inboundActivity is when bytes last arrived on a client connection. A
// client cannot answer a ping in the middle of a frame it is still sending
// (RFC 6455 §5.5), so during a large one its bytes are its only sign of life
// (wsSession.heartbeat).
type inboundActivity struct {
	lastReadNano atomic.Int64 // since activityEpoch
}

// since reports whether bytes arrived at or after t; never on nil.
func (a *inboundActivity) since(t time.Time) bool {
	return a != nil && a.lastReadNano.Load() >= t.Sub(activityEpoch).Nanoseconds()
}

// hijackActivityWriter records in activity the reads of the connection
// hijacked from it.
type hijackActivityWriter struct {
	http.ResponseWriter
	activity *inboundActivity
}

// Hijack implements http.Hijacker. The buffered reader still reads the
// connection itself, not the wrapper: websocket.Accept resets it to the
// connection returned here, after the bytes it had buffered.
func (w hijackActivityWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return &activityConn{Conn: conn, activity: w.activity}, rw, nil
}

// WriteHeaderNow sends the header of a Gin writer, which websocket.Accept
// asks for before it hijacks.
func (w hijackActivityWriter) WriteHeaderNow() {
	if g, ok := w.ResponseWriter.(interface{ WriteHeaderNow() }); ok {
		g.WriteHeaderNow()
	}
}

type activityConn struct {
	net.Conn
	activity *inboundActivity
}

func (c *activityConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.activity.lastReadNano.Store(time.Since(activityEpoch).Nanoseconds())
	}
	return n, err
}

// heartbeat pings c every ping interval until the session ends, on a
// goroutine of its own: a session loop blocked writing to a peer that stopped
// reading does not answer for that peer. A ping that fails, or is not written
// and answered within pingTimeout, closes c; its reader and any write to it
// then report the error, as for a disconnect. A ping waits for the message
// being written, so pingTimeout is also how long a peer may take to read the
// rest of one message. A peer still sending while the ping went unanswered is
// alive and only busy with a large frame, so it is pinged again; activity
// knows (nil: only the pong counts).
func (s *wsSession) heartbeat(ctx context.Context, c *websocket.Conn, activity *inboundActivity) {
	if s.g.ws.ping <= 0 {
		return
	}
	t := time.NewTicker(s.g.ws.ping)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		begun := time.Now()
		pctx, cancel := context.WithTimeout(ctx, s.g.ws.pingTimeout)
		err := ping(pctx, c)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) && activity.since(begun) {
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				_ = c.CloseNow()
			}
			return
		}
	}
}

// ping pings c and waits for the pong until ctx ends. The library gives a
// control frame five seconds to be written, the wait for the message being
// written included: a ping that ran out of them while ctx has time left is
// sent again, so a peer slowly reading one large message has all of ctx, as
// one slow to answer has.
func ping(ctx context.Context, c *websocket.Conn) error {
	for {
		err := c.Ping(ctx)
		if err == nil || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
	}
}
