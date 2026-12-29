package bridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestWSRefusalBodyBoundedAtOneMiBAndSetOnStdoutLine(t *testing.T) {
	t.Parallel()

	const bridgeTok = "ws-cap-bridge-tok-123456"
	oversized := bytes.Repeat([]byte("A"), (2<<20)+128)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		metaEnc, _ := encodeBridgeMeta(httpResponseMeta{
			Status:  http.StatusUpgradeRequired,
			Headers: [][2]string{{"content-type", "text/plain"}},
		})
		w.Header().Set(HeaderBridgeResp, metaEnc)
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write(oversized)
	}))
	defer srv.Close()

	cli, err := Start(context.Background(), codexConfig(Config{
		AllowPrivate: true,
		UpstreamTransport: &pluginv1.UpstreamTransport{
			Network:   "tcp",
			Address:   strings.TrimPrefix(srv.URL, "http://"),
			Token:     bridgeTok,
			Websocket: true,
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	var observed atomic.Int32
	cli.SetOnStdoutLine(func(_ []byte) { observed.Add(1) })
	fn := cli.OnStdoutLine()
	if fn == nil {
		t.Fatal("expected OnStdoutLine to return bound callback after SetOnStdoutLine")
	}
	fn([]byte(`{"kind":"ping"}`))
	if observed.Load() != 1 {
		t.Fatalf("observed = %d, want 1", observed.Load())
	}

	wsConn, _, status, body, err := cli.DialWSConn(context.Background(), WSSpec{
		AccountID: 1,
		URL:       "wss://chatgpt.com/backend-api/codex/responses",
	})
	if err != nil || wsConn != nil || status != http.StatusUpgradeRequired {
		t.Fatalf("expected 426 refusal, got conn=%v status=%d err=%v", wsConn, status, err)
	}
	if len(body) != maxWSRefusalBodyBytes {
		t.Fatalf("len(refusal body) = %d, want capped %d", len(body), maxWSRefusalBodyBytes)
	}
}

func TestBridgeHTTPDelegatesZstdWithoutEncryptedRectify(t *testing.T) {
	t.Parallel()

	const bridgeTok = "zstd-delegation-bridge-tok"
	var capturedSpec atomic.Value
	var capturedBody atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawMeta, _ := base64.RawURLEncoding.DecodeString(r.Header.Get(HeaderBridgeMeta))
		var spec httpRequestSpec
		_ = json.Unmarshal(rawMeta, &spec)
		body, _ := io.ReadAll(r.Body)
		capturedSpec.Store(spec)
		capturedBody.Store(body)

		metaEnc, _ := encodeBridgeMeta(httpResponseMeta{
			Status:  http.StatusOK,
			Headers: [][2]string{{"content-type", "application/json"}},
		})
		w.Header().Set(HeaderBridgeResp, metaEnc)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	cli, err := Start(context.Background(), codexConfig(Config{
		AllowPrivate: true,
		UpstreamTransport: &pluginv1.UpstreamTransport{
			Network: "tcp",
			Address: strings.TrimPrefix(srv.URL, "http://"),
			Token:   bridgeTok,
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	plain := []byte(`{"model":"gpt-5.4-codex","stream":true,"client_metadata":{"a":"1","b":"2"},"input":[]}`)
	resp, err := cli.DoHTTP(context.Background(), CallSpec{
		AccountID: 19,
		Method:    http.MethodPost,
		URL:       "https://chatgpt.com/backend-api/codex/responses",
		Headers:   map[string]string{"Content-Type": "application/json"},
		Body:      plain,
	})
	if err != nil {
		t.Fatalf("DoHTTP: %v", err)
	}
	_ = resp.Body.Close()

	spec := capturedSpec.Load().(httpRequestSpec)
	if !spec.CompressZstd {
		t.Fatalf("expected spec.CompressZstd=true when EncryptedRectify is absent, got %+v", spec)
	}
	if lookupPairCI(spec.Headers, "content-encoding") != "" {
		t.Fatalf("expected no Go content-encoding header on bridge hop, got %v", spec.Headers)
	}
	if got := capturedBody.Load().([]byte); !bytes.Equal(got, plain) {
		t.Fatalf("expected plain uncompressed JSON on bridge hop, got %q", got)
	}
}

func TestErrLocalWSCapacityDistinctFromErrLocalTransport(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const bridgeTok = "ws-cap-mode-cli-tok"
	bridgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(HeaderBridgeError, LocalCapacityPrefix+"websocket connection limit for this account reached (1)")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer bridgeSrv.Close()

	cliBridge, err := Start(context.Background(), codexConfig(Config{
		AllowPrivate: true,
		UpstreamTransport: &pluginv1.UpstreamTransport{
			Network:   "tcp",
			Address:   strings.TrimPrefix(bridgeSrv.URL, "http://"),
			Token:     bridgeTok,
			Websocket: true,
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer cliBridge.Close()

	_, _, _, _, wsBridgeErr := cliBridge.DialWSConn(ctx, WSSpec{
		AccountID: 88,
		URL:       "wss://chatgpt.com/backend-api/codex/responses",
	})
	if !errors.Is(wsBridgeErr, ErrLocalWSCapacity) || errors.Is(wsBridgeErr, ErrLocalTransport) {
		t.Fatalf("WS capacity err = %v; want ErrLocalWSCapacity without ErrLocalTransport", wsBridgeErr)
	}
}

func TestUniquePluginUnixSocketPathAndCleanup(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p1 := uniquePluginUnixSocketPath(dir)
	p2 := uniquePluginUnixSocketPath(dir)
	if p1 == p2 {
		t.Fatalf("expected distinct socket paths, got %q == %q", p1, p2)
	}
	if !strings.HasPrefix(filepath.Base(p1), "hub-") || !strings.HasSuffix(p1, ".sock") {
		t.Fatalf("unexpected socket path format: %q", p1)
	}
	if err := os.WriteFile(p1, []byte("sock"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanupSocketDir("", p1)
	if _, err := os.Stat(p1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected cleanupSocketDir to remove %q, stat err=%v", p1, err)
	}
}
