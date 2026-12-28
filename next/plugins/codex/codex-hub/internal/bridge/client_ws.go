package bridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/coder/websocket"
)

var (
	localWSHandshake = []string{"Connection", "Upgrade", "Sec-Websocket-Version", "Sec-Websocket-Key"}
	localWSAccept    = []string{"Connection", "Upgrade", "Sec-Websocket-Accept"}
)

const (
	maxWSRefusalBodyBytes = 1 << 20
	minWSReadLimitBytes   = 64 << 20
)

// DialWSConn opens a framed *websocket.Conn through the bridge (or DirectHTTPClient fallback),
// returning (nil, headers, status, refusalBody, nil) on upstream non-101 handshake refusal.
func (c *Client) DialWSConn(ctx context.Context, spec WSSpec) (*websocket.Conn, http.Header, int, []byte, error) {
	if c == nil {
		return nil, nil, 0, nil, errors.New("nil bridge client")
	}
	wsURL, err := normalizeWebSocketURL(spec.URL)
	if err != nil {
		return nil, nil, 0, nil, err
	}
	hdr := http.Header{}
	for _, kv := range collectSpecHeaders(spec.Headers, spec.HeaderPairs, wsOwned) {
		hdr.Add(kv[0], kv[1])
	}
	rt := &accountRoundTripper{
		client:      c,
		accountID:   spec.AccountID,
		proxyURL:    spec.ProxyURL,
		cookieScope: spec.CookieScope,
		ephemeral:   spec.Ephemeral,
	}
	httpClient := &http.Client{
		Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient:      httpClient,
		HTTPHeader:      hdr,
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		return handleWSDialError(resp, rt.refusalBody, err)
	}
	conn.SetReadLimit(max(c.cfg.MaxBodyBytes, minWSReadLimitBytes))
	var upHeader http.Header
	if resp != nil {
		upHeader = resp.Header
	}
	return conn, upHeader, http.StatusSwitchingProtocols, nil, nil
}

