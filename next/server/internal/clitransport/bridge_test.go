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
	"strings"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

type recordedBridgeCall struct {
	pluginKey    string
	scheme       string
	host         string
	port         int
	proxied      bool
	allowPrivate bool
	finishErr    error
	bytesIn      int64
	bytesOut     int64
	finished     bool
}

type fakeBridgeObserver struct {
	mu    sync.Mutex
	deny  error
	calls []*recordedBridgeCall
}

func (f *fakeBridgeObserver) OpenBridge(
	_ context.Context,
	pluginKey string,
	pol core.EgressPolicy,
	targetScheme, targetHost string,
	targetPort int,
	proxied, allowPrivate bool,
) (func(err error, bytesIn, bytesOut int64), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !pol.Net {
		return nil, errors.New("egress: the plugin has no net permission")
	}
	if f.deny != nil {
		return nil, f.deny
	}
	rec := &recordedBridgeCall{
		pluginKey:    pluginKey,
		scheme:       targetScheme,
		host:         targetHost,
		port:         targetPort,
		proxied:      proxied,
		allowPrivate: allowPrivate,
	}
	f.calls = append(f.calls, rec)
	return func(err error, bytesIn, bytesOut int64) {
		f.mu.Lock()
		defer f.mu.Unlock()
		rec.finishErr = err
		rec.bytesIn = bytesIn
		rec.bytesOut = bytesOut
		rec.finished = true
	}, nil
}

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

func TestRouterRoundTripZstdDecompressAndObserver(t *testing.T) {
	obs := &fakeBridgeObserver{}
	router := NewRouter(obs, true)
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
	}, func() core.EgressPolicy {
		return core.EgressPolicy{Mode: "allowlist", AllowedDomains: []string{"api.example.com"}, Net: true}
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

	obs.mu.Lock()
	if len(obs.calls) != 1 || !obs.calls[0].finished || obs.calls[0].finishErr != nil || obs.calls[0].bytesIn <= 0 || obs.calls[0].bytesOut <= 0 {
		t.Fatalf("unexpected observer call record: %+v", obs.calls)
	}
	obs.mu.Unlock()

	// Unregistering a stale endpoint pointer must not remove a newer registration.
	ep2, err := router.Register("demo_plugin", &pluginv1.UpstreamTransport{
		Network: "tcp",
		Address: addr,
		Token:   "secret-tok",
	}, func() core.EgressPolicy {
		return core.EgressPolicy{Mode: "allow_all", Net: true}
	})
	if err != nil {
		t.Fatalf("Register ep2: %v", err)
	}
	router.Unregister("demo_plugin", ep)
	router.mu.RLock()
	still := router.byPlugin["demo_plugin"]
	router.mu.RUnlock()
	if still != ep2 {
		t.Fatal("stale Unregister clobbered newer endpoint")
	}
	router.Unregister("demo_plugin", ep2)
}

func TestRouterDeniesWhenNetRevokedOrMissingProxy(t *testing.T) {
	obs := &fakeBridgeObserver{}
	router := NewRouter(obs, false)
	t.Cleanup(func() { _ = router.Close() })

	addr := startMockBridgeServer(t, "tok", func(_ httpRequestSpec, _ []byte, w http.ResponseWriter) {
		t.Fatal("bridge should not be contacted when policy denies")
		w.WriteHeader(http.StatusOK)
	})

	_, err := router.Register("demo", &pluginv1.UpstreamTransport{
		Network: "tcp",
		Address: addr,
		Token:   "tok",
	}, func() core.EgressPolicy {
		return core.EgressPolicy{Net: false}
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Missing proxy with Proxied=true must NOT be wrapped (preserves core fail-closed transport).
	sentinel := &http.Client{}
	unwrapped := router.WrapEgress("demo", core.Egress{Client: sentinel, Proxied: true, Proxy: nil})
	if unwrapped.Client != sentinel {
		t.Fatal("expected missing-proxy Egress to remain unwrapped")
	}

	// Revoked net grant fails closed in observer before hitting bridge.
	eg := router.WrapEgress("demo", core.Egress{Client: &http.Client{}, AccountID: 1})
	req, _ := http.NewRequest(http.MethodGet, "https://api.example.com/v1/models", nil)
	if _, err := eg.Client.Do(req); err == nil || !strings.Contains(err.Error(), "no net permission") {
		t.Fatalf("expected no net permission error, got %v", err)
	}
}

func TestRouterCorruptCompressedResponseRecordsFailure(t *testing.T) {
	obs := &fakeBridgeObserver{}
	router := NewRouter(obs, true)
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

	_, err := router.Register("demo", &pluginv1.UpstreamTransport{
		Network: "tcp",
		Address: addr,
		Token:   "tok",
	}, func() core.EgressPolicy {
		return core.EgressPolicy{Mode: "allow_all", Net: true}
	})
	if err != nil {
		t.Fatal(err)
	}

	eg := router.WrapEgress("demo", core.Egress{Client: &http.Client{}, AccountID: 7})
	req, _ := http.NewRequest(http.MethodGet, "https://api.example.com/v1/models", nil)
	if _, err := eg.Client.Do(req); err == nil {
		t.Fatal("expected gzip decode error")
	}

	obs.mu.Lock()
	defer obs.mu.Unlock()
	if len(obs.calls) != 1 || !obs.calls[0].finished || obs.calls[0].finishErr == nil {
		t.Fatalf("expected observer finishErr != nil on corrupt gzip, got %+v", obs.calls)
	}
}
