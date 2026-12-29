package bridge_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/subhub/clibin"
)

const (
	responsesPath = "/backend/responses"
	maxConnsHdr   = "X-Sub2api-Ws-Max-Conns"
)

// stubOptions injects a cookie report, a connection cap and an internal frame field, as a platform's helper has them.
var stubOptions = bridgetest.Options{
	WSMaxConnsHeader: maxConnsHdr,
	StdoutEvent: func(ev bridgetest.Event) map[string]any {
		if ev.Kind != bridgetest.EventHeaders {
			return nil
		}
		return map[string]any{"kind": ev.Kind, "scope": ev.Call.CookieScope, "status": ev.Status, "set_cookies": ev.Header.Values("Set-Cookie")}
	},
	ClientFrame: func(frame []byte) ([]byte, error) {
		return bytes.Replace(frame, []byte(`,"__internal":"{}"`), nil, 1), nil
	},
	HTTP: func(w http.ResponseWriter, _ *http.Request, call bridgetest.Call) bool {
		if call.Header("X-Sub2api-Refuse") == "" {
			return false
		}
		bridgetest.WriteError(w, http.StatusServiceUnavailable, bridge.LocalStatePrefix+"refused via http://u:leak-p@h/")
		return true
	},
	HTTPAnswer: func(w http.ResponseWriter, call bridgetest.Call, resp *http.Response) bool {
		if call.Header("X-Sub2api-Shout") == "" {
			return false
		}
		body, _ := bridgetest.DecodeBody(resp.Body, resp.Header.Get("Content-Encoding"))
		header := resp.Header.Clone()
		header.Del("Content-Length")
		header.Set("Content-Type", "text/shout")
		bridgetest.SetResponseMeta(w, resp.StatusCode, resp.Proto, header)
		_, _ = w.Write(bytes.ToUpper(body))
		return true
	},
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestBridgeHTTPForwardsBodyStripsInternalHeadersAndReportsCookies(t *testing.T) {
	t.Parallel()

	var internalHeaders atomic.Int32
	var gotBody atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name := range r.Header {
			if strings.HasPrefix(strings.ToLower(name), "x-sub2api-") {
				internalHeaders.Add(1)
			}
		}
		if r.Header.Get("Cookie") != "" {
			internalHeaders.Add(1)
		}
		body, _ := io.ReadAll(r.Body)
		gotBody.Store(string(body))
		http.SetCookie(w, &http.Cookie{Name: "cf_bm", Value: "v1", Path: "/"})
		_, _ = w.Write([]byte(`{"id":"resp_1"}`))
	}))
	defer upstream.Close()

	client := bridgetest.NewClient(t, stubOptions)
	lines := make(chan string, 4)
	client.SetOnStdoutLine(func(line []byte) { lines <- string(line) })
	const body = `{"model":"m-1","input":[]}`
	for range 2 {
		resp, err := client.DoHTTP(testCtx(t), bridge.CallSpec{
			AccountID: 101, Method: http.MethodPost, URL: upstream.URL + responsesPath, Body: []byte(body),
			Headers: map[string]string{"Content-Type": "application/json", "X-Sub2api-Turn-Anchor": "anchor-1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(got) != `{"id":"resp_1"}` || gotBody.Load() != body {
			t.Fatalf("status %d, answer %q, upstream body %q", resp.StatusCode, got, gotBody.Load())
		}
		line := gjson.Parse(<-lines)
		if line.Get("kind").Str != "headers" || line.Get("scope").Str != "account:101" || !strings.HasPrefix(line.Get("set_cookies.0").Str, "cf_bm=v1") {
			t.Fatalf("stdout line = %s", line.Raw)
		}
	}
	if n := internalHeaders.Load(); n != 0 {
		t.Fatalf("upstream saw %d internal or cookie headers; the bridge keeps no cookie jar", n)
	}
}

func TestBridgeUsesAccountProxyAndNeverLeaksItsCredentials(t *testing.T) {
	t.Parallel()

	var proxied atomic.Value
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Store(r.URL.String())
		_, _ = w.Write([]byte("via-proxy"))
	}))
	defer proxy.Close()

	client := bridgetest.NewClient(t, stubOptions)
	resp, err := client.DoHTTP(testCtx(t), bridge.CallSpec{AccountID: 1, ProxyURL: proxy.URL, Method: http.MethodGet, URL: "http://upstream.invalid/ok"})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "via-proxy" || proxied.Load() != "http://upstream.invalid/ok" {
		t.Fatalf("body %q, proxy saw %v", body, proxied.Load())
	}

	for _, bad := range []string{
		"http://leak-user:leak-pass@bad host:99999",
		"ftp://leak-user:leak-pass@127.0.0.1:21",
		"http://leak-user:leak-pass@127.0.0.1:1",
	} {
		_, err := client.DoHTTP(testCtx(t), bridge.CallSpec{AccountID: 1, ProxyURL: bad, Method: http.MethodGet, URL: "http://upstream.invalid/"})
		if err == nil || strings.Contains(err.Error(), "leak-") {
			t.Fatalf("proxy %q: err = %v", bad, err)
		}
	}
}