func handleWSDialError(resp *http.Response, capturedRefusal []byte, err error) (*websocket.Conn, http.Header, int, []byte, error) {
	if resp == nil {
		return nil, nil, 0, nil, err
	}
	isRefusal := resp.StatusCode > 0 && resp.StatusCode != http.StatusSwitchingProtocols
	body := capturedRefusal
	if isRefusal && len(body) == 0 && resp.Body != nil {
		body, _ = io.ReadAll(io.LimitReader(resp.Body, maxWSRefusalBodyBytes))
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	if isRefusal {
		return nil, resp.Header, resp.StatusCode, body, nil
	}
	return nil, nil, 0, nil, err
}

func (c *Client) roundTripWebSocket(req *http.Request, accountID int64, proxyURL, cookieScope string, ephemeral bool) (*http.Response, error) {
	if c.mode == ModeDirect {
		return c.direct.roundTripWS(req, accountID, proxyURL, cookieScope, ephemeral)
	}
	targetURL, err := normalizeWebSocketURL(req.URL.String())
	if err != nil {
		return nil, err
	}
	headers := headerPairsFromHTTP(req.Header, wsOwned)
	reqSpec := c.buildRequestSpec(http.MethodGet, targetURL, headers, accountID, proxyURL, cookieScope, ephemeral, false)
	metaHeader, err := encodeBridgeMeta(reqSpec)
	if err != nil {
		return nil, err
	}

	bridgeResp, cancel, err := c.sendToBridge(req.Context(), func(reqCtx context.Context, token string) (*http.Request, error) {
		hreq, rErr := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://plugin-bridge/ws", nil)
		if rErr != nil {
			return nil, rErr
		}
		hreq.Header.Set(HeaderBridgeToken, token)
		hreq.Header.Set(HeaderBridgeMeta, metaHeader)
		copyLocalWSHandshakeHeaders(hreq.Header, req.Header)
		return hreq, nil
	})
	if err != nil {
		return nil, err
	}
	return finalizeBridgeWSResponse(req, bridgeResp, cancel)
}

func copyLocalWSHandshakeHeaders(dst, src http.Header) {
	for _, name := range localWSHandshake {
		if v := src.Get(name); v != "" {
			dst.Set(name, v)
		}
	}
}

func finalizeBridgeWSResponse(req *http.Request, bridgeResp *http.Response, cancel context.CancelFunc) (*http.Response, error) {
	fail := func(err error) (*http.Response, error) {
		_ = bridgeResp.Body.Close()
		cancel()
		return nil, err
	}
	if errText := bridgeResp.Header.Get(HeaderBridgeError); errText != "" {
		return fail(classifyWSBridgeError(errText))
	}
	meta, err := decodeBridgeRespMeta(bridgeResp.Header.Get(HeaderBridgeResp))
	if err != nil {
		return fail(err)
	}
	switched := bridgeResp.StatusCode == http.StatusSwitchingProtocols
	if switched != (meta.Status == http.StatusSwitchingProtocols) {
		return fail(fmt.Errorf("websocket bridge answered %d for upstream %d", bridgeResp.StatusCode, meta.Status))
	}
	if !switched {
		return buildUpstreamResponse(req, meta, bridgeResp.Body, cancel, true)
	}
	if bridgeResp.Header.Get("Sec-Websocket-Extensions") != "" || bridgeResp.Header.Get("Sec-Websocket-Protocol") != "" {
		return fail(errors.New("websocket bridge negotiated unexpected extension or subprotocol on local hop"))
	}
	rwc, ok := bridgeResp.Body.(io.ReadWriteCloser)
	if !ok {
		return fail(fmt.Errorf("websocket bridge connection is not writable (%T)", bridgeResp.Body))
	}
	header := buildUpgradedWSHeader(meta.Headers, bridgeResp.Header)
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

func buildUpgradedWSHeader(metaPairs [][2]string, bridgeHeader http.Header) http.Header {
	header := restoreHeaders(metaPairs)
	for name := range header {
		if wsOwned(strings.ToLower(name)) {
			delete(header, name)
		}
	}
	for _, name := range localWSAccept {
		if vs := bridgeHeader.Values(name); len(vs) > 0 {
			header[name] = vs
		}
	}
	return header
}

type accountRoundTripper struct {
	client      *Client
	accountID   int64
	proxyURL    string
	cookieScope string
	ephemeral   bool
	refusalBody []byte
}

func (rt *accountRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.URL == nil {
		return nil, errors.New("bridge transport: nil request URL")
	}
	if req.Method == http.MethodGet && strings.EqualFold(strings.TrimSpace(req.Header.Get("Upgrade")), "websocket") {
		resp, err := rt.client.roundTripWebSocket(req, rt.accountID, rt.proxyURL, rt.cookieScope, rt.ephemeral)
		if err == nil && resp != nil && resp.StatusCode != http.StatusSwitchingProtocols && resp.Body != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, maxWSRefusalBodyBytes))
			_ = resp.Body.Close()
			rt.refusalBody = body
			resp.Body = io.NopCloser(strings.NewReader(string(body)))
		}
		return resp, err
	}
	var rawBody []byte
	if req.Body != nil && req.Body != http.NoBody {
		var err error
		rawBody, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("read request body: %w", err)
		}
	}
	return rt.client.DoHTTP(req.Context(), CallSpec{
		AccountID:   rt.accountID,
		ProxyURL:    rt.proxyURL,
		CookieScope: rt.cookieScope,
		Ephemeral:   rt.ephemeral,
		Method:      req.Method,
		URL:         req.URL.String(),
		HeaderPairs: headerPairsFromHTTP(req.Header, httpOwned),
		Body:        rawBody,
	})
}

func (c *Client) buildRequestSpec(
	method, targetURL string,
	headers [][2]string,
	accountID int64,
	proxyURL, explicitScope string,
	explicitEphemeral, followRedirects bool,
) httpRequestSpec {
	scope, ephemeral := ResolveCookieScope(accountID, explicitScope, explicitEphemeral)
	spec := httpRequestSpec{
		Method:            method,
		URL:               targetURL,
		Headers:           headers,
		FollowRedirects:   followRedirects,
		AllowPrivate:      c.cfg.AllowPrivate,
		AllowPrivateProxy: c.cfg.AllowPrivateProxy,
		CookieScope:       &scope,
		Ephemeral:         ephemeral,
		FromBridge:        true,
	}
	if cleanProxy := strings.TrimSpace(proxyURL); cleanProxy != "" {
		spec.Proxy = &cleanProxy
	}
	return spec
}

func detachCancelContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(context.Background())
	stop := context.AfterFunc(parent, func() {
		cancel(context.Cause(parent))
	})
	return ctx, func() {
		stop()
		cancel(nil)
	}
}

func isLocalDialError(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}
