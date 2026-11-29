// Package clitransport supervises official-aligned local Rust transport helper
// processes (such as `sub2api-codex-cli`) over authenticated loopback HTTP and
// WebSocket bridges, providing per-account connection pool and cookie
// isolation, zstd request compression, and transparent response decompression.
package clitransport

import (
	"bufio"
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
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
)

const (
	headerBridgeTok  = "X-Sub2api-Bridge-Token"
	headerBridgeMeta = "X-Sub2api-Bridge-Meta"
	headerBridgeResp = "X-Sub2api-Bridge-Resp"
	headerBridgeErr  = "X-Sub2api-Bridge-Error"

	startupTimeout = 10 * time.Second
)

// baseInheritedEnv lists the OS and TLS environment variables safe for a
// managed Rust transport subprocess to inherit. Core secrets (such as
// SUB2API_MASTER_KEY, DATABASE_URL, REDIS_URL) are never passed down.
var baseInheritedEnv = []string{
	"PATH", "PATHEXT", "HOME", "USER", "USERPROFILE",
	"APPDATA", "LOCALAPPDATA", "SYSTEMROOT", "WINDIR", "COMSPEC",
	"TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "TZ",
	"SSL_CERT_FILE", "SSL_CERT_DIR",
}

// Config parameterizes a CLI transport bridge manager for one plugin.
type Config struct {
	PluginKey            string
	Label                string
	BinaryName           string
	CargoDir             string
	EnvBinaryPath        string
	ReadBinaryEnv        func() string
	BridgeTokenEnv       string
	ExtraInheritedEnv    []string
	BinaryPath           string
	AllowPrivateUpstream bool
	EnableWebSocket      bool
	ShouldCompressZstd   func(req *http.Request, body []byte) bool
	ZstdWindowSize       int
	Logger               *slog.Logger
}

// Manager lazily spawns and supervises a local `<binary> serve` child process
// and exposes HTTP and optional WebSocket transports over it.
type Manager struct {
	cfg            Config
	log            *slog.Logger
	loopbackClient *http.Client
	encPool        sync.Pool

	mu     sync.Mutex
	closed bool
	proc   *bridgeProc
}

type bridgeProc struct {
	addr   string
	token  string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	done   chan struct{}
	exited atomic.Bool
}

