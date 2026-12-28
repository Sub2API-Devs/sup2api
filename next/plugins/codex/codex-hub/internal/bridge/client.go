package bridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

var respawnDelays = [...]time.Duration{50 * time.Millisecond, 150 * time.Millisecond, 300 * time.Millisecond}

// Client supervises sub2api-codex-cli (or DirectHTTPClient fallback) and executes
// outbound HTTP SSE and WebSocket requests with per-account cookie/proxy isolation.
type Client struct {
	cfg          Config
	mode         Mode
	log          *slog.Logger
	sup          *supervisor
	staticEP     *endpointDesc
	bridgeHTTP   *http.Client
	direct       *DirectHTTPClient
	onStdoutLine atomic.Pointer[func([]byte)]
	closeOnce    sync.Once
	closeErr     error
}

// Start resolves and spawns sub2api-codex-cli (or falls back to DirectHTTPClient when allowed).
func Start(ctx context.Context, cfg Config) (*Client, error) {
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if cfg.ForceDirect {
		return newDirectBridgeClient(cfg, log), nil
	}
	if cfg.UpstreamTransport != nil {
		return newStaticBridgeClient(cfg, cfg.UpstreamTransport, log)
	}

	binPath, err := ResolveBinary(cfg.CLIBin, cfg.SearchRoot)
	if err != nil {
		explicit := strings.TrimSpace(cfg.CLIBin) != "" || strings.TrimSpace(os.Getenv(CLIBinEnv)) != ""
		if cfg.AllowDirectFallback && !explicit && errors.Is(err, ErrBinaryNotFound) {
			log.Info("sub2api-codex-cli binary not found; falling back to DirectHTTPClient")
			return newDirectBridgeClient(cfg, log), nil
		}
		return nil, err
	}

	sup, err := startSupervisor(ctx, binPath, cfg, log)
	if err != nil {
		return nil, err
	}
	c := &Client{
		cfg:  cfg,
		mode: ModeCLI,
		log:  log,
		sup:  sup,
	}
	c.SetOnStdoutLine(cfg.OnStdoutLine)
	c.bridgeHTTP = newBridgeLoopbackHTTPClient(c.currentEndpoint)
	return c, nil
}

func newDirectBridgeClient(cfg Config, log *slog.Logger) *Client {
	c := &Client{
		cfg:    cfg,
		mode:   ModeDirect,
		log:    log,
		direct: newDirectHTTPClient(cfg.DirectTransport, cfg.AllowPrivate, cfg.AllowPrivateProxy),
	}
	c.SetOnStdoutLine(cfg.OnStdoutLine)
	return c
}

func newStaticBridgeClient(cfg Config, ut *pluginv1.UpstreamTransport, log *slog.Logger) (*Client, error) {
	network := strings.ToLower(strings.TrimSpace(ut.GetNetwork()))
	if network != "unix" && network != "tcp" {
		return nil, fmt.Errorf("unsupported upstream transport network %q", ut.GetNetwork())
	}
	addr := strings.TrimSpace(ut.GetAddress())
	token := strings.TrimSpace(ut.GetToken())
	if addr == "" || token == "" {
		return nil, errors.New("upstream transport requires non-empty address and token")
	}
	ep := &endpointDesc{network: network, addr: addr, token: token}
	c := &Client{
		cfg:      cfg,
		mode:     ModeCLI,
		log:      log,
		staticEP: ep,
	}
	c.SetOnStdoutLine(cfg.OnStdoutLine)
	c.bridgeHTTP = newBridgeLoopbackHTTPClient(c.currentEndpoint)
	return c, nil
}

// SetOnStdoutLine atomically installs or replaces the NDJSON wire_tap stdout line callback.
func (c *Client) SetOnStdoutLine(fn func([]byte)) {
	if c == nil {
		return
	}
	if fn == nil {
		c.onStdoutLine.Store(nil)
	} else {
		c.onStdoutLine.Store(&fn)
	}
	if c.sup != nil {
		c.sup.setOnStdoutLine(fn)
	}
}

// OnStdoutLine returns the currently installed stdout line callback, if any.
func (c *Client) OnStdoutLine() func([]byte) {
	if c == nil {
		return nil
	}
	if fnPtr := c.onStdoutLine.Load(); fnPtr != nil {
		return *fnPtr
	}
	return nil
}

func newBridgeLoopbackHTTPClient(resolveEP func() (*endpointDesc, error)) *http.Client {
	var dialer net.Dialer
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			ep, err := resolveEP()
			if err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, ep.network, ep.addr)
		},
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   256,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
		ExpectContinueTimeout: 0,
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (c *Client) currentEndpoint() (*endpointDesc, error) {
	if c == nil {
		return nil, errors.New("nil bridge client")
	}
	if c.staticEP != nil {
		return c.staticEP, nil
	}
	if ep := c.sup.currentEndpoint(); ep != nil && ep.addr != "" {
		return ep, nil
	}
	return nil, fmt.Errorf("%w: sub2api-codex-cli endpoint unavailable", ErrLocalTransport)
}

// Mode returns ModeCLI or ModeDirect.
func (c *Client) Mode() Mode {
	if c == nil {
		return ModeDirect
	}
	return c.mode
}

// BridgeActive reports whether outbound traffic runs through sub2api-codex-cli (ModeCLI).
func (c *Client) BridgeActive() bool {
	return c != nil && c.mode == ModeCLI
}

