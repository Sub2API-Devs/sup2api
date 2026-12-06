package clitransport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The WebSocket upgrade of the transport bridge (CONTRACTS §157). A plugin
// whose transport reports websocket has its outbound WebSocket handshakes
// (the gateway's websocket.Dial through the plugin's egress client) sent to
// the helper's GET /ws: the helper shakes hands with the upstream itself,
// in the shape of the client it mimics, and on success switches the local
// connection, which the dialer then speaks WebSocket over as if it were the
// upstream's. The local hop negotiates no extension: the helper frames and
// compresses the upstream connection, never this one.

// isWebSocketUpgrade reports whether req is a WebSocket handshake.
func isWebSocketUpgrade(req *http.Request) bool {
	return req.Method == http.MethodGet && strings.EqualFold(strings.TrimSpace(req.Header.Get("Upgrade")), "websocket")
}

// wsOwned are the headers of a WebSocket handshake the helper writes itself
// for the upstream: the dialer's are for the local hop only.
func wsOwned(lower string) bool {
	switch lower {
	case "host", "connection", "upgrade", "content-length", "transfer-encoding":
		return true
	}
	return strings.HasPrefix(lower, "sec-websocket-")
}

// localHandshake are the headers of the local hop's upgrade request copied
// from the dialer's, and of its 101 copied back to it.
var (
	localHandshake = []string{"Connection", "Upgrade", "Sec-Websocket-Version", "Sec-Websocket-Key"}
	localAccept    = []string{"Connection", "Upgrade", "Sec-Websocket-Accept"}
)

// roundTripWebSocket sends the WebSocket handshake req to the helper's
// GET /ws. Its answer is, as on a direct dial: the 101 with the upstream's
// handshake headers and the local connection as the body; or the upstream's
// refusal (its status, headers and body, decoded); or an error when the
// upstream never answered (X-Sub2api-Bridge-Error).
func (rt *RoundTripper) roundTripWebSocket(req *http.Request) (*http.Response, error) {
	if !rt.ep.websocket.Load() {
		return nil, fmt.Errorf("%s transport: the upstream transport bridge does not serve websocket upgrades: %w", rt.ep.pluginKey, core.ErrUpstreamTransportLocal)
	}
	target := *req.URL
	switch strings.ToLower(target.Scheme) {
	case "https", "wss":
		target.Scheme = "wss"
	case "http", "ws":
		target.Scheme = "ws"
	default:
		return nil, fmt.Errorf("%s transport: unsupported websocket url scheme %q", rt.ep.pluginKey, target.Scheme)
	}
	metaHeader, err := encodeBridgeMeta(rt.requestSpec(http.MethodGet, target.String(), headerPairs(req.Header, wsOwned)))
	if err != nil {
		return nil, err
	}
	bridgeResp, cancel, err := rt.send(req, func(ctx context.Context) (*http.Request, error) {
		hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://plugin-bridge/ws", nil)
		if err != nil {
			return nil, err
		}
		hreq.Header.Set(headerBridgeTok, rt.ep.token)
		hreq.Header.Set(headerBridgeMeta, metaHeader)
		for _, name := range localHandshake {
			if v := req.Header.Get(name); v != "" {
				hreq.Header.Set(name, v)
			}
		}
		return hreq, nil
	})
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*http.Response, error) {
		_ = bridgeResp.Body.Close()
		cancel()
		return nil, err
	}
	if errText := bridgeResp.Header.Get(headerBridgeErr); errText != "" {
		bErr := errors.New(errText)
		if strings.HasPrefix(errText, core.BridgeLocalCapacityPrefix) {
			// The helper's own connection limits, not the upstream nor the
			// account: nothing was sent (CONTRACTS §157.2).
			return fail(fmt.Errorf("%w: %s", core.ErrUpstreamTransportLocal, errText))
		}
		if !isPreWriteBridgeError(errText) {
			notifyWroteRequest(req.Context(), bErr)
		}
		return fail(bErr)
	}
	notifyWroteRequest(req.Context(), nil)
	meta, err := decodeBridgeRespMeta(bridgeResp.Header.Get(headerBridgeResp))
	if err != nil {
		return fail(err)
	}
	switched := bridgeResp.StatusCode == http.StatusSwitchingProtocols
	if switched != (meta.Status == http.StatusSwitchingProtocols) {
		return fail(fmt.Errorf("%s transport: websocket bridge answered %d for an upstream %d", rt.ep.pluginKey, bridgeResp.StatusCode, meta.Status))
	}
	if !switched {
		return upstreamResponse(req, meta, bridgeResp.Body, cancel, true)
	}
	if bridgeResp.Header.Get("Sec-Websocket-Extensions") != "" || bridgeResp.Header.Get("Sec-Websocket-Protocol") != "" {
		return fail(fmt.Errorf("%s transport: websocket bridge negotiated an extension or subprotocol on the local hop", rt.ep.pluginKey))
	}
	rwc, ok := bridgeResp.Body.(io.ReadWriteCloser)
	if !ok {
		return fail(fmt.Errorf("%s transport: websocket bridge connection is not writable (%T)", rt.ep.pluginKey, bridgeResp.Body))
	}
	header := restoreHeaders(meta.Headers)
	for name := range header {
		if wsOwned(strings.ToLower(name)) {
			delete(header, name)
		}
	}
	for _, name := range localAccept {
		if vs := bridgeResp.Header.Values(name); len(vs) > 0 {
			header[name] = vs
		}
	}
	return &http.Response{
		Status:        statusLine(http.StatusSwitchingProtocols),
		StatusCode:    http.StatusSwitchingProtocols,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          &upgradedConn{ReadWriteCloser: rwc, cancel: cancel},
		ContentLength: -1,
		Request:       req,
	}, nil
}

// upgradedConn is the switched local connection: closing it releases the
// bridge request's context too.
type upgradedConn struct {
	io.ReadWriteCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (c *upgradedConn) Close() error {
	err := c.ReadWriteCloser.Close()
	c.once.Do(c.cancel)
	return err
}
