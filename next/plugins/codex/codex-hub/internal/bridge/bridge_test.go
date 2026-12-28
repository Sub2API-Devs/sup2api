package bridge

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestHelperFakeCLIServe(t *testing.T) {
	if os.Getenv("GO_WANT_FAKE_CODEX_CLI") != "1" {
		return
	}
	tok := os.Getenv(BridgeTokenEnv)
	if len(tok) < 16 {
		fmt.Fprintln(os.Stderr, "missing bridge token")
		os.Exit(2)
	}
	netKind, listenAddr := "tcp", "127.0.0.1:0"
	for i := 0; i+1 < len(os.Args); i++ {
		if os.Args[i] == "--unix" && os.Args[i+1] != "" {
			netKind, listenAddr = "unix", os.Args[i+1]
			break
		}
	}
	lis, err := net.Listen(netKind, listenAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	banner, _ := json.Marshal(readyBanner{
		Network: netKind,
		Addr:    lis.Addr().String(),
		Version: "0.180.0",
	})
	fmt.Println(string(banner))

	mux := http.NewServeMux()
	mux.HandleFunc("/http", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(HeaderBridgeToken) != tok {
			w.Header().Set(HeaderBridgeError, "unauthorized")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Println(`{"type":"http_headers","account_id":9,"status":200}`)
		metaBytes, _ := json.Marshal(httpResponseMeta{
			Status:  http.StatusOK,
			Version: "HTTP/2.0",
			Headers: [][2]string{{"content-type", "application/json"}},
		})
		w.Header().Set(HeaderBridgeResp, base64.RawURLEncoding.EncodeToString(metaBytes))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(lis) }()

	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = srv.Close()
	os.Exit(0)
}

func TestResolveBinaryPriorityAndFallback(t *testing.T) {
	tmp := t.TempDir()
	binName := platformBinaryName(DefaultBinaryName)

	if _, err := ResolveBinary(filepath.Join(tmp, "missing-bin"), tmp); !errors.Is(err, ErrBinaryNotFound) {
		t.Fatalf("expected ErrBinaryNotFound for missing explicit CLIBin, got %v", err)
	}

	platDir := runtime.GOOS + "-" + runtime.GOARCH
	rtFile := filepath.Join(tmp, "runtimes", platDir, binName)
	if err := os.MkdirAll(filepath.Dir(rtFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rtFile, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	subRoot := filepath.Join(tmp, "codex-hub")
	if err := os.MkdirAll(subRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	gotRT, err := ResolveBinary("", subRoot)
	if err != nil || gotRT != rtFile {
		t.Fatalf("expected runtime discovery %q, got %q (err=%v)", rtFile, gotRT, err)
	}

	localBin := filepath.Join(subRoot, "bin", binName)
	if err := os.MkdirAll(filepath.Dir(localBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localBin, []byte("fake2"), 0o755); err != nil {
		t.Fatal(err)
	}
	gotLocal, err := ResolveBinary("", subRoot)
	if err != nil || gotLocal != localBin {
		t.Fatalf("expected ./bin priority %q, got %q (err=%v)", localBin, gotLocal, err)
	}
}

func TestBridgeHTTPProtocolZstdStreamingAndScopes(t *testing.T) {
	const bridgeTok = "bridge-test-secret-token-123456"
	chunkDelivered := make(chan struct{})
	releaseSecondChunk := make(chan struct{})

	var lastSpec atomic.Value
	var lastRawBody atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(HeaderBridgeToken) != bridgeTok {
			w.Header().Set(HeaderBridgeError, "unauthorized bridge token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		rawMeta, err := base64.RawURLEncoding.DecodeString(r.Header.Get(HeaderBridgeMeta))
		if err != nil {
			t.Errorf("decode meta: %v", err)
			return
		}
		var spec httpRequestSpec
		if err := json.Unmarshal(rawMeta, &spec); err != nil {
			t.Errorf("unmarshal meta: %v", err)
			return
		}
		body, _ := io.ReadAll(r.Body)
		lastSpec.Store(spec)
		lastRawBody.Store(body)

		switch {
		case strings.Contains(spec.URL, "/local-capacity"):
			w.Header().Set(HeaderBridgeError, LocalCapacityPrefix+"too many relays")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case strings.Contains(spec.URL, "/stream-sse"):
			metaEnc, _ := encodeBridgeMeta(httpResponseMeta{
				Status:  http.StatusOK,
				Version: "HTTP/2.0",
				Headers: [][2]string{
					{"content-type", "text/event-stream"},
					{"x-codex-primary-used-percent", "42.5"},
				},
			})
			w.Header().Set(HeaderBridgeResp, metaEnc)
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("data: {\"type\":\"response.created\"}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			<-releaseSecondChunk
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			if fl != nil {
				fl.Flush()
			}
			return
		default:
			var gz bytes.Buffer
			zw := gzip.NewWriter(&gz)
			_, _ = zw.Write([]byte(`{"ok":true}`))
			_ = zw.Close()
			metaEnc, _ := encodeBridgeMeta(httpResponseMeta{
				Status:  http.StatusOK,
				Version: "HTTP/1.1",
				Headers: [][2]string{
					{"content-type", "application/json"},
					{"content-encoding", "gzip"},
				},
			})
			w.Header().Set(HeaderBridgeResp, metaEnc)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(gz.Bytes())
		}
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	client, err := Start(context.Background(), Config{
		AllowPrivate: true,
		UpstreamTransport: &pluginv1.UpstreamTransport{
			Network:   "tcp",
			Address:   addr,
			Token:     bridgeTok,
			Websocket: true,
		},
	})
	if err != nil {
		t.Fatalf("Start bridge client: %v", err)
	}
	defer client.Close()

	// 1. POST /backend-api/codex/responses JSON must be zstd-compressed with account scope & proxy.
	plainJSON := []byte(`{"model":"gpt-6-sol","stream":true,"input":[]}`)
	resp, err := client.DoHTTP(context.Background(), CallSpec{
		AccountID: 42,
		ProxyURL:  "http://127.0.0.1:8888",
		Method:    http.MethodPost,
		URL:       "https://chatgpt.com/backend-api/codex/responses",
		Headers:   map[string]string{"Content-Type": "application/json"},
		Body:      plainJSON,
	})
	if err != nil {
		t.Fatalf("DoHTTP /responses: %v", err)
	}
	decodedResp, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(decodedResp) != `{"ok":true}` {
		t.Fatalf("gzip response not decoded: %q", decodedResp)
	}

	gotSpec := lastSpec.Load().(httpRequestSpec)
	if gotSpec.CookieScope == nil || *gotSpec.CookieScope != "account:42" || gotSpec.Ephemeral {
		t.Fatalf("unexpected cookie scope: %+v", gotSpec)
	}
	if gotSpec.Proxy == nil || *gotSpec.Proxy != "http://127.0.0.1:8888" || !gotSpec.AllowPrivate {
		t.Fatalf("unexpected proxy/allow_private: %+v", gotSpec)
	}
	if !gotSpec.CompressZstd {
		t.Fatalf("expected CompressZstd=true delegated to Rust CLI on /responses, got %+v", gotSpec)
	}
	if lookupPairCI(gotSpec.Headers, "content-encoding") != "" {
		t.Fatalf("Go must NOT pre-compress zstd in ModeCLI, got headers %v", gotSpec.Headers)
	}
	if gotRaw := lastRawBody.Load().([]byte); !bytes.Equal(gotRaw, plainJSON) {
		t.Fatalf("ModeCLI bridge hop body = %q, want plain JSON %q", gotRaw, plainJSON)
	}

	// 2. Non-/responses endpoints (/images/*, /wham/*, /oauth/token) must NEVER be zstd-compressed,
	//    and AccountID <= 0 must use ephemeral:<rand>.
	for _, nonZstdURL := range []string{
		"https://chatgpt.com/backend-api/codex/images/generations",
		"https://chatgpt.com/backend-api/wham/usage",
		"https://auth.openai.com/oauth/token",
	} {
		r2, dErr := client.DoHTTP(context.Background(), CallSpec{
			AccountID: 0,
			Method:    http.MethodPost,
			URL:       nonZstdURL,
			Headers:   map[string]string{"Content-Type": "application/json"},
			Body:      plainJSON,
		})
		if dErr != nil {
			t.Fatalf("DoHTTP %s: %v", nonZstdURL, dErr)
		}
		_ = r2.Body.Close()
		sp := lastSpec.Load().(httpRequestSpec)
		if sp.CompressZstd || lookupPairCI(sp.Headers, "content-encoding") != "" {
			t.Fatalf("%s must not set CompressZstd or content-encoding: %+v", nonZstdURL, sp)
		}
		if sp.CookieScope == nil || !strings.HasPrefix(*sp.CookieScope, "ephemeral:") || !sp.Ephemeral {
			t.Fatalf("accountID=0 must use ephemeral scope: %+v", sp)
		}
	}

	// 3. Streaming response body without full buffering.
	streamResp, err := client.DoHTTP(context.Background(), CallSpec{
		AccountID: 42,
		Method:    http.MethodPost,
		URL:       "https://chatgpt.com/stream-sse",
		Body:      []byte("{}"),
	})
	if err != nil {
		t.Fatalf("DoHTTP stream: %v", err)
	}
	go func() {
		rd := bufio.NewReader(streamResp.Body)
		line, rErr := rd.ReadString('\n')
		if rErr == nil && strings.Contains(line, "response.created") {
			close(chunkDelivered)
		}
	}()
	select {
	case <-chunkDelivered:
		close(releaseSecondChunk)
	case <-time.After(3 * time.Second):
		close(releaseSecondChunk)
		t.Fatal("first SSE chunk was buffered instead of streamed immediately")
	}
	_ = streamResp.Body.Close()

	// 4. Local capacity error classification.
	_, err = client.DoHTTP(context.Background(), CallSpec{
		AccountID: 42,
		Method:    http.MethodPost,
		URL:       "https://chatgpt.com/local-capacity",
	})
	if !errors.Is(err, ErrLocalTransport) {
		t.Fatalf("expected ErrLocalTransport, got %v", err)
	}
}

func TestBridgeWebSocketUpgradeAndRefusals(t *testing.T) {
	const bridgeTok = "ws-bridge-token-abcdef123456"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws" || r.Header.Get(HeaderBridgeToken) != bridgeTok {
			w.Header().Set(HeaderBridgeError, "bad bridge ws call")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		rawMeta, _ := base64.RawURLEncoding.DecodeString(r.Header.Get(HeaderBridgeMeta))
		var spec httpRequestSpec
		_ = json.Unmarshal(rawMeta, &spec)

		if strings.Contains(spec.URL, "/refuse-426") {
			metaEnc, _ := encodeBridgeMeta(httpResponseMeta{
				Status:  http.StatusUpgradeRequired,
				Headers: [][2]string{{"content-type", "application/json"}, {"x-codex-ws-refused", "1"}},
			})
			w.Header().Set(HeaderBridgeResp, metaEnc)
			w.WriteHeader(http.StatusUpgradeRequired)
			_, _ = w.Write([]byte(`{"error":{"code":"upgrade_required"}}`))
			return
		}

		metaEnc, _ := encodeBridgeMeta(httpResponseMeta{
			Status:  http.StatusSwitchingProtocols,
			Version: "HTTP/1.1",
			Headers: [][2]string{
				{"x-codex-turn-state", "ts-ws-1"},
				{"sec-websocket-extensions", "permessage-deflate"},
			},
		})
		w.Header().Set(HeaderBridgeResp, metaEnc)
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		typ, msg, err := c.Read(context.Background())
		if err == nil {
			_ = c.Write(context.Background(), typ, append([]byte("ack:"), msg...))
		}
		_ = c.Close(websocket.StatusNormalClosure, "bye")
	}))
	defer srv.Close()

	client, err := Start(context.Background(), Config{
		AllowPrivate: true,
		UpstreamTransport: &pluginv1.UpstreamTransport{
			Network:   "tcp",
			Address:   strings.TrimPrefix(srv.URL, "http://"),
			Token:     bridgeTok,
			Websocket: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// Non-101 refusal via DialWSConn.
	wsRefused, hdrs, st, body, err := client.DialWSConn(context.Background(), WSSpec{
		AccountID: 7,
		URL:       "https://chatgpt.com/refuse-426",
		Headers:   map[string]string{"Authorization": "Bearer tok"},
	})
	if err != nil || wsRefused != nil || st != http.StatusUpgradeRequired {
		t.Fatalf("expected 426 refusal, got conn=%v status=%d err=%v", wsRefused, st, err)
	}
	if hdrs.Get("X-Codex-Ws-Refused") != "1" || !strings.Contains(string(body), "upgrade_required") {
		t.Fatalf("unexpected refusal headers/body: %v / %q", hdrs, body)
	}

	// 101 Switching Protocols via DialWSConn + frame round-trip.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsConn, wsHdrs, wsSt, _, err := client.DialWSConn(ctx, WSSpec{
		AccountID: 7,
		ProxyURL:  "http://127.0.0.1:9090",
		URL:       "https://chatgpt.com/backend-api/codex/responses",
		Headers:   map[string]string{"Authorization": "Bearer tok"},
	})
	if err != nil || wsSt != http.StatusSwitchingProtocols || wsConn == nil {
		t.Fatalf("DialWSConn failed: st=%d err=%v", wsSt, err)
	}
	defer wsConn.CloseNow()
	if wsHdrs.Get("X-Codex-Turn-State") != "ts-ws-1" || wsHdrs.Get("Sec-Websocket-Extensions") != "" {
		t.Fatalf("unexpected 101 handshake headers: %v", wsHdrs)
	}
	if err := wsConn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create"}`)); err != nil {
		t.Fatal(err)
	}
	_, reply, err := wsConn.Read(ctx)
	if err != nil || string(reply) != `ack:{"type":"response.create"}` {
		t.Fatalf("WS frame reply = %q, err=%v", reply, err)
	}
}

func TestSupervisorSpawnStdoutTapAndClose(t *testing.T) {
	t.Setenv("GO_WANT_FAKE_CODEX_CLI", "1")
	tapped := make(chan string, 4)

	client, err := Start(context.Background(), Config{
		CLIBin:            os.Args[0],
		ArgsPrefix:        []string{"-test.run=^TestHelperFakeCLIServe$", "--"},
		ExtraInheritedEnv: []string{"GO_WANT_FAKE_CODEX_CLI"},
		OnStdoutLine: func(line []byte) {
			select {
			case tapped <- string(line):
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("Start supervised fake CLI: %v", err)
	}
	defer client.Close()

	if !client.BridgeActive() || client.Health().Version != "0.180.0" {
		t.Fatalf("unexpected bridge health: %+v", client.Health())
	}
	resp, err := client.DoHTTP(context.Background(), CallSpec{
		AccountID: 9,
		Method:    http.MethodGet,
		URL:       "https://chatgpt.com/backend-api/wham/usage",
	})
	if err != nil {
		t.Fatalf("DoHTTP through supervised fake CLI: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != `{"ok":true}` {
		t.Fatalf("unexpected response body: %q", b)
	}

	select {
	case line := <-tapped:
		if !strings.Contains(line, `"account_id":9`) {
			t.Fatalf("unexpected tapped stdout line: %q", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnStdoutLine wire_tap callback")
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestDirectFallbackHTTPAndWebSocket(t *testing.T) {
	var sawInternalHdr atomic.Bool
	var sawZstdOnResponses atomic.Bool
	var acct1SecondCookie atomic.Value

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Sub2api-Codex-Turn-Anchor") != "" {
			sawInternalHdr.Store(true)
		}
		switch r.URL.Path {
		case "/backend-api/codex/responses":
			if r.Header.Get("Upgrade") == "websocket" {
				if r.Header.Get("Authorization") == "Bearer deny" {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":{"code":"invalid_token"}}`))
					return
				}
				c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
				if err != nil {
					return
				}
				typ, msg, rErr := c.Read(context.Background())
				if rErr == nil {
					_ = c.Write(context.Background(), typ, append([]byte("direct:"), msg...))
				}
				_ = c.Close(websocket.StatusNormalClosure, "done")
				return
			}
			if r.Header.Get("Content-Encoding") == "zstd" {
				sawZstdOnResponses.Store(true)
			}
			if c, err := r.Cookie("cf_bm"); err == nil {
				acct1SecondCookie.Store(c.Value)
			} else {
				http.SetCookie(w, &http.Cookie{Name: "cf_bm", Value: "jar-" + r.Header.Get("X-Acct"), Path: "/"})
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_direct"}`))
		case "/backend-api/codex/images/generations":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"created":1700000000,"size":"1024x1024","output_format":"png","data":[{"b64_json":"QUJD"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	client, err := Start(context.Background(), Config{
		ForceDirect:  true,
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("Start direct fallback client: %v", err)
	}
	defer client.Close()

	if client.Mode() != ModeDirect || client.BridgeActive() || !client.Health().Healthy {
		t.Fatalf("unexpected direct mode health: mode=%s active=%v health=%+v", client.Mode(), client.BridgeActive(), client.Health())
	}

	// 1. Zstd compression, internal header stripping, and per-account cookie isolation.
	for i := 0; i < 2; i++ {
		resp, dErr := client.DoHTTP(context.Background(), CallSpec{
			AccountID: 101,
			Method:    http.MethodPost,
			URL:       upstream.URL + "/backend-api/codex/responses",
			Headers: map[string]string{
				"Content-Type":                  "application/json",
				"X-Acct":                        "101",
				"X-Sub2api-Codex-Turn-Anchor":   "anchor-1",
				"X-Sub2api-Codex-Rectify-Model": "gpt-6-sol",
			},
			Body: []byte(`{"model":"gpt-6-sol","input":[]}`),
		})
		if dErr != nil {
			t.Fatalf("direct DoHTTP #%d: %v", i, dErr)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	if sawInternalHdr.Load() {
		t.Fatal("DirectHTTPClient leaked internal x-sub2api-* header to upstream")
	}
	if !sawZstdOnResponses.Load() {
		t.Fatal("DirectHTTPClient did not zstd-compress /backend-api/codex/responses")
	}
	if gotCookie, _ := acct1SecondCookie.Load().(string); gotCookie != "jar-101" {
		t.Fatalf("expected account 101 cookie jar persistence jar-101, got %q", gotCookie)
	}

	// Account 202 must NOT inherit Account 101's cookie jar.
	acct1SecondCookie.Store("")
	resp202, err := client.DoHTTP(context.Background(), CallSpec{
		AccountID: 202,
		Method:    http.MethodPost,
		URL:       upstream.URL + "/backend-api/codex/responses",
		Headers:   map[string]string{"Content-Type": "application/json", "X-Acct": "202"},
		Body:      []byte(`{"model":"gpt-6-sol","input":[]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp202.Body)
	_ = resp202.Body.Close()
	if leaked, _ := acct1SecondCookie.Load().(string); leaked != "" {
		t.Fatalf("account 202 received leaked cookie %q from account 101", leaked)
	}

	// 2. Image generation stream:true JSON -> SSE synthesis in DirectHTTPClient.
	imgResp, err := client.DoHTTP(context.Background(), CallSpec{
		AccountID: 101,
		Method:    http.MethodPost,
		URL:       upstream.URL + "/backend-api/codex/images/generations",
		Headers: map[string]string{
			"Content-Type":                 "application/json",
			"X-Sub2api-Codex-Image-Stream": "image_generation.completed",
		},
		Body: []byte(`{"prompt":"cat","stream":true}`),
	})
	if err != nil {
		t.Fatalf("direct image DoHTTP: %v", err)
	}
	imgBody, _ := io.ReadAll(imgResp.Body)
	_ = imgResp.Body.Close()
	if !strings.Contains(imgResp.Header.Get("Content-Type"), "text/event-stream") || !strings.Contains(string(imgBody), "image_generation.completed") {
		t.Fatalf("expected synthesized image SSE, got ct=%q body=%q", imgResp.Header.Get("Content-Type"), imgBody)
	}

	// 3. Direct WebSocket non-101 refusal and 101 round-trip.
	wsURL := "ws" + strings.TrimPrefix(upstream.URL, "http") + "/backend-api/codex/responses"
	wsC, _, st401, body401, err := client.DialWSConn(context.Background(), WSSpec{
		AccountID: 101,
		URL:       wsURL,
		Headers:   map[string]string{"Authorization": "Bearer deny"},
	})
	if err != nil || wsC != nil || st401 != http.StatusUnauthorized || !strings.Contains(string(body401), "invalid_token") {
		t.Fatalf("expected 401 direct WS refusal, got conn=%v st=%d body=%q err=%v", wsC, st401, body401, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsConn, _, st101, _, err := client.DialWSConn(ctx, WSSpec{
		AccountID: 101,
		URL:       wsURL,
		Headers:   map[string]string{"Authorization": "Bearer ok"},
	})
	if err != nil || st101 != http.StatusSwitchingProtocols || wsConn == nil {
		t.Fatalf("direct DialWSConn failed: st=%d err=%v", st101, err)
	}
	defer wsConn.CloseNow()
	if err := wsConn.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	_, msg, err := wsConn.Read(ctx)
	if err != nil || string(msg) != "direct:ping" {
		t.Fatalf("direct WS read = %q, err=%v", msg, err)
	}
}
