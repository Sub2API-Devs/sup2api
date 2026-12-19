// Package clitransport connects the core's outbound HTTP client to plugin-owned
// local transport bridges declared via InitHostResponse.upstream_transport.
//
// Core owns no vendor-specific TLS, HTTP/2, or header logic here: each plugin
// granted "exec" and "net.direct" supervises its own helper binary and exposes
// a private Unix domain socket (or loopback TCP listener in local dev/tests).
package clitransport

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
)

const (
	headerBridgeTok  = "X-Sub2api-Bridge-Token"
	headerBridgeMeta = "X-Sub2api-Bridge-Meta"
	headerBridgeResp = "X-Sub2api-Bridge-Resp"
	headerBridgeErr  = "X-Sub2api-Bridge-Error"
)

var unixRespawnRetryDelays = [...]time.Duration{
	50 * time.Millisecond,
	150 * time.Millisecond,
	300 * time.Millisecond,
}

type httpRequestSpec struct {
	Method            string      `json:"method"`
	URL               string      `json:"url"`
	Headers           [][2]string `json:"headers,omitempty"`
	Proxy             *string     `json:"proxy,omitempty"`
	FollowRedirects   bool        `json:"follow_redirects"`
	AllowPrivate      bool        `json:"allow_private"`
	AllowPrivateProxy bool        `json:"allow_private_proxy,omitempty"`
	CompressZstd      bool        `json:"compress_zstd"`
	CookieScope       *string     `json:"cookie_scope,omitempty"`
	Ephemeral         bool        `json:"ephemeral,omitempty"`
	FromBridge        bool        `json:"from_bridge,omitempty"`
}

type httpResponseMeta struct {
	Status  int         `json:"status"`
	Version string      `json:"version,omitempty"`
	Headers [][2]string `json:"headers"`
}

type compiledZstd struct {
	hosts        []string
	pathSuffixes []string
	jsonOnly     bool
	minBytes     int
	pool         sync.Pool
}

func compileZstd(rule *pluginv1.ZstdCompressionRule) (*compiledZstd, error) {
	if rule == nil {
		return nil, nil
	}
	opts := []zstd.EOption{
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderCRC(false),
		zstd.WithSingleSegment(false),
	}
	if rule.GetWindowSize() > 0 {
		opts = append(opts, zstd.WithWindowSize(int(rule.GetWindowSize())))
	}
	probe, err := zstd.NewWriter(nil, opts...)
	if err != nil {
		return nil, fmt.Errorf("invalid zstd rule: %w", err)
	}
	_ = probe.Close()

	c := &compiledZstd{
		jsonOnly: rule.GetJsonOnly(),
		minBytes: max(int(rule.GetMinBytes()), 1),
	}
	for _, h := range rule.GetHosts() {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			c.hosts = append(c.hosts, h)
		}
	}
	for _, s := range rule.GetPathSuffixes() {
		if s = strings.TrimSpace(s); s != "" {
			c.pathSuffixes = append(c.pathSuffixes, s)
		}
	}
	c.pool = sync.Pool{
		New: func() any {
			enc, _ := zstd.NewWriter(nil, opts...)
			return enc
		},
	}
	return c, nil
}