type readyBanner struct {
	Addr    string `json:"addr"`
	Version string `json:"version"`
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

type wsConnectSpec struct {
	URL               string      `json:"url"`
	Headers           [][2]string `json:"headers,omitempty"`
	Proxy             *string     `json:"proxy,omitempty"`
	AllowPrivate      bool        `json:"allow_private"`
	AllowPrivateProxy bool        `json:"allow_private_proxy,omitempty"`
	CookieScope       *string     `json:"cookie_scope,omitempty"`
	Ephemeral         bool        `json:"ephemeral,omitempty"`
}

type httpResponseMeta struct {
	Status  int         `json:"status"`
	Version string      `json:"version,omitempty"`
	Headers [][2]string `json:"headers"`
}

// New constructs a lazy CLI transport manager. No child process is started
// until an outbound call for cfg.PluginKey is actually made.
func New(cfg Config) *Manager {
	if cfg.Label == "" {
		cfg.Label = cfg.PluginKey
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	tr := &http.Transport{
		Proxy:                 nil,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   256,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
		ExpectContinueTimeout: 0,
	}
	return &Manager{
		cfg:            cfg,
		log:            log,
		loopbackClient: execfetch.NoRedirects(&http.Client{Transport: tr}),
		encPool: sync.Pool{
			New: func() any {
				opts := []zstd.EOption{
					zstd.WithEncoderLevel(zstd.SpeedDefault),
					zstd.WithEncoderCRC(false),
					zstd.WithSingleSegment(false),
				}
				if cfg.ZstdWindowSize > 0 {
					opts = append(opts, zstd.WithWindowSize(cfg.ZstdWindowSize))
				}
				enc, err := zstd.NewWriter(nil, opts...)
				if err != nil {
					panic(err)
				}
				return enc
			},
		},
	}
}

// PluginKey returns the plugin key owned by this manager.
func (m *Manager) PluginKey() string { return m.cfg.PluginKey }

// ResolveBinary locates a CLI transport executable using explicit path,
// environment override, sibling of current executable, PATH, or workspace
// Cargo target directories. Explicit or env overrides fail fast when missing.
func ResolveBinary(label, binaryName, cargoDir, envVar, envValue, explicit string) (string, error) {
	p := strings.TrimSpace(explicit)
	if p == "" {
		p = strings.TrimSpace(envValue)
	}
	if p == "" && envVar != "" {
		p = strings.TrimSpace(os.Getenv(envVar))
	}
	if p != "" {
		info, err := os.Stat(p)
		if err != nil {
			return "", fmt.Errorf("%s transport binary %q (%s): %w", label, p, envVar, err)
		}
		if info.IsDir() {
			return "", fmt.Errorf("%s transport binary %q (%s) is a directory", label, p, envVar)
		}
		return p, nil
	}

	binName := binaryName
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(binName), ".exe") {
		binName += ".exe"
	}

	if exe, err := os.Executable(); err == nil && exe != "" {
		sibling := filepath.Join(filepath.Dir(exe), binName)
		if isRegularFile(sibling) {
			return sibling, nil
		}
	}
	if found, err := exec.LookPath(binName); err == nil && found != "" {
		return found, nil
	}
	if cargoDir != "" {
		if _, srcFile, _, ok := runtime.Caller(0); ok {
			nextRoot := filepath.Clean(filepath.Join(filepath.Dir(srcFile), "..", "..", ".."))
			for _, profile := range []string{"release", "debug"} {
				cand := filepath.Join(nextRoot, cargoDir, "target", profile, binName)
				if isRegularFile(cand) {
					return cand, nil
				}
			}
		}
	}
	return "", fmt.Errorf("%s transport binary %q not found (set %s or install alongside sub2api)", label, binName, envVar)
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// WrapEgress implements core.PluginEgress for m.cfg.PluginKey.
func (m *Manager) WrapEgress(pluginKey string, eg core.Egress) core.Egress {
	if pluginKey != m.cfg.PluginKey || eg.Client == nil {
		return eg
	}
	if eg.Proxied && eg.Proxy == nil {
		return eg
	}
	wrapped := *eg.Client
	wrapped.Transport = m.RoundTripperForAccount(eg.Proxy, eg.AccountID)
	eg.Client = &wrapped
	return eg
}

// RoundTripper returns an unauthenticated/ephemeral http.RoundTripper.
func (m *Manager) RoundTripper(proxy *core.ProxyRef) http.RoundTripper {
	return m.RoundTripperForAccount(proxy, 0)
}

// RoundTripperForAccount returns an http.RoundTripper scoped to accountID
// (when > 0) or isolated in a one-off ephemeral scope (when <= 0).
func (m *Manager) RoundTripperForAccount(proxy *core.ProxyRef, accountID int64) http.RoundTripper {
	scope, ephemeral := accountScope(accountID)
	return &RoundTripper{
		mgr:               m,
		proxyURL:          formatProxyURL(proxy),
		allowPrivateProxy: proxy != nil && proxy.AllowPrivate,
		cookieScope:       scope,
		ephemeral:         ephemeral,
	}
}

// CompressZstd compresses plain as a streaming Zstandard frame at SpeedDefault
// (level 3, Single_Segment=0, Content_Checksum=0), matching libzstd
// `zstd::stream::encode_all(..., 3)` in official Rust clients.
func (m *Manager) CompressZstd(plain []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(plain)/2 + 64)
	enc := m.encPool.Get().(*zstd.Encoder)
	enc.Reset(&buf)
	_, _ = enc.Write(plain)
	_ = enc.Close()
	m.encPool.Put(enc)
	return buf.Bytes()
}

// StopActiveProcess stops the currently running child process (if any) without
// closing the manager, allowing subsequent requests to respawn cleanly.
func (m *Manager) StopActiveProcess() bool {
	m.mu.Lock()
	p := m.proc
	m.proc = nil
	m.mu.Unlock()
	if p == nil {
		return false
	}
	stopProc(p)
	return true
}

// Close shuts down the managed child process if running.
func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	p := m.proc
	m.proc = nil
	m.mu.Unlock()

	if p != nil {
		stopProc(p)
	}
	m.loopbackClient.CloseIdleConnections()
	return nil
}

