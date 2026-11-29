// Package clitransport connects the core's outbound HTTP client to plugin-owned
// local transport bridges declared via InitHostResponse.upstream_transport.
//
// Core owns no vendor-specific TLS, HTTP/2, or header logic here: each plugin
// granted "exec" and "net" supervises its own helper binary and exposes a
// private Unix domain socket (or loopback TCP listener in local dev/tests),
// while Core enforces egress permissions, domain allowlists, SSRF rules, and
// plugin_egress_logs accounting before every request.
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

	unixRespawnRetryDelay = 300 * time.Millisecond
)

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
	observer             core.PluginBridgeObserver
	policy               func() core.EgressPolicy
	allowPrivateUpstream bool
	client               *http.Client
}

// EndpointOptions configures a standalone or router-managed Endpoint.
type EndpointOptions struct {
	PluginKey            string
	Transport            *pluginv1.UpstreamTransport
	Observer             core.PluginBridgeObserver
	Policy               func() core.EgressPolicy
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
	return &Endpoint{
		pluginKey:            opts.PluginKey,
		network:              network,
		addr:                 addr,
		token:                token,
		zstd:                 zc,
		observer:             opts.Observer,
		policy:               opts.Policy,
		allowPrivateUpstream: opts.AllowPrivateUpstream,
		client:               execfetch.NoRedirects(&http.Client{Transport: tr}),
	}, nil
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

// RoundTrip implements http.RoundTripper.
func (rt *RoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.URL == nil {
		return nil, fmt.Errorf("%s transport: nil request URL", rt.ep.pluginKey)
	}

	// Check egress policy ("the way out first") before reading request body bytes.
	finishBridge := func(error, int64, int64) {}
	if rt.ep.observer != nil {
		var pol core.EgressPolicy
		if rt.ep.policy != nil {
			pol = rt.ep.policy()
		}
		var err error
		finishBridge, err = rt.ep.observer.OpenBridge(
			req.Context(),
			rt.ep.pluginKey,
			pol,
			req.URL.Scheme,
			req.URL.Hostname(),
			targetPort(req.URL),
			rt.proxyURL != "",
			rt.ep.allowPrivateUpstream,
		)
		if err != nil {
			return nil, err
		}
	}

	var rawBody []byte
	if req.Body != nil && req.Body != http.NoBody {
		var err error
		rawBody, err = io.ReadAll(req.Body)
		if err != nil {
			finishBridge(err, 0, 0)
			return nil, fmt.Errorf("read request body: %w", err)
		}
	}

	callerHadAcceptEncoding := req.Header.Get("Accept-Encoding") != ""
	headers := headerPairs(req.Header)

	bodyToSend := rawBody
	if rt.ep.zstd.shouldCompress(req, rawBody) {
		bodyToSend = rt.ep.zstd.compress(rawBody)
		headers = append(headers, [2]string{"Content-Encoding", "zstd"})
	}
	bytesOut := int64(len(bodyToSend))

	spec := httpRequestSpec{
		Method:            req.Method,
		URL:               req.URL.String(),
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

	metaHeader, err := encodeBridgeMeta(spec)
	if err != nil {
		finishBridge(err, 0, 0)
		return nil, err
	}

	// Isolate local bridge httptrace so writing to the local socket does not
	// prematurely mark unsafeTransport before the helper connects upstream.
	loopCtx, loopCancel := detachTraceContext(req.Context())
	bridgeResp, err := rt.sendBridgeHTTP(loopCtx, metaHeader, bodyToSend)
	if err != nil && rt.ep.network == "unix" && req.Context().Err() == nil && isLocalDialError(err) {
		loopCancel()
		if sleepErr := sleepContext(req.Context(), unixRespawnRetryDelay); sleepErr == nil {
			loopCtx, loopCancel = detachTraceContext(req.Context())
			bridgeResp, err = rt.sendBridgeHTTP(loopCtx, metaHeader, bodyToSend)
		}
	}
	if err != nil {
		loopCancel()
		if req.Context().Err() != nil {
			cause := context.Cause(req.Context())
			finishBridge(cause, 0, 0)
			return nil, cause
		}
		finishBridge(err, 0, 0)
		return nil, err
	}

	if errText := bridgeResp.Header.Get(headerBridgeErr); errText != "" {
		_ = bridgeResp.Body.Close()
		loopCancel()
		bErr := errors.New(errText)
		sentBytes := bytesOut
		if isPreWriteBridgeError(errText) {
			sentBytes = 0
		} else {
			notifyWroteRequest(req.Context(), bErr)
		}
		finishBridge(bErr, 0, sentBytes)
		return nil, bErr
	}

	notifyWroteRequest(req.Context(), nil)

	respMeta, err := decodeBridgeRespMeta(bridgeResp.Header.Get(headerBridgeResp))
	if err != nil {
		_ = bridgeResp.Body.Close()
		loopCancel()
		finishBridge(err, 0, bytesOut)
		return nil, err
	}

	upHeader := restoreHeaders(respMeta.Headers)
	tracked := &trackedBridgeBody{
		ReadCloser: bridgeResp.Body,
		bytesOut:   bytesOut,
		cancel:     loopCancel,
		finish:     finishBridge,
	}
	bodyReader := io.ReadCloser(tracked)

	uncompressed := false
	if !callerHadAcceptEncoding {
		switch strings.ToLower(strings.TrimSpace(upHeader.Get("Content-Encoding"))) {
		case "gzip":
			gz, gzErr := gzip.NewReader(tracked)
			if gzErr != nil {
				tracked.recordErr(gzErr)
				_ = tracked.Close()
				return nil, fmt.Errorf("gzip response reader: %w", gzErr)
			}
			bodyReader = &decodedBodyReader{
				Reader:  gz,
				tracked: tracked,
				closeFn: func() error {
					_ = gz.Close()
					return tracked.Close()
				},
			}
			upHeader.Del("Content-Encoding")
			upHeader.Del("Content-Length")
			uncompressed = true
		case "zstd":
			zr, zsErr := zstd.NewReader(tracked)
			if zsErr != nil {
				tracked.recordErr(zsErr)
				_ = tracked.Close()
				return nil, fmt.Errorf("zstd response reader: %w", zsErr)
			}
			bodyReader = &decodedBodyReader{
				Reader:  zr,
				tracked: tracked,
				closeFn: func() error {
					zr.Close()
					return tracked.Close()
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

	statusText := http.StatusText(respMeta.Status)
	statusLine := strconv.Itoa(respMeta.Status)
	if statusText != "" {
		statusLine += " " + statusText
	}
	proto, protoMajor, protoMinor := parseHTTPVersion(respMeta.Version)
	return &http.Response{
		Status:        statusLine,
		StatusCode:    respMeta.Status,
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

func (rt *RoundTripper) sendBridgeHTTP(ctx context.Context, metaHeader string, body []byte) (*http.Response, error) {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://plugin-bridge/http", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set(headerBridgeTok, rt.ep.token)
	hreq.Header.Set(headerBridgeMeta, metaHeader)
	return rt.ep.client.Do(hreq)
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

func targetPort(u *url.URL) int {
	if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 {
		return p
	}
	if strings.EqualFold(u.Scheme, "http") {
		return 80
	}
	return 443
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

func headerPairs(h http.Header) [][2]string {
	if len(h) == 0 {
		return nil
	}
	out := make([][2]string, 0, len(h))
	for name, vals := range h {
		switch strings.ToLower(name) {
		case "content-length", "transfer-encoding":
			continue
		}
		for _, v := range vals {
			out = append(out, [2]string{name, v})
		}
	}
	return out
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

type trackedBridgeBody struct {
	io.ReadCloser
	bytesIn  atomic.Int64
	bytesOut int64
	readErr  atomic.Value
	cancel   context.CancelFunc
	finish   func(err error, bytesIn, bytesOut int64)
	once     sync.Once
}

func (b *trackedBridgeBody) recordErr(err error) {
	if err != nil && !errors.Is(err, io.EOF) {
		b.readErr.CompareAndSwap(nil, err)
	}
}

func (b *trackedBridgeBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.bytesIn.Add(int64(n))
	}
	if err != nil && !errors.Is(err, io.EOF) {
		b.recordErr(err)
		b.complete()
	}
	return n, err
}

func (b *trackedBridgeBody) Close() error {
	err := b.ReadCloser.Close()
	b.complete()
	return err
}

func (b *trackedBridgeBody) complete() {
	b.once.Do(func() {
		var rErr error
		if v := b.readErr.Load(); v != nil {
			rErr = v.(error)
		}
		if b.finish != nil {
			b.finish(rErr, b.bytesIn.Load(), b.bytesOut)
		}
		if b.cancel != nil {
			b.cancel()
		}
	})
}

type decodedBodyReader struct {
	io.Reader
	tracked *trackedBridgeBody
	closeFn func() error
	once    sync.Once
	err     error
}

func (d *decodedBodyReader) Read(p []byte) (int, error) {
	n, err := d.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		d.tracked.recordErr(err)
	}
	return n, err
}

func (d *decodedBodyReader) Close() error {
	d.once.Do(func() {
		d.err = d.closeFn()
	})
	return d.err
}
