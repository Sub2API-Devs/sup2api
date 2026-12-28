package bridge

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
)

func TestDirectSSRFGuardBlocksPrivateCloudMetadataAndSeparatesAllowPrivateProxy(t *testing.T) {
	t.Parallel()

	// 1. buildRequestSpec must NOT enable AllowPrivateProxy when only AllowPrivate is true.
	cOnlyPrivate, err := Start(context.Background(), Config{ForceDirect: true, AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer cOnlyPrivate.Close()

	spec := cOnlyPrivate.buildRequestSpec(http.MethodGet, "https://chatgpt.com/v1", nil, 1, "http://127.0.0.1:8080", "", false, false)
	if !spec.AllowPrivate || spec.AllowPrivateProxy {
		t.Fatalf("expected AllowPrivate=true and AllowPrivateProxy=false, got %+v", spec)
	}

	// AllowPrivate=true + AllowPrivateProxy=false must reject a private proxy in DirectHTTPClient.
	if _, pErr := cOnlyPrivate.DoHTTP(context.Background(), CallSpec{
		AccountID: 1,
		ProxyURL:  "http://127.0.0.1:8080",
		Method:    http.MethodGet,
		URL:       "http://127.0.0.1:18080/ok",
	}); pErr == nil {
		t.Fatal("expected private proxy to be rejected when AllowPrivateProxy=false")
	}

	// 2. Cloud metadata link-local IPs & hostnames must ALWAYS be blocked even when both flags are true.
	cAllPermissive, err := Start(context.Background(), Config{
		ForceDirect:       true,
		AllowPrivate:      true,
		AllowPrivateProxy: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cAllPermissive.Close()
	cAllPermissive.direct.lookupNetIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host == "imds-alias.internal.test" {
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}

	for _, metaURL := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://imds-alias.internal.test/latest/meta-data/",
	} {
		if _, mErr := cAllPermissive.DoHTTP(context.Background(), CallSpec{
			Method: http.MethodGet,
			URL:    metaURL,
		}); mErr == nil {
			t.Fatalf("expected cloud metadata URL %q to be blocked even with AllowPrivate=true", metaURL)
		}
	}
	if _, mErr := cAllPermissive.DoHTTP(context.Background(), CallSpec{
		ProxyURL: "http://169.254.169.254:8080",
		Method:   http.MethodGet,
		URL:      "https://chatgpt.com/backend-api/wham/usage",
	}); mErr == nil {
		t.Fatal("expected cloud metadata proxy IP to be blocked even with AllowPrivateProxy=true")
	}

	// 3. Public-only mode (AllowPrivate=false, AllowPrivateProxy=true):
	//    private/non-public targets, DNS-rebound private IPs, single-label Docker hosts via proxy,
	//    and 30x redirects to private targets must all be blocked.
	var proxyHits atomic.Int32
	mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		if strings.Contains(r.URL.Path, "/redirect-private") {
			w.Header().Set("Location", "http://127.0.0.1:9000/pwn")
			w.WriteHeader(http.StatusFound)
			return
		}
		if strings.Contains(r.URL.Path, "/redirect-single-label") {
			w.Header().Set("Location", "http://valkey:6379/pwn")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxied-ok"))
	}))
	defer mockProxy.Close()

	cPublicTarget, err := Start(context.Background(), Config{
		ForceDirect:       true,
		AllowPrivate:      false,
		AllowPrivateProxy: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cPublicTarget.Close()
	cPublicTarget.direct.lookupNetIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		switch host {
		case "rebind.attacker.test":
			return []netip.Addr{netip.MustParseAddr("10.20.30.40")}, nil
		case "public.example.test":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "127.0.0.1":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		default:
			return []netip.Addr{netip.MustParseAddr("172.18.0.5")}, nil
		}
	}

	blockedTargets := []string{
		"http://localhost:8080/admin",
		"http://127.0.0.1:8080/admin",
		"http://[::1]:8080/admin",
		"http://10.0.0.1/secret",
		"http://172.16.5.4/secret",
		"http://192.168.1.1/secret",
		"http://100.64.0.1/secret",
		"http://0.0.0.0/secret",
		"http://[fc00::1]/secret",
		"http://[fe80::1]/secret",
		"http://valkey:6379/secret",
		"http://rebind.attacker.test/secret",
	}
	for _, target := range blockedTargets {
		if _, bErr := cPublicTarget.DoHTTP(context.Background(), CallSpec{
			ProxyURL: mockProxy.URL,
			Method:   http.MethodGet,
			URL:      target,
		}); bErr == nil {
			t.Fatalf("expected non-public target %q via private proxy to be blocked", target)
		}
	}
	if got := proxyHits.Load(); got != 0 {
		t.Fatalf("expected 0 proxy hits for blocked targets, got %d", got)
	}

	// Redirect from allowed public target to private IP or single-label host must fail when FollowRedirects=true.
	for _, redirPath := range []string{"/redirect-private", "/redirect-single-label"} {
		if _, rErr := cPublicTarget.DoHTTP(context.Background(), CallSpec{
			ProxyURL:        mockProxy.URL,
			FollowRedirects: true,
			Method:          http.MethodGet,
			URL:             "http://public.example.test" + redirPath,
		}); rErr == nil {
			t.Fatalf("expected 302 redirect on %s to non-public target to be blocked", redirPath)
		}
	}

	// Valid public target through allowed private proxy succeeds.
	okResp, err := cPublicTarget.DoHTTP(context.Background(), CallSpec{
		ProxyURL: mockProxy.URL,
		Method:   http.MethodGet,
		URL:      "http://public.example.test/ok",
	})
	if err != nil {
		t.Fatalf("expected public target via allowed private proxy to succeed: %v", err)
	}
	body, _ := io.ReadAll(okResp.Body)
	_ = okResp.Body.Close()
	if string(body) != "proxied-ok" {
		t.Fatalf("unexpected proxied body %q", body)
	}
}

func TestBoundedWSReadLimitAndBoundedDirectImageDecompression(t *testing.T) {
	t.Parallel()

	// 1. Direct image zstd decompression bomb (> 64 MiB decoded) is rejected cleanly.
	var compressedBomb bytes.Buffer
	zw, err := zstd.NewWriter(&compressedBomb)
	if err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 1<<20) // 1 MiB of zeros
	for range 65 {               // 65 MiB > 64 MiB cap
		if _, wErr := zw.Write(chunk); wErr != nil {
			t.Fatal(wErr)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	bombPayload := compressedBomb.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws-oversized" {
			c, aErr := websocket.Accept(w, r, nil)
			if aErr != nil {
				return
			}
			defer c.CloseNow()
			wr, wErr := c.Writer(r.Context(), websocket.MessageText)
			if wErr != nil {
				return
			}
			buf := bytes.Repeat([]byte("A"), 1<<20)
			for range 65 {
				if _, err := wr.Write(buf); err != nil {
					return
				}
			}
			_ = wr.Close()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "zstd")
		_, _ = w.Write(bombPayload)
	}))
	defer srv.Close()

	cli, err := Start(context.Background(), Config{ForceDirect: true, AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	_, imgErr := cli.DoHTTP(context.Background(), CallSpec{
		AccountID: 1,
		Method:    http.MethodPost,
		URL:       srv.URL + "/backend-api/codex/images/generations",
		Headers: map[string]string{
			imageStreamHeader: "image_generation.completed",
		},
	})
	if imgErr == nil || !strings.Contains(imgErr.Error(), "exceeds") {
		t.Fatalf("expected >64 MiB zstd image bomb to be rejected, got %v", imgErr)
	}

	// 2. WebSocket connection read limit is bounded (64 MiB default, never -1 unlimited).
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	wsConn, _, st, _, err := cli.DialWSConn(ctx, WSSpec{
		AccountID: 1,
		URL:       srv.URL + "/ws-oversized",
	})
	if err != nil || st != http.StatusSwitchingProtocols || wsConn == nil {
		t.Fatalf("DialWSConn failed: st=%d err=%v", st, err)
	}
	defer wsConn.CloseNow()

	if _, _, rErr := wsConn.Read(ctx); rErr == nil {
		t.Fatal("expected >64 MiB WebSocket message to be rejected by SetReadLimit")
	}
}

func TestSupervisorStderrRedactsTokensAndCredentials(t *testing.T) {
	t.Parallel()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sup := &supervisor{log: logger}

	rawLine := "sub2api-codex-cli: warning: failed via http://proxy_u1:proxy_p1@10.0.0.2:8080 " +
		"enc=socks5h%3A%2F%2Fenc_user%3Aenc_pass%4010.0.0.3%3A1080 " +
		"key=cxh_adm_secretadminkey12345 ak=cxh_ak_secretacctkey12345 sess=s2h_secretsession12345 " +
		"jwt=eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c " +
		"rt=rt_secret_refresh_token_98765 password=super_secret_pw! " +
		"Authorization: Bearer bearer_secret_tok_999 SUB2API_CODEX_BRIDGE_TOKEN=bridge_tok_secret_123456"

	sup.logStderr(rawLine)
	logged := logBuf.String()

	for _, secret := range []string{
		"proxy_u1",
		"proxy_p1",
		"enc_user",
		"enc_pass",
		"cxh_adm_secretadminkey12345",
		"cxh_ak_secretacctkey12345",
		"s2h_secretsession12345",
		"eyJhbGciOiJSUzI1NiJ9",
		"SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
		"rt_secret_refresh_token_98765",
		"super_secret_pw!",
		"bearer_secret_tok_999",
		"bridge_tok_secret_123456",
	} {
		if strings.Contains(logged, secret) {
			t.Fatalf("stderr log leaked secret %q in %q", secret, logged)
		}
	}
}