func TestBridgeInjectedHTTPAnswers(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("quiet"))
	}))
	defer upstream.Close()

	client := bridgetest.NewClient(t, stubOptions)
	resp, err := client.DoHTTP(testCtx(t), bridge.CallSpec{
		AccountID: 1, Method: http.MethodPost, URL: upstream.URL, Headers: map[string]string{"X-Sub2api-Shout": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "QUIET" || resp.Header.Get("Content-Type") != "text/shout" {
		t.Fatalf("answer %q with %v", body, resp.Header)
	}
	_, err = client.DoHTTP(testCtx(t), bridge.CallSpec{AccountID: 1, URL: upstream.URL, Headers: map[string]string{"X-Sub2api-Refuse": "1"}})
	if !errors.Is(err, bridge.ErrLocalTransport) || strings.Contains(err.Error(), "leak-p") {
		t.Fatalf("injected refusal: err = %v", err)
	}
}

// The stand-in executable must satisfy the real supervisor.
func TestFakeCLIUnderTheRealSupervisor(t *testing.T) {
	const tokenEnv = "ACME_BRIDGE_TOKEN"
	fake := bridgetest.FakeCLI{TokenEnv: tokenEnv, Version: "9.9-fake", Options: stubOptions}
	if os.Getenv("ACME_FAKE_CLI") == "1" {
		args := os.Args
		if err := fake.Run(args[slices.Index(args, "serve"):]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	t.Setenv("ACME_FAKE_CLI", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("up")) }))
	defer upstream.Close()
	client, err := bridge.Start(testCtx(t), bridge.Config{
		BinarySpec: clibin.Spec{BinaryName: "acme-helper", AppDirName: "acme-hub"}, BridgeTokenEnv: tokenEnv,
		CLIBin: os.Args[0], ArgsPrefix: []string{"-test.run=^TestFakeCLIUnderTheRealSupervisor$", "--", "serve"},
		ExtraInheritedEnv: []string{"ACME_FAKE_CLI"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if h := client.Health(); !h.Healthy || h.Version != "9.9-fake" {
		t.Fatalf("health = %+v", h)
	}
	resp, err := client.DoHTTP(testCtx(t), bridge.CallSpec{AccountID: 1, URL: upstream.URL})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "up" {
		t.Fatalf("body = %q", body)
	}
}

func TestBridgeWebSocketRelayRefusalAndPerAccountCap(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer deny" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write(bytes.Repeat([]byte("x"), 4096))
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, msg, err := c.Read(context.Background())
			if err != nil {
				return
			}
			if string(msg) == "bye" {
				_ = c.Close(websocket.StatusPolicyViolation, "done")
				return
			}
			_ = c.Write(context.Background(), typ, append([]byte("echo:"), msg...))
		}
	}))
	defer upstream.Close()

	client, ctx := bridgetest.NewClient(t, stubOptions), testCtx(t)
	dial := func(auth string) (*websocket.Conn, int, []byte, error) {
		conn, _, status, body, err := client.DialWSConn(ctx, bridge.WSSpec{
			AccountID: 88, URL: upstream.URL + responsesPath,
			Headers: map[string]string{"Authorization": "Bearer " + auth, maxConnsHdr: "1"},
		})
		return conn, status, body, err
	}

	if conn, status, body, err := dial("deny"); err != nil || conn != nil || status != http.StatusUnauthorized || len(body) != 4096 {
		t.Fatalf("refusal: conn=%v status=%d body=%d bytes err=%v", conn, status, len(body), err)
	}
	conn, status, _, err := dial("ok")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dial: status=%d err=%v", status, err)
	}
	if _, _, _, err := dial("ok"); !errors.Is(err, bridge.ErrLocalWSCapacity) || errors.Is(err, bridge.ErrLocalTransport) {
		t.Fatalf("second connection: err = %v, want ErrLocalWSCapacity", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"client_metadata":{"a":"1","__internal":"{}"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, msg, err := conn.Read(ctx); err != nil || string(msg) != `echo:{"client_metadata":{"a":"1"}}` {
		t.Fatalf("echo = %q, err=%v", msg, err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte("bye")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("upstream close code was not passed on: %v", err)
	}
	// The slot is free again once the relay has ended.
	for {
		again, _, _, err := dial("ok")
		if err == nil {
			_ = again.CloseNow()
			return
		}
		if !errors.Is(err, bridge.ErrLocalWSCapacity) || ctx.Err() != nil {
			t.Fatalf("dial after release: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestBridgeWebSocketReadLimitIsBounded(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		wr, err := c.Writer(r.Context(), websocket.MessageText)
		if err != nil {
			return
		}
		chunk := bytes.Repeat([]byte("A"), 1<<20)
		for range 65 { // 65 MiB, above the 64 MiB default
			if _, err := wr.Write(chunk); err != nil {
				return
			}
		}
		_ = wr.Close()
	}))
	defer upstream.Close()

	ctx := testCtx(t)
	conn, _, status, _, err := bridgetest.NewClient(t, stubOptions).DialWSConn(ctx, bridge.WSSpec{AccountID: 1, URL: upstream.URL})
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dial: status=%d err=%v", status, err)
	}
	defer conn.CloseNow()
	if _, _, err := conn.Read(ctx); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("read of a 65 MiB message: err = %v, want the read limit", err)
	}
}
