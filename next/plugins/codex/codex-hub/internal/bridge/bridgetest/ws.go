package bridgetest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/coder/websocket"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
)

const maxRefusalBodyBytes = 4 << 20

func (h *Handler) serveWS(w http.ResponseWriter, r *http.Request, spec requestSpec) {
	release, err := h.acquireWSSlot(spec)
	if err != nil {
		h.emitWSFailure(spec, 0, nil, "ws_local_capacity")
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer release()

	upstream, resp, refusal, err := h.dialUpstreamWS(r.Context(), spec)
	if resp == nil {
		h.emitWSFailure(spec, 0, nil, "transport_error")
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	setResponseMeta(w, resp.StatusCode, resp.Proto, resp.Header)
	if err != nil {
		h.emitHeaders("ws", spec, resp.StatusCode, resp.Header, "")
		h.emitWSFailure(spec, resp.StatusCode, resp.Header, "")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(refusal)
		return
	}
	defer upstream.CloseNow()

	connID := h.nextWSConnID()
	h.emitHeaders("ws", spec, resp.StatusCode, resp.Header, connID)
	defer h.emitWSClosed(spec, connID)
	local, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer local.CloseNow()
	relayWS(h.ctx, local, upstream)
}

// acquireWSSlot enforces the per-account connection cap of x-sub2api-codex-ws-max-conns.
func (h *Handler) acquireWSSlot(spec requestSpec) (func(), error) {
	limit, err := strconv.Atoi(spec.header(wsMaxConnsHeader))
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil && h.wsConns[spec.CookieScope] >= max(limit, 0) {
		return nil, fmt.Errorf("%swebsocket connection limit for this account reached (%d)", bridge.LocalCapacityPrefix, limit)
	}
	h.wsConns[spec.CookieScope]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.wsConns[spec.CookieScope]--
	}, nil
}

func (h *Handler) nextWSConnID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.wsSeq++
	return "wsc-test-" + strconv.Itoa(h.wsSeq)
}

// dialUpstreamWS returns a nil response when no upstream answered, and an error with a response when the upstream
// refused the handshake.
func (h *Handler) dialUpstreamWS(ctx context.Context, spec requestSpec) (*websocket.Conn, *http.Response, []byte, error) {
	client, err := h.client(spec)
	if err != nil {
		return nil, nil, nil, err
	}
	capture := &refusalCapture{next: client.Transport}
	client.Transport = capture
	conn, resp, err := websocket.Dial(ctx, spec.URL, &websocket.DialOptions{
		HTTPClient:      client,
		HTTPHeader:      spec.upstreamHeader(),
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err == nil {
		conn.SetReadLimit(-1)
	}
	return conn, resp, capture.body, err
}

// refusalCapture keeps the refusal body, of which websocket.Dial returns only the first 1024 bytes.
type refusalCapture struct {
	next http.RoundTripper
	body []byte
}

func (c *refusalCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := c.next.RoundTrip(req)
	if err != nil || resp.StatusCode == http.StatusSwitchingProtocols {
		return resp, err
	}
	c.body, err = io.ReadAll(io.LimitReader(resp.Body, maxRefusalBodyBytes))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(c.body))
	return resp, err
}

// relayWS copies messages both ways until one side closes, then passes the close status on.
func relayWS(parent context.Context, local, upstream *websocket.Conn) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	local.SetReadLimit(-1)
	upstreamDone := make(chan struct{})
	go func() {
		defer close(upstreamDone)
		forwardClose(local, pumpMessages(ctx, local, upstream))
	}()
	forwardClose(upstream, pumpClientFrames(ctx, upstream, local))
	<-upstreamDone
}

// pumpMessages streams messages, so a message larger than memory limits still reaches the reader's own limit.
func pumpMessages(ctx context.Context, dst, src *websocket.Conn) error {
	for {
		typ, reader, err := src.Reader(ctx)
		if err != nil {
			return err
		}
		writer, err := dst.Writer(ctx, typ)
		if err != nil {
			return err
		}
		if _, err := io.Copy(writer, reader); err != nil {
			return err
		}
		if err := writer.Close(); err != nil {
			return err
		}
	}
}

// pumpClientFrames forwards client frames without the internal observation context.
func pumpClientFrames(ctx context.Context, dst, src *websocket.Conn) error {
	for {
		typ, frame, err := src.Read(ctx)
		if err != nil {
			return err
		}
		if typ == websocket.MessageText && strings.Contains(string(frame), obsCtxMetadataKey) {
			if frame, err = sjson.DeleteBytes(frame, "client_metadata."+obsCtxMetadataKey); err != nil {
				return err
			}
		}
		if err := dst.Write(ctx, typ, frame); err != nil {
			return err
		}
	}
}

func forwardClose(conn *websocket.Conn, err error) {
	if status := websocket.CloseStatus(err); status != -1 {
		var reason string
		if ce, ok := asCloseError(err); ok {
			reason = ce.Reason
		}
		_ = conn.Close(status, reason)
		return
	}
	_ = conn.CloseNow()
}
