package groktransport

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/clitransport"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

func TestWrapEgressOnlyMatchesGrokBuild(t *testing.T) {
	mgr := New(Options{AllowPrivateUpstream: true})
	defer mgr.Close()

	base := &http.Client{Transport: http.DefaultTransport}
	other := mgr.WrapEgress("codex", core.Egress{Client: base, AccountID: 7})
	if other.Client != base {
		t.Fatalf("expected non-grok-build plugin egress to remain untouched")
	}

	grok := mgr.WrapEgress(PluginKey, core.Egress{Client: base, AccountID: 7})
	if grok.Client == base {
		t.Fatalf("expected grok-build plugin egress to be wrapped")
	}
	rt, ok := grok.Client.Transport.(*clitransport.RoundTripper)
	if !ok {
		t.Fatalf("expected *clitransport.RoundTripper, got %T", grok.Client.Transport)
	}
	if rt.CookieScope() != "account:7" {
		t.Fatalf("expected account:7 cookie scope, got %q", rt.CookieScope())
	}
}

func TestBridgeHTTPForwarding(t *testing.T) {
	bin, err := ResolveBinary("")
	if err != nil {
		t.Skipf("sub2api-grok-cli not built yet: %v", err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-grok-client-version") != "1.0.45" {
			http.Error(w, "missing version header", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"path":"` + r.URL.Path + `"}`))
	}))
	defer upstream.Close()

	mgr := New(Options{BinaryPath: bin, AllowPrivateUpstream: true})
	defer mgr.Close()

	eg := mgr.WrapEgress(PluginKey, core.Egress{Client: &http.Client{}, AccountID: 42})
	req, err := http.NewRequest(http.MethodPost, upstream.URL+"/v1/responses", strings.NewReader(`{"model":"grok-4.6"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-grok-client-version", "1.0.45")

	resp, err := eg.Client.Do(req)
	if err != nil {
		t.Fatalf("bridge Do failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("unexpected response: status=%d body=%s", resp.StatusCode, string(body))
	}
}

func TestBridgeGzipResponseDecompression(t *testing.T) {
	bin, err := ResolveBinary("")
	if err != nil {
		t.Skipf("sub2api-grok-cli not built yet: %v", err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte(`{"decompressed":true}`))
		_ = gz.Close()
	}))
	defer upstream.Close()

	mgr := New(Options{BinaryPath: bin, AllowPrivateUpstream: true})
	defer mgr.Close()

	eg := mgr.WrapEgress(PluginKey, core.Egress{Client: &http.Client{}, AccountID: 43})
	req, err := http.NewRequest(http.MethodGet, upstream.URL+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := eg.Client.Do(req)
	if err != nil {
		t.Fatalf("bridge Do failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"decompressed":true}` {
		t.Fatalf("expected decompressed json, got %q", string(body))
	}
}

func TestBridgeZstdPreCompression(t *testing.T) {
	mgr := New(Options{AllowPrivateUpstream: true})
	defer mgr.Close()

	small := []byte(`{"model":"grok-4.6","input":"` + strings.Repeat("a", 2048) + `"}`)
	large := []byte(`{"model":"grok-4.6","input":"` + strings.Repeat("a", 68*1024) + `"}`)
	req, _ := http.NewRequest(http.MethodPost, "https://cli-chat-proxy.grok.com/v1/responses", nil)
	req.Header.Set("Content-Type", "application/json")
	if shouldCompressZstd(req, small) {
		t.Fatalf("expected <64KiB JSON POST not to compress with zstd")
	}
	if !shouldCompressZstd(req, large) {
		t.Fatalf("expected >=64KiB JSON POST to cli-chat-proxy.grok.com to compress with zstd")
	}
	compressed := mgr.CompressZstd(large)
	if len(compressed) >= len(large) {
		t.Fatalf("expected compressed size < raw size (%d >= %d)", len(compressed), len(large))
	}
	// Verify streaming Zstandard Frame_Header_Descriptor has Single_Segment=0 (0x20) and Content_Checksum=0 (0x04),
	// and Window_Descriptor (RFC 8878 §3.1.1.1.2) stays within cli-chat-proxy's 2 MiB limit.
	if len(compressed) < 6 || (compressed[4]&0x24) != 0 {
		t.Fatalf("expected streaming zstd FHD with Single_Segment=0 and Content_Checksum=0, got %#x", compressed[4])
	}
	wd := compressed[5]
	winBase := uint64(1) << (10 + (wd >> 3))
	winSize := winBase + (winBase/8)*uint64(wd&0x07)
	if winSize > zstdMaxWindow {
		t.Fatalf("expected zstd window <= %d bytes (2 MiB), got %d (descriptor %#x)", zstdMaxWindow, winSize, wd)
	}
	zr, err := zstd.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("zstd.NewReader: %v", err)
	}
	defer zr.Close()
	decoded, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("zstd decode: %v", err)
	}
	if !bytes.Equal(decoded, large) {
		t.Fatalf("decoded payload mismatch")
	}
}

func TestBridgeAccountCookieScopeIsolation(t *testing.T) {
	mgr := New(Options{AllowPrivateUpstream: true})
	defer mgr.Close()

	rt1 := mgr.RoundTripperForAccount(nil, 101).(*clitransport.RoundTripper)
	rt2 := mgr.RoundTripperForAccount(nil, 202).(*clitransport.RoundTripper)
	if rt1.CookieScope() != "account:101" || rt2.CookieScope() != "account:202" {
		t.Fatalf("unexpected scopes: %q, %q", rt1.CookieScope(), rt2.CookieScope())
	}
}
