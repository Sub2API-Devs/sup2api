package clitransport

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

func startMockBridgeServer(t *testing.T, token string, handler func(spec httpRequestSpec, body []byte, w http.ResponseWriter)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get(headerBridgeTok) != token {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			rawMeta, err := base64.RawURLEncoding.DecodeString(r.Header.Get(headerBridgeMeta))
			if err != nil {
				w.Header().Set(headerBridgeErr, "bad meta")
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			var spec httpRequestSpec
			if err := json.Unmarshal(rawMeta, &spec); err != nil {
				w.Header().Set(headerBridgeErr, "bad spec json")
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			body, _ := io.ReadAll(r.Body)
			handler(spec, body, w)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func TestRouterRoundTripZstdAndProxyPropagation(t *testing.T) {
	router := NewRouter(true)
	t.Cleanup(func() { _ = router.Close() })

	var gotSpec httpRequestSpec
	var gotPlain []byte

	addr := startMockBridgeServer(t, "secret-tok", func(spec httpRequestSpec, body []byte, w http.ResponseWriter) {
		gotSpec = spec
		zr, err := zstd.NewReader(bytes.NewReader(body))
		if err != nil {
			w.Header().Set(headerBridgeErr, "zstd decode: "+err.Error())
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer zr.Close()
		gotPlain, _ = io.ReadAll(zr)

		var gzBuf bytes.Buffer
		gz := gzip.NewWriter(&gzBuf)
		_, _ = gz.Write([]byte(`{"ok":true}`))
		_ = gz.Close()

		metaRaw, _ := json.Marshal(httpResponseMeta{
			Status:  http.StatusOK,
			Version: "HTTP/2.0",
			Headers: [][2]string{
				{"Content-Type", "application/json"},
				{"Content-Encoding", "gzip"},
			},
		})
		w.Header().Set(headerBridgeResp, base64.RawURLEncoding.EncodeToString(metaRaw))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(gzBuf.Bytes())
	})

	ep, err := router.Register("demo_plugin", &pluginv1.UpstreamTransport{
		Network: "tcp",
		Address: addr,
		Token:   "secret-tok",
		Zstd: &pluginv1.ZstdCompressionRule{
			Hosts:        []string{"api.example.com"},
			PathSuffixes: []string{"/v1/responses"},
			JsonOnly:     true,
			MinBytes:     16,
			WindowSize:   1 << 20,
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	eg := router.WrapEgress("demo_plugin", core.Egress{
		Client:    &http.Client{},
		AccountID: 42,
		Proxied:   true,
		Proxy:     &core.ProxyRef{Protocol: "socks5", Host: "127.0.0.1", Port: 1080, AllowPrivate: true},
	})

	payload := strings.Repeat("x", 64)
	req, err := http.NewRequest(http.MethodPost, "https://api.example.com/v1/responses", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := eg.Client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	respBody, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(respBody) != `{"ok":true}` {
		t.Fatalf("unexpected response body %q", respBody)
	}
	if resp.Proto != "HTTP/2.0" || !resp.Uncompressed {
		t.Fatalf("unexpected proto=%q uncompressed=%v", resp.Proto, resp.Uncompressed)
	}
	if string(gotPlain) != payload {
		t.Fatalf("decompressed request body mismatch: got %d bytes, want %d", len(gotPlain), len(payload))
	}
	if gotSpec.CookieScope == nil || *gotSpec.CookieScope != "account:42" || gotSpec.Ephemeral {
		t.Fatalf("unexpected cookie scope in spec: %+v", gotSpec)
	}
	if gotSpec.Proxy == nil || *gotSpec.Proxy != "socks5://127.0.0.1:1080" || !gotSpec.AllowPrivateProxy {
		t.Fatalf("unexpected proxy in spec: %+v", gotSpec)
	}

	// Unregistering an older endpoint pointer must not remove a newer registration.
	ep2, err := router.Register("demo_plugin", &pluginv1.UpstreamTransport{
		Network: "tcp",
		Address: addr,
		Token:   "secret-tok",
	})
	if err != nil {
		t.Fatalf("Register ep2: %v", err)
	}
	router.Unregister("demo_plugin", ep)
	if still := router.currentEndpoint("demo_plugin"); still != ep2 {
		t.Fatal("stale Unregister clobbered newer endpoint")
	}
	router.Unregister("demo_plugin", ep2)
}

func TestRouterStackPreservesOlderEndpointWhenNewerPreparationCancels(t *testing.T) {
	router := NewRouter(true)
	t.Cleanup(func() { _ = router.Close() })

	addr1 := startMockBridgeServer(t, "tok-v1", func(_ httpRequestSpec, _ []byte, w http.ResponseWriter) {
		metaRaw, _ := json.Marshal(httpResponseMeta{Status: http.StatusOK})
		w.Header().Set(headerBridgeResp, base64.RawURLEncoding.EncodeToString(metaRaw))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("v1"))
	})
	addr2 := startMockBridgeServer(t, "tok-v2", func(_ httpRequestSpec, _ []byte, w http.ResponseWriter) {
		metaRaw, _ := json.Marshal(httpResponseMeta{Status: http.StatusOK})
		w.Header().Set(headerBridgeResp, base64.RawURLEncoding.EncodeToString(metaRaw))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("v2"))
	})

	ep1, err := router.Register("codex", &pluginv1.UpstreamTransport{
		Network: "tcp",
		Address: addr1,
		Token:   "tok-v1",
	})
	if err != nil {
		t.Fatalf("Register v1: %v", err)
	}

	// Wrap client while v1 is active; dynamic routerRoundTripper resolves at RoundTrip time.
	eg := router.WrapEgress("codex", core.Egress{Client: &http.Client{}, AccountID: 9})

	ep2, err := router.Register("codex", &pluginv1.UpstreamTransport{
		Network: "tcp",
		Address: addr2,
		Token:   "tok-v2",
	})
	if err != nil {
		t.Fatalf("Register v2: %v", err)
	}

	// While both are registered, newest (v2) is at top of stack, and v1 remains open.
	reqV2, _ := http.NewRequest(http.MethodGet, "https://api.example.com/v1/models", nil)
	respV2, err := eg.Client.Do(reqV2)
	if err != nil {
		t.Fatalf("Do v2: %v", err)
	}
	b2, _ := io.ReadAll(respV2.Body)
	_ = respV2.Body.Close()
	if string(b2) != "v2" {
		t.Fatalf("expected v2 response, got %q", b2)
	}

	// Simulate cancelled/failed v2 PhasePreparing: Unregister(ep2) must leave ep1 intact and serving!
	router.Unregister("codex", ep2)
	if cur := router.currentEndpoint("codex"); cur != ep1 {
		t.Fatalf("expected ep1 to remain active after ep2 unregister, got %v", cur)
	}

	reqV1, _ := http.NewRequest(http.MethodGet, "https://api.example.com/v1/models", nil)
	respV1, err := eg.Client.Do(reqV1)
	if err != nil {
		t.Fatalf("Do v1 after ep2 unregister: %v", err)
	}
	b1, _ := io.ReadAll(respV1.Body)
	_ = respV1.Body.Close()
	if string(b1) != "v1" {
		t.Fatalf("expected v1 response after ep2 unregister, got %q", b1)
	}
}

func TestRouterRequiredPluginFailsClosedWithoutFallback(t *testing.T) {
	router := NewRouter(true)
	t.Cleanup(func() { _ = router.Close() })

	var directDialed bool
	directTransport := &stubRoundTripper{fn: func(_ *http.Request) (*http.Response, error) {
		directDialed = true
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("leaked"))}, nil
	}}

	// Ordinary plugin without SetRequired and without registered endpoint stays unwrapped.
	plain := router.WrapEgress("openai", core.Egress{Client: &http.Client{Transport: directTransport}, AccountID: 1})
	if plain.Client.Transport != directTransport {
		t.Fatal("ordinary plugin must remain unwrapped")
	}

	// Required CLI-bridge plugin wraps even before any endpoint is registered, and RoundTrip fails closed!
	router.SetRequired("codex", true)
	eg := router.WrapEgress("codex", core.Egress{Client: &http.Client{Transport: directTransport}, AccountID: 11})
	if eg.Client.Transport == directTransport {
		t.Fatal("required plugin must be wrapped with routerRoundTripper")
	}
	scoped, ok := eg.Client.Transport.(interface {
		CookieScope() string
		Ephemeral() bool
	})
	if !ok || scoped.CookieScope() != "account:11" || scoped.Ephemeral() {
		t.Fatalf("unexpected routerRoundTripper scope metadata: ok=%v", ok)
	}

	req, _ := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{}`))
	_, err := eg.Client.Do(req)
	if err == nil || !strings.Contains(err.Error(), "clitransport: upstream transport bridge for plugin codex is unavailable (fail-closed)") {
		t.Fatalf("expected fail-closed bridge unavailable error, got %v", err)
	}
	if directDialed {
		t.Fatal("direct Go net/http transport was dialed instead of failing closed!")
	}
	if !errors.Is(err, core.ErrUpstreamTransportLocal) {
		t.Fatalf("fail-closed is not a local transport failure: %v", err)
	}
	if !isPreWriteBridgeError(err.Error()) {
		t.Fatalf("expected fail-closed error to be classified as pre-write: %v", err)
	}

	for _, sample := range []string{
		"unsupported proxy scheme ftp",
		"build reqwest client: invalid cert",
		"unsupported http scheme ws",
		"target url missing host",
		"proxy url parse error",
		"invalid header value",
		"clitransport: upstream transport bridge for plugin codex is unavailable (fail-closed)",
	} {
		if !isPreWriteBridgeError(sample) {
			t.Fatalf("expected isPreWriteBridgeError(%q) = true", sample)
		}
	}

	// Once the plugin registers an endpoint, the already-wrapped client routes through it dynamically.
	addr := startMockBridgeServer(t, "tok", func(_ httpRequestSpec, _ []byte, w http.ResponseWriter) {
		metaRaw, _ := json.Marshal(httpResponseMeta{Status: http.StatusOK})
		w.Header().Set(headerBridgeResp, base64.RawURLEncoding.EncodeToString(metaRaw))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("via-bridge"))
	})
	ep, err := router.Register("codex", &pluginv1.UpstreamTransport{Network: "tcp", Address: addr, Token: "tok"})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	req2, _ := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{}`))
	resp2, err := eg.Client.Do(req2)
	if err != nil {
		t.Fatalf("Do after Register: %v", err)
	}
	b, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if string(b) != "via-bridge" || directDialed {
		t.Fatalf("unexpected response=%q directDialed=%v", b, directDialed)
	}

	// Unregistering (e.g. plugin crashed mid-restart) returns immediately to fail-closed!
	router.Unregister("codex", ep)
	req3, _ := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{}`))
	if _, err := eg.Client.Do(req3); err == nil || directDialed {
		t.Fatalf("expected fail-closed after Unregister, err=%v directDialed=%v", err, directDialed)
	}
}

type stubRoundTripper struct {
	fn func(*http.Request) (*http.Response, error)
}

func (s *stubRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return s.fn(r) }

func TestUnixDialRetriesDuringHelperRespawn(t *testing.T) {
	dir, err := os.MkdirTemp("", "ctu-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "h.sock")

	// Probe whether this OS supports AF_UNIX stream sockets.
	probe, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix domain sockets unavailable on this host: %v", err)
	}
	_ = probe.Close()
	_ = os.Remove(sockPath)

	ep, err := NewEndpoint(EndpointOptions{
		PluginKey: "codex",
		Transport: &pluginv1.UpstreamTransport{
			Network: "unix",
			Address: sockPath,
			Token:   "u-tok",
		},
	})
	if err != nil {
		t.Fatalf("NewEndpoint: %v", err)
	}
	defer ep.Close()

	// Start listening on the unix socket ~80ms after RoundTrip begins (between retry 1 at 50ms and retry 2 at +150ms).
	go func() {
		time.Sleep(80 * time.Millisecond)
		ln, lErr := net.Listen("unix", sockPath)
		if lErr != nil {
			return
		}
		srv := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(headerBridgeTok) != "u-tok" {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				metaRaw, _ := json.Marshal(httpResponseMeta{Status: http.StatusOK})
				w.Header().Set(headerBridgeResp, base64.RawURLEncoding.EncodeToString(metaRaw))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("respawned-ok"))
			}),
		}
		t.Cleanup(func() { _ = srv.Close() })
		_ = srv.Serve(ln)
	}()

	req, _ := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{"ok":1}`))
	resp, err := ep.RoundTripperForAccount(nil, 3).RoundTrip(req)
	if err != nil {
		t.Fatalf("expected unix dial retry to succeed after helper respawn, got: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != "respawned-ok" {
		t.Fatalf("unexpected response body %q", b)
	}
}

// A unix helper that never comes back: once the retries run out the dial
// error is the bridge's local failure (CONTRACTS §157.9).
func TestUnixDialRetriesExhaustedIsLocal(t *testing.T) {
	dir, err := os.MkdirTemp("", "ctu-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ep, err := NewEndpoint(EndpointOptions{PluginKey: "codex",
		Transport: &pluginv1.UpstreamTransport{Network: "unix", Address: filepath.Join(dir, "gone.sock"), Token: "u-tok"}})
	if err != nil {
		t.Fatalf("NewEndpoint: %v", err)
	}
	defer ep.Close()
	req, _ := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{}`))
	_, err = ep.RoundTripperForAccount(nil, 3).RoundTrip(req)
	if !errors.Is(err, core.ErrUpstreamTransportLocal) {
		t.Fatalf("exhausted unix dial: %v", err)
	}
	var opErr *net.OpError
	if !errors.As(err, &opErr) || opErr.Op != "dial" {
		t.Fatalf("the dial error is not kept: %v", err)
	}
}

func TestRouterMissingProxyFailsClosedAndCorruptResponseFails(t *testing.T) {
	router := NewRouter(true)
	t.Cleanup(func() { _ = router.Close() })

	addr := startMockBridgeServer(t, "tok", func(_ httpRequestSpec, _ []byte, w http.ResponseWriter) {
		metaRaw, _ := json.Marshal(httpResponseMeta{
			Status:  http.StatusOK,
			Headers: [][2]string{{"Content-Encoding", "gzip"}},
		})
		w.Header().Set(headerBridgeResp, base64.RawURLEncoding.EncodeToString(metaRaw))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not-valid-gzip-bytes"))
	})

	if _, err := router.Register("demo", &pluginv1.UpstreamTransport{
		Network: "tcp",
		Address: addr,
		Token:   "tok",
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// A missing proxy with Proxied=true never falls back to the core's own
	// client: whatever its transport, the request fails before any socket.
	direct := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a bridged plugin's request left through the core's client")
	}))
	t.Cleanup(direct.Close)
	sentinel := &http.Client{}
	failing := router.WrapEgress("demo", core.Egress{Client: sentinel, Proxied: true, Proxy: nil})
	if failing.Client == sentinel || sentinel.Transport != nil {
		t.Fatal("expected the missing-proxy client to be replaced, the core's left alone")
	}
	dreq, _ := http.NewRequest(http.MethodGet, direct.URL, nil)
	if _, err := failing.Client.Do(dreq); err == nil || !errors.Is(err, core.ErrUpstreamTransportLocal) {
		t.Fatalf("missing proxy: %v", err)
	}
	// A plugin without a bridge keeps the core's client as it was.
	if eg := router.WrapEgress("plain", core.Egress{Client: sentinel, Proxied: true}); eg.Client != sentinel {
		t.Fatal("a plugin without a bridge must keep the core's client")
	}

	eg := router.WrapEgress("demo", core.Egress{Client: &http.Client{}, AccountID: 7})
	req, _ := http.NewRequest(http.MethodGet, "https://api.example.com/v1/models", nil)
	if _, err := eg.Client.Do(req); err == nil {
		t.Fatal("expected gzip decode error")
	}
}

// The helper's refusals for its own reasons - its connection limits
// ("local capacity: ") and its shared state store ("local state: ") - are
// local failures on the HTTP path too (core.ErrUpstreamTransportLocal),
// reported as not written; any other bridge error is not (CONTRACTS §157.2,
// §157.9).
func TestHTTPLocalRefusalsAreMarked(t *testing.T) {
	router := NewRouter(true)
	t.Cleanup(func() { _ = router.Close() })
	var answer atomic.Value
	addr := startMockBridgeServer(t, "tok", func(_ httpRequestSpec, _ []byte, w http.ResponseWriter) {
		w.Header().Set(headerBridgeErr, answer.Load().(string))
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	if _, err := router.Register("codex", &pluginv1.UpstreamTransport{Network: "tcp", Address: addr, Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	eg := router.WrapEgress("codex", core.Egress{Client: &http.Client{}, AccountID: 7})
	do := func(errText string) (error, []error) {
		answer.Store(errText)
		var wrote []error
		trace := &httptrace.ClientTrace{WroteRequest: func(i httptrace.WroteRequestInfo) { wrote = append(wrote, i.Err) }}
		req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{}`))
		resp, err := eg.Client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		return err, wrote
	}
	for _, text := range []string{
		core.BridgeLocalCapacityPrefix + "4 connections of account 7 open",
		core.BridgeLocalStatePrefix + "codex shared state unavailable",
	} {
		err, wrote := do(text)
		if !errors.Is(err, core.ErrUpstreamTransportLocal) || !strings.Contains(err.Error(), text) {
			t.Fatalf("%q: %v", text, err)
		}
		if len(wrote) != 0 {
			t.Fatalf("%q: reported as written: %v", text, wrote)
		}
	}
	err, wrote := do("upstream read failed: connection reset; local state: of the proxy")
	if err == nil || errors.Is(err, core.ErrUpstreamTransportLocal) {
		t.Fatalf("other bridge error = %v", err)
	}
	if len(wrote) != 1 || wrote[0] == nil {
		t.Fatalf("other bridge error not reported as written: %v", wrote)
	}
}
