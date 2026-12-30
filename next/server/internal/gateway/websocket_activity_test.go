package gateway

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// rawWSDial upgrades a bare TCP connection: a client that writes its frames
// byte by byte and never answers a ping.
func (e *wsEnv) rawWSDial() (net.Conn, *bufio.Reader) {
	e.t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(e.srv.URL, "http://"))
	require.NoError(e.t, err)
	e.t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, err = fmt.Fprintf(conn, "GET /v1/responses HTTP/1.1\r\nHost: gateway\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer %s\r\n\r\n", testKey)
	require.NoError(e.t, err)
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, nil)
	require.NoError(e.t, err)
	require.Equal(e.t, http.StatusSwitchingProtocols, resp.StatusCode)
	return conn, r
}

// textFrameHeader starts one masked text frame of n bytes; the zero mask
// leaves the payload as it is.
func textFrameHeader(n int) []byte {
	h := binary.BigEndian.AppendUint64([]byte{0x81, 0x80 | 127}, uint64(n))
	return append(h, 0, 0, 0, 0)
}

func (e *wsEnv) openSessions() int {
	n, _ := e.slots.InUse(context.Background(), "ws", 5)
	return int(n)
}

// A client in the middle of one large frame cannot answer pings: it is not
// cut while its bytes keep coming, and its turn is served.
func TestWebSocketSlowlySentFrameIsNotCut(t *testing.T) {
	e := newWSEnv(t)
	e.gw.ws.ping, e.gw.ws.pingTimeout = 50*time.Millisecond, 200*time.Millisecond
	conn, r := e.rawWSDial()
	msg, err := json.Marshal(create(wsModel, strings.Repeat("x", 64<<10)))
	require.NoError(t, err)
	_, err = conn.Write(textFrameHeader(len(msg)))
	require.NoError(t, err)
	const parts = 50 // 20 ms apart: about a second, five ping timeouts
	for i := range parts {
		time.Sleep(20 * time.Millisecond)
		_, err := conn.Write(msg[i*len(msg)/parts : (i+1)*len(msg)/parts])
		require.NoError(t, err, "part %d", i)
	}
	var got strings.Builder
	buf := make([]byte, 4<<10)
	for !strings.Contains(got.String(), "response.completed") {
		n, err := r.Read(buf)
		require.NoError(t, err, "after %q", got.String())
		got.Write(buf[:n])
	}
	require.True(t, e.record().Success)
}

// Bytes that stop coming in the middle of a frame are a dead client's.
func TestWebSocketStalledFrameEndsTheSession(t *testing.T) {
	e := newWSEnv(t)
	e.gw.ws.ping, e.gw.ws.pingTimeout = 50*time.Millisecond, 200*time.Millisecond
	conn, r := e.rawWSDial()
	waitFor(t, func() bool { return e.openSessions() == 1 })
	_, err := conn.Write(append(textFrameHeader(1<<20), `{"type":`...))
	require.NoError(t, err)
	begun := time.Now()
	_, err = io.Copy(io.Discard, r)
	require.NotErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(begun), 5*time.Second)
	waitFor(t, func() bool { return e.openSessions() == 0 })
}

func TestInboundActivitySince(t *testing.T) {
	var none *inboundActivity
	require.False(t, none.since(time.Time{}), "an upstream connection tracks nothing")
	a := &inboundActivity{}
	begun := time.Now()
	require.False(t, a.since(begun))
	a.lastReadNano.Store(begun.Sub(activityEpoch).Nanoseconds() + 1)
	require.True(t, a.since(begun))
	require.False(t, a.since(begun.Add(time.Second)))
}