func (c *compiledZstd) shouldCompress(req *http.Request, body []byte) bool {
	if c == nil || req == nil || req.URL == nil {
		return false
	}
	if req.Method != http.MethodPost || len(body) < c.minBytes {
		return false
	}
	if req.Header.Get("Content-Encoding") != "" {
		return false
	}
	if c.jsonOnly && !isJSONContentType(req.Header.Get("Content-Type")) {
		return false
	}
	if len(c.hosts) > 0 {
		host := strings.ToLower(strings.TrimSpace(req.URL.Hostname()))
		matched := false
		for _, h := range c.hosts {
			if host == h {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(c.pathSuffixes) > 0 {
		p := req.URL.Path
		matched := false
		for _, s := range c.pathSuffixes {
			if strings.HasSuffix(p, s) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func (c *compiledZstd) compress(plain []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(plain)/2 + 64)
	enc := c.pool.Get().(*zstd.Encoder)
	enc.Reset(&buf)
	_, _ = enc.Write(plain)
	_ = enc.Close()
	c.pool.Put(enc)
	return buf.Bytes()
}

func isJSONContentType(ct string) bool {
	media, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(media), "application/json")
}

// Endpoint represents one registered plugin bridge listener (Unix socket or
// loopback TCP) and its declarative Zstd compression policy.
type Endpoint struct {
	pluginKey            string
	network              string
	addr                 string
	token                string
	zstd                 *compiledZstd
	allowPrivateUpstream bool
	websocket            atomic.Bool // UpstreamTransport.websocket, then ConfigureResponse.upstream_websocket
	client               *http.Client
}

// EndpointOptions configures a standalone or router-managed Endpoint.
type EndpointOptions struct {
	PluginKey            string
	Transport            *pluginv1.UpstreamTransport
	AllowPrivateUpstream bool
}

// NewEndpoint validates opts.Transport and builds an Endpoint ready to serve
// RoundTripper requests over a Unix domain socket or loopback TCP listener.
func NewEndpoint(opts EndpointOptions) (*Endpoint, error) {
	ut := opts.Transport
	if ut == nil {
		return nil, errors.New("nil upstream transport")
	}
	network := strings.ToLower(strings.TrimSpace(ut.GetNetwork()))
	switch network {
	case "unix", "tcp":
	default:
		return nil, fmt.Errorf("unsupported upstream transport network %q", ut.GetNetwork())
	}
	addr := strings.TrimSpace(ut.GetAddress())
	if addr == "" {
		return nil, errors.New("empty upstream transport address")
	}
	token := strings.TrimSpace(ut.GetToken())
	if token == "" {
		return nil, errors.New("empty upstream transport token")
	}
	zc, err := compileZstd(ut.GetZstd())
	if err != nil {
		return nil, err
	}
	var dialer net.Dialer
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr)
		},
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   256,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
		ExpectContinueTimeout: 0,
	}
	ep := &Endpoint{
		pluginKey:            opts.PluginKey,
		network:              network,
		addr:                 addr,
		token:                token,
		zstd:                 zc,
		allowPrivateUpstream: opts.AllowPrivateUpstream,
		client:               execfetch.NoRedirects(&http.Client{Transport: tr}),
	}
	ep.websocket.Store(ut.GetWebsocket())
	return ep, nil
}

// Close releases idle bridge connections held by ep.
func (ep *Endpoint) Close() error {
	if ep != nil && ep.client != nil {
		ep.client.CloseIdleConnections()
	}
	return nil
}

// RoundTripper returns an unauthenticated/ephemeral http.RoundTripper.
func (ep *Endpoint) RoundTripper(proxy *core.ProxyRef) http.RoundTripper {
	return ep.RoundTripperForAccount(proxy, 0)
}

// RoundTripperForAccount returns an http.RoundTripper scoped to accountID
// (when > 0) or isolated in a one-off ephemeral scope (when <= 0).
func (ep *Endpoint) RoundTripperForAccount(proxy *core.ProxyRef, accountID int64) http.RoundTripper {
	scope, ephemeral := accountScope(accountID)
	return &RoundTripper{
		ep:                ep,
		proxyURL:          formatProxyURL(proxy),
		allowPrivateProxy: proxy != nil && proxy.AllowPrivate,
		cookieScope:       scope,
		ephemeral:         ephemeral,
	}
}

func accountScope(accountID int64) (scope string, ephemeral bool) {
	if accountID > 0 {
		return "account:" + strconv.FormatInt(accountID, 10), false
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	return "ephemeral:" + hex.EncodeToString(rnd[:]), true
}

// RoundTripper executes HTTP requests through a plugin's local transport bridge.
type RoundTripper struct {
	ep                *Endpoint
	proxyURL          string
	allowPrivateProxy bool
	cookieScope       string
	ephemeral         bool
}

// CookieScope reports the cookie/connection isolation key assigned to rt.
func (rt *RoundTripper) CookieScope() string { return rt.cookieScope }

// Ephemeral reports whether rt uses a non-cached one-off client scope.
func (rt *RoundTripper) Ephemeral() bool { return rt.ephemeral }

// RoundTrip implements http.RoundTripper. A WebSocket upgrade goes to the
// helper's GET /ws (CONTRACTS §157), any other request to POST /http.
func (rt *RoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.URL == nil {
		return nil, fmt.Errorf("%s transport: nil request URL", rt.ep.pluginKey)
	}
	if isWebSocketUpgrade(req) {
		return rt.roundTripWebSocket(req)
	}

	var rawBody []byte
	if req.Body != nil && req.Body != http.NoBody {
		var err error
		rawBody, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("read request body: %w", err)
		}
	}

	callerHadAcceptEncoding := req.Header.Get("Accept-Encoding") != ""
	headers := headerPairs(req.Header, httpOwned)

	bodyToSend := rawBody
	if rt.ep.zstd.shouldCompress(req, rawBody) {
		bodyToSend = rt.ep.zstd.compress(rawBody)
		headers = append(headers, [2]string{"content-encoding", "zstd"})
	}

	metaHeader, err := encodeBridgeMeta(rt.requestSpec(req.Method, req.URL.String(), headers))
	if err != nil {
		return nil, err
	}

	bridgeResp, loopCancel, err := rt.send(req, func(ctx context.Context) (*http.Request, error) {
		hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://plugin-bridge/http", bytes.NewReader(bodyToSend))
		if err != nil {
			return nil, err
		}
		hreq.Header.Set(headerBridgeTok, rt.ep.token)
		hreq.Header.Set(headerBridgeMeta, metaHeader)
		return hreq, nil
	})
	if err != nil {
		return nil, err
	}

	if errText := bridgeResp.Header.Get(headerBridgeErr); errText != "" {
		_ = bridgeResp.Body.Close()
		loopCancel()
		if err := bridgeLocalError(errText); err != nil {
			// The helper refused before sending anything: no WroteRequest,
			// as for a pre-write error (CONTRACTS §157.9).
			return nil, err
		}
		bErr := errors.New(errText)
		if !isPreWriteBridgeError(errText) {
			notifyWroteRequest(req.Context(), bErr)
		}
		return nil, bErr
	}

	notifyWroteRequest(req.Context(), nil)

	respMeta, err := decodeBridgeRespMeta(bridgeResp.Header.Get(headerBridgeResp))
	if err != nil {
		_ = bridgeResp.Body.Close()
		loopCancel()
		return nil, err
	}

	return upstreamResponse(req, respMeta, bridgeResp.Body, loopCancel, !callerHadAcceptEncoding)
}

// upstreamResponse is the upstream's answer the helper relayed: status and
// headers from meta, body the bridge response's, decoded from gzip or zstd
// when decode is set (the caller did not ask for an encoding itself).
func upstreamResponse(req *http.Request, meta httpResponseMeta, body io.ReadCloser, cancel context.CancelFunc, decode bool) (*http.Response, error) {
	upHeader := restoreHeaders(meta.Headers)
	baseBody := &bridgeBody{ReadCloser: body, cancel: cancel}
	bodyReader := io.ReadCloser(baseBody)

	uncompressed := false
	if decode {
		switch strings.ToLower(strings.TrimSpace(upHeader.Get("Content-Encoding"))) {
		case "gzip":
			gz, gzErr := gzip.NewReader(baseBody)
			if gzErr != nil {
				_ = baseBody.Close()
				return nil, fmt.Errorf("gzip response reader: %w", gzErr)
			}
			bodyReader = &decodedBodyReader{
				Reader: gz,
				closeFn: func() error {
					_ = gz.Close()
					return baseBody.Close()
				},
			}
			upHeader.Del("Content-Encoding")
			upHeader.Del("Content-Length")
			uncompressed = true
		case "zstd":
			zr, zsErr := zstd.NewReader(baseBody)
			if zsErr != nil {
				_ = baseBody.Close()
				return nil, fmt.Errorf("zstd response reader: %w", zsErr)
			}
			bodyReader = &decodedBodyReader{
				Reader: zr,
				closeFn: func() error {
					zr.Close()
					return baseBody.Close()
				},
			}
			upHeader.Del("Content-Encoding")
			upHeader.Del("Content-Length")
			uncompressed = true
		}
	}

	cl := int64(-1)
	if !uncompressed {
		if raw := upHeader.Get("Content-Length"); raw != "" {
			if n, parseErr := strconv.ParseInt(raw, 10, 64); parseErr == nil && n >= 0 {
				cl = n
			}
		}
	}

	proto, protoMajor, protoMinor := parseHTTPVersion(meta.Version)
	return &http.Response{
		Status:        statusLine(meta.Status),
		StatusCode:    meta.Status,
		Proto:         proto,
		ProtoMajor:    protoMajor,
		ProtoMinor:    protoMinor,
		Header:        upHeader,
		Body:          bodyReader,
		ContentLength: cl,
		Uncompressed:  uncompressed,
		Request:       req,
	}, nil
}

func statusLine(status int) string {
	line := strconv.Itoa(status)
	if text := http.StatusText(status); text != "" {
		line += " " + text
	}
	return line
}

// requestSpec is the X-Sub2api-Bridge-Meta of a request to target with
// headers, under rt's proxy and cookie scope.
func (rt *RoundTripper) requestSpec(method, target string, headers [][2]string) httpRequestSpec {
	spec := httpRequestSpec{
		Method:            method,
		URL:               target,
		Headers:           headers,
		FollowRedirects:   false,
		AllowPrivate:      rt.ep.allowPrivateUpstream,
		AllowPrivateProxy: rt.allowPrivateProxy,
		CompressZstd:      false,
		Ephemeral:         rt.ephemeral,
		FromBridge:        true,
	}
	if rt.proxyURL != "" {
		p := rt.proxyURL
		spec.Proxy = &p
	}
	if rt.cookieScope != "" {
		s := rt.cookieScope
		spec.CookieScope = &s
	}
	return spec
}

// send sends the bridge request build makes for req, building it again
// while a unix helper is respawning (its socket refuses the dial). The
// bridge request runs under a context detached from req's trace hooks, so
// writing to the local socket does not mark the upstream request written
// before the helper connects upstream; it still ends with req's context.
// The returned cancel releases it once the response is done with.
func (rt *RoundTripper) send(req *http.Request, build func(ctx context.Context) (*http.Request, error)) (*http.Response, context.CancelFunc, error) {
	do := func() (*http.Response, context.CancelFunc, error) {
		ctx, cancel := detachTraceContext(req.Context())
		hreq, err := build(ctx)
		if err != nil {
			cancel()
			return nil, nil, err
		}
		resp, err := rt.ep.client.Do(hreq)
		if err != nil {
			cancel()
			return nil, nil, err
		}
		return resp, cancel, nil
	}
	resp, cancel, err := do()
	if rt.ep.network == "unix" {
		for _, delay := range unixRespawnRetryDelays {
			if err == nil || req.Context().Err() != nil || !isLocalDialError(err) {
				break
			}
			if sleepContext(req.Context(), delay) != nil {
				break
			}
			resp, cancel, err = do()
		}
	}
	if err != nil {
		if req.Context().Err() != nil {
			return nil, nil, context.Cause(req.Context())
		}
		if isLocalDialError(err) {
			// The helper's own socket refused (a unix helper still
			// respawning once the retries ran out): nothing reached the
			// upstream (CONTRACTS §157.9).
			return nil, nil, fmt.Errorf("%w: %w", core.ErrUpstreamTransportLocal, err)
		}
		return nil, nil, err
	}
	return resp, cancel, nil
}

func isLocalDialError(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func parseHTTPVersion(ver string) (proto string, major, minor int) {
	switch strings.ToUpper(strings.TrimSpace(ver)) {
	case "HTTP/2", "HTTP/2.0":
		return "HTTP/2.0", 2, 0
	case "HTTP/1.0":
		return "HTTP/1.0", 1, 0
	default:
		return "HTTP/1.1", 1, 1
	}
}

func formatProxyURL(p *core.ProxyRef) string {
	if p == nil || strings.TrimSpace(p.Host) == "" || p.Port <= 0 {
		return ""
	}
	scheme := strings.TrimSpace(p.Protocol)
	if scheme == "" {
		scheme = "http"
	}
	u := &url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(strings.TrimSpace(p.Host), strconv.Itoa(p.Port)),
	}
	if p.Username != "" || p.Password != "" {
		u.User = url.UserPassword(p.Username, p.Password)
	}
	return u.String()
}

// headerPairs is h as the helper is given it (CONTRACTS §157.4): names in
// lower case, the values of a name in their order, without the headers
// owned says the bridge leaves to the helper. The core does not reorder
// the names: they come in the order h yields them, which carries no intent
// (a plugin's headers are a proto map); each helper sends them in the order
// of the client it mimics (codex) or keeps the order given (grok_build).
func headerPairs(h http.Header, owned func(lower string) bool) [][2]string {
	if len(h) == 0 {
		return nil
	}
	out := make([][2]string, 0, len(h))
	for name, vals := range h {
		lower := strings.ToLower(name)
		if owned(lower) {
			continue
		}
		for _, v := range vals {
			out = append(out, [2]string{lower, v})
		}
	}
	return out
}

// httpOwned are the headers of an HTTP request the helper frames itself.
func httpOwned(lower string) bool {
	return lower == "content-length" || lower == "transfer-encoding"
}

func restoreHeaders(pairs [][2]string) http.Header {
	h := make(http.Header, len(pairs))
	for _, kv := range pairs {
		h.Add(kv[0], kv[1])
	}
	return h
}

func encodeBridgeMeta(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("encode bridge metadata: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeBridgeRespMeta(encoded string) (httpResponseMeta, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return httpResponseMeta{}, errors.New("missing x-sub2api-bridge-resp metadata")
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return httpResponseMeta{}, fmt.Errorf("decode bridge response metadata base64: %w", err)
	}
	var meta httpResponseMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return httpResponseMeta{}, fmt.Errorf("decode bridge response metadata json: %w", err)
	}
	return meta, nil
}

func detachTraceContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(context.Background())
	stop := context.AfterFunc(parent, func() {
		cancel(context.Cause(parent))
	})
	return ctx, func() {
		stop()
		cancel(nil)
	}
}

func notifyWroteRequest(ctx context.Context, err error) {
	if trace := httptrace.ContextClientTrace(ctx); trace != nil && trace.WroteRequest != nil {
		trace.WroteRequest(httptrace.WroteRequestInfo{Err: err})
	}
}

// bridgeLocalError is the error of a helper's X-Sub2api-Bridge-Error that
// refuses the request for the helper's own reasons - its connection limits
// (core.BridgeLocalCapacityPrefix) or its shared state store
// (core.BridgeLocalStatePrefix) - wrapping core.ErrUpstreamTransportLocal,
// or nil for any other error. Nothing reached the upstream and the account
// is not to blame (CONTRACTS §157.2, §157.9).
func bridgeLocalError(errText string) error {
	if strings.HasPrefix(errText, core.BridgeLocalCapacityPrefix) || strings.HasPrefix(errText, core.BridgeLocalStatePrefix) {
		return fmt.Errorf("%w: %s", core.ErrUpstreamTransportLocal, errText)
	}
	return nil
}

func isPreWriteBridgeError(msg string) bool {
	lower := strings.ToLower(msg)
	for _, marker := range []string{
		"private or non-public upstream address",
		"refusing private upstream",
		"blocked host",
		"resolve ",
		"dns ",
		"invalid url",
		"invalid target url",
		"invalid proxy url",
		"unsupported proxy scheme",
		"build reqwest client:",
		"unsupported http scheme",
		"target url ",
		"proxy url ",
		"invalid header ",
		"upstream transport bridge",
		"connect failed",
		"error trying to connect",
		"tls handshake",
		"proxy connect",
		"socks5",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

type bridgeBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (b *bridgeBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() {
		if b.cancel != nil {
			b.cancel()
		}
	})
	return err
}

type decodedBodyReader struct {
	io.Reader
	closeFn func() error
	once    sync.Once
	err     error
}

func (d *decodedBodyReader) Close() error {
	d.once.Do(func() {
		d.err = d.closeFn()
	})
	return d.err
}