func stopProc(p *bridgeProc) {
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		<-p.done
	}
}

func (m *Manager) ensureProc(ctx context.Context) (*bridgeProc, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return nil, fmt.Errorf("%s transport manager is closed", m.cfg.Label)
	}
	if m.proc != nil && !m.proc.exited.Load() {
		return m.proc, nil
	}

	var envVal string
	if m.cfg.ReadBinaryEnv != nil {
		envVal = m.cfg.ReadBinaryEnv()
	}
	binPath, err := ResolveBinary(m.cfg.Label, m.cfg.BinaryName, m.cfg.CargoDir, m.cfg.EnvBinaryPath, envVal, m.cfg.BinaryPath)
	if err != nil {
		return nil, err
	}

	var rawTok [32]byte
	if _, err := rand.Read(rawTok[:]); err != nil {
		return nil, fmt.Errorf("generate bridge token: %w", err)
	}
	token := hex.EncodeToString(rawTok[:])

	cmd := exec.Command(binPath, "serve", "--bind", "127.0.0.1:0")
	cmd.Env = childEnvironment(os.Environ(), m.cfg.ExtraInheritedEnv, m.cfg.BridgeTokenEnv, token)

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open %s bridge stdin: %w", m.cfg.Label, err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return nil, fmt.Errorf("open %s bridge stdout: %w", m.cfg.Label, err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		return nil, fmt.Errorf("open %s bridge stderr: %w", m.cfg.Label, err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
		return nil, fmt.Errorf("start %s bridge %q: %w", m.cfg.Label, binPath, err)
	}

	p := &bridgeProc{
		token: token,
		cmd:   cmd,
		stdin: stdinPipe,
		done:  make(chan struct{}),
	}

	go func() {
		scanner := bufio.NewScanner(stderrPipe)
		for scanner.Scan() {
			m.log.Debug(m.cfg.BinaryName+" stderr", "line", scanner.Text())
		}
	}()

	type bannerRes struct {
		banner readyBanner
		err    error
	}
	ch := make(chan bannerRes, 1)
	go func() {
		br := bufio.NewReader(stdoutPipe)
		line, readErr := br.ReadBytes('\n')
		if readErr != nil {
			ch <- bannerRes{err: fmt.Errorf("read %s bridge ready banner: %w", m.cfg.Label, readErr)}
			return
		}
		var b readyBanner
		if jsonErr := json.Unmarshal(bytes.TrimSpace(line), &b); jsonErr != nil {
			ch <- bannerRes{err: fmt.Errorf("parse %s bridge ready banner: %w", m.cfg.Label, jsonErr)}
			return
		}
		if b.Addr == "" {
			ch <- bannerRes{err: fmt.Errorf("%s bridge returned empty listen address", m.cfg.Label)}
			return
		}
		ch <- bannerRes{banner: b}
		_, _ = io.Copy(io.Discard, br)
	}()

	go func() {
		_ = cmd.Wait()
		p.exited.Store(true)
		close(p.done)
		m.mu.Lock()
		if m.proc == p {
			m.proc = nil
		}
		m.mu.Unlock()
	}()

	timer := time.NewTimer(startupTimeout)
	defer timer.Stop()

	select {
	case res := <-ch:
		if res.err != nil {
			stopProc(p)
			return nil, res.err
		}
		p.addr = res.banner.Addr
		m.proc = p
		m.log.Info(m.cfg.Label+" transport bridge started", "addr", p.addr, "version", res.banner.Version)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return p, nil
	case <-timer.C:
		stopProc(p)
		return nil, fmt.Errorf("timed out waiting for %s ready banner", m.cfg.BinaryName)
	}
}

func childEnvironment(hostEnv, extraKeys []string, tokenKey, tokenVal string) []string {
	allowed := make(map[string]struct{}, len(baseInheritedEnv)+len(extraKeys))
	for _, k := range baseInheritedEnv {
		allowed[strings.ToUpper(k)] = struct{}{}
	}
	for _, k := range extraKeys {
		allowed[strings.ToUpper(k)] = struct{}{}
	}
	tokenUpper := strings.ToUpper(tokenKey)
	out := make([]string, 0, len(allowed)+1)
	for _, kv := range hostEnv {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if upper == tokenUpper {
			continue
		}
		if _, keep := allowed[upper]; keep {
			out = append(out, kv)
		}
	}
	if tokenKey != "" {
		out = append(out, tokenKey+"="+tokenVal)
	}
	return out
}

