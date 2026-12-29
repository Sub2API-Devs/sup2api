package bridgetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/coder/websocket"

	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

const maxRefusalBodyBytes = 4 << 20

func (h *Handler) serveWS(w http.ResponseWriter, r *http.Request, call Call) {
	if h.opts.WS != nil && h.opts.WS(w, r, call) {
		return
	}
	release, err := h.acquireWSSlot(call)
	if err != nil {
		h.emit(Event{Kind: EventWSFailed, Transport: "ws", Call: call, ErrorCode: "ws_local_capacity"})
		WriteError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer release()

	upstream, resp, refusal, err := h.dialUpstreamWS(r.Context(), call)
	if resp == nil {
		h.emit(Event{Kind: EventWSFailed, Transport: "ws", Call: call, ErrorCode: "transport_error"})
		WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	SetResponseMeta(w, resp.StatusCode, resp.Proto, resp.Header)
	if err != nil {
		for _, kind := range []EventKind{EventHeaders, EventWSFailed} {
			h.emit(Event{Kind: kind, Transport: "ws", Call: call, Status: resp.StatusCode, Header: resp.Header})
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(refusal)
		return
	}
	defer upstream.CloseNow()

	connID := h.nextWSConnID()
	h.emit(Event{Kind: EventHeaders, Transport: "ws", Call: call, Status: resp.StatusCode, Header: resp.Header, WSConnID: connID})
	defer h.emit(Event{Kind: EventWSClosed, Transport: "ws", Call: call, WSConnID: connID})
	local, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer local.CloseNow()
	h.relayWS(local, upstream)
}

// acquireWSSlot enforces the per-scope connection cap of Options.WSMaxConnsHeader.
func (h *Handler) acquireWSSlot(call Call) (func(), error) {
	limit, err := strconv.Atoi(call.Header(h.opts.WSMaxConnsHeader))
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil && h.wsConns[call.CookieScope] >= max(limit, 0) {
		return nil, fmt.Errorf("%swebsocket connection limit for this account reached (%d)", bridge.LocalCapacityPrefix, limit)
	}
	h.wsConns[call.CookieScope]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.wsConns[call.CookieScope]--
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
func (h *Handler) dialUpstreamWS(ctx context.Context, call Call) (*websocket.Conn, *http.Response, []byte, error) {
	client, err := h.client(call)
	if err != nil {
		return nil, nil, nil, err
	}
	capture := &refusalCapture{next: client.Transport}
	client.Transport = capture
	conn, resp, err := websocket.Dial(ctx, call.URL, &websocket.DialOptions{
		HTTPClient:      client,
		HTTPHeader:      h.upstreamHeader(call),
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
func (h *Handler) relayWS(local, upstream *websocket.Conn) {
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	local.SetReadLimit(-1)
	upstreamDone := make(chan struct{})
	go func() {
		defer close(upstreamDone)
		forwardClose(local, pumpMessages(ctx, local, upstream))
	}()
	forwardClose(upstream, h.pumpClientFrames(ctx, upstream, local))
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

// pumpClientFrames forwards client frames through Options.ClientFrame.
func (h *Handler) pumpClientFrames(ctx context.Context, dst, src *websocket.Conn) error {
	for {
		typ, frame, err := src.Read(ctx)
		if err != nil {
			return err
		}
		if typ == websocket.MessageText && h.opts.ClientFrame != nil {
			if frame, err = h.opts.ClientFrame(frame); err != nil {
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
		if ce := (websocket.CloseError{}); errors.As(err, &ce) {
			reason = ce.Reason
		}
		_ = conn.Close(status, reason)
		return
	}
	_ = conn.CloseNow()
}
