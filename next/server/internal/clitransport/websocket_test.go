package clitransport

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// wsHelper is a fake helper's GET /ws: it checks the bridge headers and
// hands the decoded spec and the local request to answer.
func wsHelper(t *testing.T, token string, answer func(spec httpRequestSpec, w http.ResponseWriter, r *http.Request)) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(headerBridgeTok) != token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/ws" || r.Method != http.MethodGet {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get(headerBridgeMeta))
		var spec httpRequestSpec
		if err == nil {
			err = json.Unmarshal(raw, &spec)
		}
		if err != nil {
			w.Header().Set(headerBridgeErr, "bad meta")
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		answer(spec, w, r)
	})
}

func serveTCP(t *testing.T, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func respMetaHeader(t *testing.T, m httpResponseMeta) string {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func wsEgress(t *testing.T, addr string, websocketBit bool) core.Egress {
	t.Helper()
	router := NewRouter(false)
	t.Cleanup(func() { _ = router.Close() })
	if _, err := router.Register("codex", &pluginv1.UpstreamTransport{Network: "tcp", Address: addr, Token: "tok", Websocket: websocketBit}); err != nil {
		t.Fatal(err)
	}
	return router.WrapEgress("codex", core.Egress{Client: &http.Client{}, AccountID: 7,
		Proxied: true, Proxy: &core.ProxyRef{ProxySpec: core.ProxySpec{Protocol: "http", Host: "10.0.0.1", Port: 3128}}})
}

func dialThrough(ctx context.Context, eg core.Egress) (*websocket.Conn, *http.Response, error) {
	h := http.Header{}
	h.Set("Authorization", "Bearer at")
	h.Set("Session-Id", "s1")
	h.Add("X-Multi", "one")
	h.Add("X-Multi", "two")
	h.Set("OpenAI-Beta", "responses_websockets=2026-02-06")
	return websocket.Dial(ctx, "wss://chatgpt.com/backend-api/codex/responses", &websocket.DialOptions{
		HTTPClient: eg.Client, HTTPHeader: h, CompressionMode: websocket.CompressionContextTakeover})
}

func TestWebSocketUpgradeSwitchesTheLocalConnection(t *testing.T) {
	var gotSpec httpRequestSpec
	var gotLocal http.Header
	addr := serveTCP(t, wsHelper(t, "tok", func(spec httpRequestSpec, w http.ResponseWriter, r *http.Request) {
		gotSpec, gotLocal = spec, r.Header.Clone()
		// The upstream's 101 headers: its own handshake headers must not
		// reach the dialer, the local hop's must.
		w.Header().Set(headerBridgeResp, respMetaHeader(t, httpResponseMeta{Status: 101, Version: "HTTP/1.1", Headers: [][2]string{
			{"x-codex-turn-state", "ts-1"}, {"x-models-etag", "e1"},
			{"sec-websocket-accept", "upstream-accept"}, {"sec-websocket-extensions", "permessage-deflate"}, {"connection", "upgrade"},
		}}))
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		typ, data, err := c.Read(context.Background())
		if err != nil {
			return
		}
		_ = c.Write(context.Background(), typ, append([]byte("echo:"), data...))
		_ = c.Close(websocket.StatusCode(4001), "upstream closed")
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := dialThrough(ctx, wsEgress(t, addr, true))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	if resp.Header.Get("X-Codex-Turn-State") != "ts-1" || resp.Header.Get("X-Models-Etag") != "e1" {
		t.Fatalf("upstream handshake headers not relayed: %v", resp.Header)
	}
	if resp.Header.Get("Sec-Websocket-Extensions") != "" {
		t.Fatalf("upstream extension leaked to the local hop: %v", resp.Header)
	}

	if gotSpec.Method != http.MethodGet || gotSpec.URL != "wss://chatgpt.com/backend-api/codex/responses" || !gotSpec.FromBridge ||
		gotSpec.FollowRedirects || gotSpec.CompressZstd {
		t.Fatalf("spec = %+v", gotSpec)
	}
	if gotSpec.CookieScope == nil || *gotSpec.CookieScope != "account:7" || gotSpec.Proxy == nil || *gotSpec.Proxy != "http://10.0.0.1:3128" {
		t.Fatalf("scope/proxy = %+v", gotSpec)
	}
	want := [][2]string{
		{"authorization", "Bearer at"}, {"openai-beta", "responses_websockets=2026-02-06"},
		{"session-id", "s1"}, {"x-multi", "one"}, {"x-multi", "two"},
	}
	if !reflect.DeepEqual(gotSpec.Headers, want) {
		t.Fatalf("spec headers = %v, want %v", gotSpec.Headers, want)
	}
	if gotLocal.Get("Sec-Websocket-Extensions") != "" || gotLocal.Get("Sec-Websocket-Key") == "" ||
		!strings.EqualFold(gotLocal.Get("Upgrade"), "websocket") {
		t.Fatalf("local hop handshake = %v", gotLocal)
	}

	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create"}`)); err != nil {
		t.Fatal(err)
	}
	_, data, err := conn.Read(ctx)
	if err != nil || string(data) != `echo:{"type":"response.create"}` {
		t.Fatalf("read = %q, %v", data, err)
	}
	_, _, err = conn.Read(ctx)
	if websocket.CloseStatus(err) != 4001 {
		t.Fatalf("close code not relayed: %v", err)
	}
}

func TestWebSocketUpstreamRefusalIsRelayed(t *testing.T) {
	addr := serveTCP(t, wsHelper(t, "tok", func(_ httpRequestSpec, w http.ResponseWriter, _ *http.Request) {
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, _ = zw.Write([]byte(`{"error":{"code":"rate_limited"}}`))
		_ = zw.Close()
		w.Header().Set(headerBridgeResp, respMetaHeader(t, httpResponseMeta{Status: 429, Headers: [][2]string{
			{"retry-after", "7"}, {"content-encoding", "gzip"}, {"x-codex-primary-used-percent", "100"},
		}}))
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write(gz.Bytes())
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := dialThrough(ctx, wsEgress(t, addr, true))
	if err == nil || resp == nil {
		t.Fatalf("dial = %v, resp %v", err, resp)
	}
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "7" ||
		resp.Header.Get("X-Codex-Primary-Used-Percent") != "100" || resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("refusal = %d %v", resp.StatusCode, resp.Header)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != `{"error":{"code":"rate_limited"}}` {
		t.Fatalf("refusal body = %q", body)
	}
}

func TestWebSocketLocalBridgeErrorFailsTheDial(t *testing.T) {
	addr := serveTCP(t, wsHelper(t, "tok", func(_ httpRequestSpec, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(headerBridgeErr, "proxy connect failed: connection refused")
		w.WriteHeader(http.StatusBadGateway)
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := dialThrough(ctx, wsEgress(t, addr, true))
	if err == nil || !strings.Contains(err.Error(), "proxy connect failed") {
		t.Fatalf("dial = %v", err)
	}
}

func TestWebSocketMismatchedBridgeStatusFails(t *testing.T) {
	addr := serveTCP(t, wsHelper(t, "tok", func(_ httpRequestSpec, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(headerBridgeResp, respMetaHeader(t, httpResponseMeta{Status: 101}))
		w.WriteHeader(http.StatusOK)
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := dialThrough(ctx, wsEgress(t, addr, true)); err == nil || !strings.Contains(err.Error(), "answered 200 for an upstream 101") {
		t.Fatalf("dial = %v", err)
	}
}

func TestWebSocketWithoutTheCapabilityFailsClosed(t *testing.T) {
	called := false
	addr := serveTCP(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := dialThrough(ctx, wsEgress(t, addr, false))
	if err == nil || !strings.Contains(err.Error(), "does not serve websocket upgrades") || called {
		t.Fatalf("dial = %v, helper called %v", err, called)
	}
}

func TestWebSocketUnixDialRetriesDuringHelperRespawn(t *testing.T) {
	dir, err := os.MkdirTemp("", "ctw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "h.sock")
	probe, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix domain sockets unavailable: %v", err)
	}
	_ = probe.Close()
	_ = os.Remove(sock)

	ep, err := NewEndpoint(EndpointOptions{PluginKey: "codex", Transport: &pluginv1.UpstreamTransport{Network: "unix", Address: sock, Token: "tok", Websocket: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer ep.Close()
	go func() {
		time.Sleep(80 * time.Millisecond)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			return
		}
		srv := &http.Server{Handler: wsHelper(t, "tok", func(_ httpRequestSpec, w http.ResponseWriter, r *http.Request) {
			w.Header().Set(headerBridgeResp, respMetaHeader(t, httpResponseMeta{Status: 101}))
			c, err := websocket.Accept(w, r, nil)
			if err == nil {
				_ = c.Close(websocket.StatusNormalClosure, "")
			}
		})}
		t.Cleanup(func() { _ = srv.Close() })
		_ = srv.Serve(ln)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "wss://chatgpt.com/x", &websocket.DialOptions{HTTPClient: &http.Client{Transport: ep.RoundTripperForAccount(nil, 1)}})
	if err != nil {
		t.Fatalf("dial after respawn: %v", err)
	}
	_ = conn.CloseNow()
}

func TestRouterUpstreamWebSocket(t *testing.T) {
	r := NewRouter(false)
	t.Cleanup(func() { _ = r.Close() })
	if !r.UpstreamWebSocket("openai") {
		t.Fatal("a plugin without a bridge dials directly")
	}
	r.SetRequired("codex", true)
	if r.UpstreamWebSocket("codex") {
		t.Fatal("a required bridge that is not registered cannot dial")
	}
	plain, err := r.Register("codex", &pluginv1.UpstreamTransport{Network: "tcp", Address: "127.0.0.1:1", Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if r.UpstreamWebSocket("codex") {
		t.Fatal("a bridge without the websocket bit")
	}
	ws, err := r.Register("codex", &pluginv1.UpstreamTransport{Network: "tcp", Address: "127.0.0.1:1", Token: "t", Websocket: true})
	if err != nil {
		t.Fatal(err)
	}
	if !r.UpstreamWebSocket("codex") {
		t.Fatal("the active bridge serves websocket")
	}
	r.Unregister("codex", ws)
	if r.UpstreamWebSocket("codex") {
		t.Fatal("back to the older bridge without the bit")
	}
	r.Unregister("codex", plain)
	var nilRouter *Router
	if !nilRouter.UpstreamWebSocket("codex") {
		t.Fatal("nil router")
	}
}

func TestHeaderPairsAreStable(t *testing.T) {
	h := http.Header{}
	for _, k := range []string{"X-Zeta", "Authorization", "Content-Type", "Session-Id", "Accept", "Version", "X-Codex-Beta-Features"} {
		h.Set(k, strings.ToLower(k))
	}
	h.Add("X-Zeta", "second")
	h.Set("Content-Length", "9")
	first := headerPairs(h, httpOwned)
	for i := 0; i < 50; i++ {
		if got := headerPairs(h, httpOwned); !reflect.DeepEqual(got, first) {
			t.Fatalf("headerPairs not stable: %v vs %v", got, first)
		}
	}
	want := [][2]string{
		{"accept", "accept"}, {"authorization", "authorization"}, {"content-type", "content-type"}, {"session-id", "session-id"},
		{"version", "version"}, {"x-codex-beta-features", "x-codex-beta-features"}, {"x-zeta", "x-zeta"}, {"x-zeta", "second"},
	}
	if !reflect.DeepEqual(first, want) {
		t.Fatalf("headerPairs = %v, want %v", first, want)
	}
	got := insertHeaderPair(first, [2]string{"content-encoding", "zstd"})
	if got[2] != [2]string{"content-encoding", "zstd"} || got[3][0] != "content-type" {
		t.Fatalf("insertHeaderPair = %v", got)
	}
	if got := insertHeaderPair(nil, [2]string{"a", "1"}); len(got) != 1 {
		t.Fatalf("insert into nil = %v", got)
	}
}

func TestHTTPBridgeSendsSortedHeaders(t *testing.T) {
	var got [][2]string
	addr := startMockBridgeServer(t, "tok", func(spec httpRequestSpec, _ []byte, w http.ResponseWriter) {
		got = spec.Headers
		w.Header().Set(headerBridgeResp, respMetaHeader(t, httpResponseMeta{Status: 200}))
		w.WriteHeader(http.StatusOK)
	})
	ep, err := NewEndpoint(EndpointOptions{PluginKey: "codex", Transport: &pluginv1.UpstreamTransport{Network: "tcp", Address: addr, Token: "tok",
		Zstd: &pluginv1.ZstdCompressionRule{MinBytes: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ep.Close()
	req, _ := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{"a":1}`))
	req.Header.Set("Version", "0.173.0")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer x")
	resp, err := ep.RoundTripperForAccount(nil, 1).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	want := [][2]string{{"authorization", "Bearer x"}, {"content-encoding", "zstd"}, {"content-type", "application/json"}, {"version", "0.173.0"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("headers = %v, want %v", got, want)
	}
}

// routerPlatform is a platform client answering UpstreamWebSocket from the
// router, as grpcruntime's adapter does.
type routerPlatform struct {
	core.PlatformPlugin
	r   *Router
	key string
}

func (p routerPlatform) UpstreamWebSocket() bool { return p.r.UpstreamWebSocket(p.key) }

// The plugin's "native WebSocket" setting switched on, off and on again
// through Configure (the handle's SetWebSocket) changes ServesNatively at
// once (CONTRACTS §157.1, §157.5).
func TestWebSocketSettingSwitchesServesNatively(t *testing.T) {
	r := NewRouter(false)
	t.Cleanup(func() { _ = r.Close() })
	h, err := r.RegisterUpstreamTransport("codex", &pluginv1.UpstreamTransport{Network: "tcp", Address: "127.0.0.1:1", Token: "t", Websocket: true})
	if err != nil {
		t.Fatal(err)
	}
	b := core.AccountTypeBinding{Plugin: core.PluginInfo{Key: "codex", Manifest: &manifest.Manifest{
		Capabilities: []manifest.Capability{{ID: manifest.CapPlatformWebSocket}}}}, Client: routerPlatform{r: r, key: "codex"}}
	ep := manifest.Endpoint{Kind: manifest.EndpointKindWebSocket}
	for i, on := range []bool{true, false, true} {
		h.SetWebSocket(on)
		if got := core.ServesNatively(b, ep); got != on {
			t.Fatalf("step %d: ServesNatively = %v, want %v", i, got, on)
		}
	}
	h.Unregister()
	if !core.ServesNatively(b, ep) {
		t.Fatal("no bridge left: the core dials directly")
	}
}