func accountScope(accountID int64) (scope string, ephemeral bool) {
	if accountID > 0 {
		return "account:" + strconv.FormatInt(accountID, 10), false
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	return "ephemeral:" + hex.EncodeToString(rnd[:]), true
}

// RoundTripper executes HTTP requests through a managed CLI bridge process.
type RoundTripper struct {
	mgr               *Manager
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
		return nil, fmt.Errorf("%s transport: nil request URL", rt.mgr.cfg.Label)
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
	headers := headerPairs(req.Header)

	bodyToSend := rawBody
	if rt.mgr.cfg.ShouldCompressZstd != nil && rt.mgr.cfg.ShouldCompressZstd(req, rawBody) {
		bodyToSend = rt.mgr.CompressZstd(rawBody)
		headers = append(headers, [2]string{"Content-Encoding", "zstd"})
	}

	spec := httpRequestSpec{
		Method:            req.Method,
		URL:               req.URL.String(),
		Headers:           headers,
		FollowRedirects:   false,
		AllowPrivate:      rt.mgr.cfg.AllowPrivateUpstream,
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
		return nil, err
	}

	proc, err := rt.mgr.ensureProc(req.Context())
	if err != nil {
		return nil, err
	}

	// Isolate loopback httptrace so Go's loopback write does not prematurely mark
	// unsafeTransport before the Rust transport connects to the real upstream.
	loopCtx, loopCancel := detachTraceContext(req.Context())
	bridgeResp, err := rt.sendLoopbackHTTP(loopCtx, proc, metaHeader, bodyToSend)
	if err != nil && proc.exited.Load() && req.Context().Err() == nil {
		loopCancel()
		proc, err = rt.mgr.ensureProc(req.Context())
		if err != nil {
			return nil, err
		}
		loopCtx, loopCancel = detachTraceContext(req.Context())
		bridgeResp, err = rt.sendLoopbackHTTP(loopCtx, proc, metaHeader, bodyToSend)
	}
	if err != nil {
		loopCancel()
		if req.Context().Err() != nil {
			return nil, context.Cause(req.Context())
		}
		return nil, err
	}

	if errText := bridgeResp.Header.Get(headerBridgeErr); errText != "" {
		_ = bridgeResp.Body.Close()
		loopCancel()
		if !isPreWriteBridgeError(errText) {
			notifyWroteRequest(req.Context(), errors.New(errText))
		}
		return nil, errors.New(errText)
	}

	notifyWroteRequest(req.Context(), nil)

	respMeta, err := decodeBridgeRespMeta(bridgeResp.Header.Get(headerBridgeResp))
	if err != nil {
		_ = bridgeResp.Body.Close()
		loopCancel()
		return nil, err
	}

	upHeader := restoreHeaders(respMeta.Headers)
	bodyReader := io.ReadCloser(&cancelOnCloseBody{ReadCloser: bridgeResp.Body, cancel: loopCancel})

	uncompressed := false
	if !callerHadAcceptEncoding {
		switch strings.ToLower(strings.TrimSpace(upHeader.Get("Content-Encoding"))) {
		case "gzip":
			rawReader := bodyReader
			gz, gzErr := gzip.NewReader(rawReader)
			if gzErr != nil {
				_ = rawReader.Close()
				return nil, fmt.Errorf("gzip response reader: %w", gzErr)
			}
			bodyReader = &chainedCloser{Reader: gz, closeFn: func() error {
				_ = gz.Close()
				return rawReader.Close()
			}}
			upHeader.Del("Content-Encoding")
			upHeader.Del("Content-Length")
			uncompressed = true
		case "zstd":
			rawReader := bodyReader
			zr, zsErr := zstd.NewReader(rawReader)
			if zsErr != nil {
				_ = rawReader.Close()
				return nil, fmt.Errorf("zstd response reader: %w", zsErr)
			}
			bodyReader = &chainedCloser{Reader: zr, closeFn: func() error {
				zr.Close()
				return rawReader.Close()
			}}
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

func (rt *RoundTripper) sendLoopbackHTTP(ctx context.Context, proc *bridgeProc, metaHeader string, body []byte) (*http.Response, error) {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+proc.addr+"/http", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set(headerBridgeTok, proc.token)
	hreq.Header.Set(headerBridgeMeta, metaHeader)
	return rt.mgr.loopbackClient.Do(hreq)
}

// DialWebSocket opens an upstream WebSocket connection through the managed CLI
// bridge when WebSocket support is enabled for m.cfg.PluginKey.
func (m *Manager) DialWebSocket(
	ctx context.Context,
	pluginKey, targetURL string,
	header http.Header,
	eg core.Egress,
) (*websocket.Conn, *http.Response, bool, error) {
	if !m.cfg.EnableWebSocket || pluginKey != m.cfg.PluginKey {
		return nil, nil, false, nil
	}

	scope, ephemeral := accountScope(eg.AccountID)
	spec := wsConnectSpec{
		URL:               normalizeWSURL(targetURL),
		Headers:           headerPairs(header),
		AllowPrivate:      m.cfg.AllowPrivateUpstream,
		AllowPrivateProxy: eg.Proxy != nil && eg.Proxy.AllowPrivate,
		CookieScope:       &scope,
		Ephemeral:         ephemeral,
	}
	if p := formatProxyURL(eg.Proxy); p != "" {
		spec.Proxy = &p
	}
	metaHeader, err := encodeBridgeMeta(spec)
	if err != nil {
		return nil, nil, true, err
	}

	proc, err := m.ensureProc(ctx)
	if err != nil {
		return nil, nil, true, err
	}

	conn, bridgeResp, err := m.dialLoopbackWS(ctx, proc, metaHeader)
	if err != nil && bridgeResp == nil && proc.exited.Load() && ctx.Err() == nil {
		proc, err = m.ensureProc(ctx)
		if err != nil {
			return nil, nil, true, err
		}
		conn, bridgeResp, err = m.dialLoopbackWS(ctx, proc, metaHeader)
	}

	if err == nil {
		var upResp *http.Response
		if bridgeResp != nil {
			if meta, mErr := decodeBridgeRespMeta(bridgeResp.Header.Get(headerBridgeResp)); mErr == nil {
				upResp = &http.Response{
					StatusCode: meta.Status,
					Header:     restoreHeaders(meta.Headers),
					Body:       http.NoBody,
				}
			} else {
				upResp = bridgeResp
			}
		}
		return conn, upResp, true, nil
	}

	if bridgeResp != nil {
		if errText := bridgeResp.Header.Get(headerBridgeErr); errText != "" {
			if bridgeResp.Body != nil {
				_ = bridgeResp.Body.Close()
			}
			return nil, nil, true, errors.New(errText)
		}
		if rawMeta := bridgeResp.Header.Get(headerBridgeResp); rawMeta != "" {
			if meta, mErr := decodeBridgeRespMeta(rawMeta); mErr == nil {
				upResp := &http.Response{
					StatusCode: meta.Status,
					Header:     restoreHeaders(meta.Headers),
					Body:       bridgeResp.Body,
				}
				return nil, upResp, true, err
			}
		}
	}
	return nil, nil, true, err
}

func normalizeWSURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	}
	return u.String()
}

func (m *Manager) dialLoopbackWS(ctx context.Context, proc *bridgeProc, metaHeader string) (*websocket.Conn, *http.Response, error) {
	hdr := http.Header{}
	hdr.Set(headerBridgeTok, proc.token)
	hdr.Set(headerBridgeMeta, metaHeader)
	return websocket.Dial(ctx, "ws://"+proc.addr+"/ws", &websocket.DialOptions{
		HTTPClient:      m.loopbackClient,
		HTTPHeader:      hdr,
		CompressionMode: websocket.CompressionDisabled,
	})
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

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.cancel)
	return err
}

type chainedCloser struct {
	io.Reader
	closeFn func() error
	once    sync.Once
	err     error
}

func (c *chainedCloser) Close() error {
	c.once.Do(func() {
		c.err = c.closeFn()
	})
	return c.err
}
