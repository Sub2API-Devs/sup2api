package gateway

import (
	"bufio"
	"net"
	"net/http"
	"sync/atomic"
	"time"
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