// Health returns the current transport mode and subprocess health status.
func (c *Client) Health() HealthStatus {
	if c == nil {
		return HealthStatus{Healthy: false, Mode: ModeDirect, Message: "nil bridge client"}
	}
	if c.mode == ModeDirect {
		return HealthStatus{Healthy: true, Mode: ModeDirect}
	}
	if c.staticEP != nil {
		return HealthStatus{Healthy: true, Mode: ModeCLI}
	}
	return c.sup.health()
}

// Close shuts down the supervised helper subprocess and idle HTTP connections.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		if c.bridgeHTTP != nil {
			c.bridgeHTTP.CloseIdleConnections()
		}
		var err1, err2 error
		if c.sup != nil {
			err1 = c.sup.close()
		}
		if c.direct != nil {
			err2 = c.direct.close()
		}
		c.closeErr = errors.Join(err1, err2)
	})
	return c.closeErr
}

// DoHTTP executes an outbound HTTP request and returns a streaming *http.Response
// without buffering SSE or large bodies in memory.
func (c *Client) DoHTTP(ctx context.Context, spec CallSpec) (*http.Response, error) {
	if c == nil {
		return nil, errors.New("nil bridge client")
	}
	if strings.TrimSpace(spec.URL) == "" {
		return nil, errors.New("empty request URL")
	}
	if c.mode == ModeDirect {
		return c.direct.doHTTP(ctx, spec)
	}
	return c.doBridgeHTTP(ctx, spec)
}

// doBridgeHTTP forwards plain uncompressed JSON bodies to sub2api-codex-cli with
// reqSpec.CompressZstd set so Rust performs SipHash-1-3 client_metadata shuffling
// and native C libzstd compression.
func (c *Client) doBridgeHTTP(ctx context.Context, spec CallSpec) (*http.Response, error) {
	method := strings.TrimSpace(spec.Method)
	if method == "" {
		method = http.MethodGet
	}
	headers := collectSpecHeaders(spec.Headers, spec.HeaderPairs, httpOwned)
	hadAcceptEncoding := strings.TrimSpace(lookupPairCI(headers, "accept-encoding")) != ""
	ct := lookupPairCI(headers, "content-type")
	ce := lookupPairCI(headers, "content-encoding")

	reqSpec := c.buildRequestSpec(method, spec.URL, headers, spec.AccountID, spec.ProxyURL, spec.CookieScope, spec.Ephemeral, spec.FollowRedirects)
	reqSpec.CompressZstd = ShouldCompressZstd(method, spec.URL, ct, ce, spec.Body)
	metaHeader, err := encodeBridgeMeta(reqSpec)
	if err != nil {
		return nil, err
	}

	bridgeResp, cancel, err := c.sendToBridge(ctx, func(reqCtx context.Context, token string) (*http.Request, error) {
		hreq, rErr := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://plugin-bridge/http", bytes.NewReader(spec.Body))
		if rErr != nil {
			return nil, rErr
		}
		hreq.Header.Set(HeaderBridgeToken, token)
		hreq.Header.Set(HeaderBridgeMeta, metaHeader)
		return hreq, nil
	})
	if err != nil {
		return nil, err
	}

	if errText := bridgeResp.Header.Get(HeaderBridgeError); errText != "" {
		_ = bridgeResp.Body.Close()
		cancel()
		return nil, classifyBridgeError(errText)
	}

	respMeta, err := decodeBridgeRespMeta(bridgeResp.Header.Get(HeaderBridgeResp))
	if err != nil {
		_ = bridgeResp.Body.Close()
		cancel()
		return nil, err
	}

	decode := !hadAcceptEncoding
	if spec.DecodeBody != nil {
		decode = *spec.DecodeBody
	}
	origReq, _ := http.NewRequestWithContext(ctx, method, spec.URL, nil)
	return buildUpstreamResponse(origReq, respMeta, bridgeResp.Body, cancel, decode)
}

func (c *Client) sendToBridge(
	parentCtx context.Context,
	build func(ctx context.Context, token string) (*http.Request, error),
) (*http.Response, context.CancelFunc, error) {
	doOnce := func() (*http.Response, context.CancelFunc, error) {
		ep, err := c.currentEndpoint()
		if err != nil {
			return nil, nil, err
		}
		ctx, cancel := detachCancelContext(parentCtx)
		hreq, err := build(ctx, ep.token)
		if err != nil {
			cancel()
			return nil, nil, err
		}
		resp, err := c.bridgeHTTP.Do(hreq)
		if err != nil {
			cancel()
			return nil, nil, err
		}
		return resp, cancel, nil
	}

	resp, cancel, err := doOnce()
	if c.sup != nil {
		resp, cancel, err = c.retryRespawnDial(parentCtx, resp, cancel, err, doOnce)
	}
	if err != nil {
		if parentCtx.Err() != nil {
			return nil, nil, context.Cause(parentCtx)
		}
		if isLocalDialError(err) {
			return nil, nil, fmt.Errorf("%w: %w", ErrLocalTransport, err)
		}
		return nil, nil, err
	}
	return resp, cancel, nil
}

func (c *Client) retryRespawnDial(
	parentCtx context.Context,
	resp *http.Response,
	cancel context.CancelFunc,
	err error,
	doOnce func() (*http.Response, context.CancelFunc, error),
) (*http.Response, context.CancelFunc, error) {
	for _, delay := range respawnDelays {
		if err == nil || parentCtx.Err() != nil || !isLocalDialError(err) {
			break
		}
		if !sleepCtx(parentCtx, delay) {
			break
		}
		resp, cancel, err = doOnce()
	}
	return resp, cancel, err
}
