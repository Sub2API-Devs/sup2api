package codextransport

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/clitransport"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

func TestResolveBinaryExplicitMissingFails(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist-codex-cli")
	_, err := ResolveBinary(missing)
	require.Error(t, err)
	require.Contains(t, err.Error(), "does-not-exist-codex-cli")
}

func TestWrapEgressOnlyWrapsCodex(t *testing.T) {
	mgr := New(Options{AllowPrivateUpstream: true})
	defer mgr.Close()

	origClient := &http.Client{}
	other := mgr.WrapEgress("openai", core.Egress{Client: origClient})
	require.Same(t, origClient, other.Client)

	wrapped := mgr.WrapEgress("codex", core.Egress{Client: origClient})
	require.NotSame(t, origClient, wrapped.Client)
	require.IsType(t, &clitransport.RoundTripper{}, wrapped.Client.Transport)
}

func TestHTTPZstdRequestAndStreamingSSEResponseAndRespawn(t *testing.T) {
	bin, err := ResolveBinary("")
	require.NoError(t, err, "workspace sub2api-codex-cli binary must be discoverable")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/codex/responses":
			require.Equal(t, "zstd", r.Header.Get("Content-Encoding"))
			require.Equal(t, "gzip, zstd", r.Header.Get("Accept-Encoding"))
			require.Equal(t, "codex_cli_rs", r.Header.Get("Originator"))

			zr, err := zstd.NewReader(r.Body)
			require.NoError(t, err)
			defer zr.Close()
			plain, err := io.ReadAll(zr)
			require.NoError(t, err)
			require.JSONEq(t, `{"model":"gpt-6-sol","stream":true,"store":false,"input":[]}`, string(plain))

			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("x-codex-primary-used-percent", "33")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"type\":\"response.created\"}\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			_, _ = w.Write([]byte("data: {\"type\":\"response.completed\"}\n\n"))

		case "/oauth/token":
			require.Empty(t, r.Header.Get("Content-Encoding"))
			raw, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.Contains(t, string(raw), `"refresh_reason":"proactive_expiry"`)

			var gzBuf bytes.Buffer
			gz := gzip.NewWriter(&gzBuf)
			_, _ = gz.Write([]byte(`{"access_token":"at_new"}`))
			require.NoError(t, gz.Close())

			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(gzBuf.Bytes())

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := New(Options{BinaryPath: bin, AllowPrivateUpstream: true})
	defer mgr.Close()

	eg := mgr.WrapEgress("codex", core.Egress{Client: &http.Client{}})

	// 1. POST /backend-api/codex/responses compresses body with zstd and streams SSE
	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		srv.URL+"/backend-api/codex/responses",
		strings.NewReader(`{"model":"gpt-6-sol","stream":true,"store":false,"input":[]}`),
	)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Originator", "codex_cli_rs")

	resp, err := eg.Client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "33", resp.Header.Get("x-codex-primary-used-percent"))
	sseBytes, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Contains(t, string(sseBytes), "response.completed")

	// 2. Kill child process and verify automatic respawn + transparent gzip decompression
	require.True(t, mgr.StopActiveProcess())

	oauthReq, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		srv.URL+"/oauth/token",
		strings.NewReader(`{"grant_type":"refresh_token","refresh_reason":"proactive_expiry"}`),
	)
	require.NoError(t, err)
	oauthResp, err := eg.Client.Do(oauthReq)
	require.NoError(t, err)
	defer oauthResp.Body.Close()
	require.Equal(t, http.StatusOK, oauthResp.StatusCode)
	require.Empty(t, oauthResp.Header.Get("Content-Encoding"))
	oauthBody, err := io.ReadAll(oauthResp.Body)
	require.NoError(t, err)
	require.JSONEq(t, `{"access_token":"at_new"}`, string(oauthBody))
}

func TestDialWebSocketUpgradeLargeMessageAndHTTPRejection(t *testing.T) {
	bin, err := ResolveBinary("")
	require.NoError(t, err)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Force-429") == "1" {
			w.Header().Set("x-codex-primary-used-percent", "100")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"quota_exceeded"}}`))
			return
		}
		require.Equal(t, "responses_websockets=2026-02-06", r.Header.Get("OpenAI-Beta"))
		w.Header().Set("x-codex-primary-used-percent", "55")
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(-1)
		typ, msg, err := c.Read(r.Context())
		if err != nil {
			return
		}
		_ = c.Write(r.Context(), typ, []byte("ack:"+strings.Repeat("x", 8)+":"+string(msg[:12])))
		_ = c.Close(websocket.StatusNormalClosure, "")
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/backend-api/codex/responses"
	mgr := New(Options{BinaryPath: bin, AllowPrivateUpstream: true})
	defer mgr.Close()

	// Non-codex returns handled=false
	_, _, handled, err := mgr.DialWebSocket(t.Context(), "openai", wsURL, nil, core.Egress{})
	require.NoError(t, err)
	require.False(t, handled)

	// 101 Upgrade + http:// -> ws:// normalization + >1 MiB UTF-8 payload
	hdr := http.Header{}
	hdr.Set("OpenAI-Beta", "responses_websockets=2026-02-06")
	conn, resp, handled, err := mgr.DialWebSocket(t.Context(), "codex", srv.URL+"/backend-api/codex/responses", hdr, core.Egress{})
	require.NoError(t, err)
	require.True(t, handled)
	require.NotNil(t, resp)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	require.Equal(t, "55", resp.Header.Get("x-codex-primary-used-percent"))
	conn.SetReadLimit(-1)

	big := `{"type":"response.create","pad":"` + strings.Repeat("你", 400_000) + `"}`
	require.Greater(t, len(big), 1024*1024)
	require.NoError(t, conn.Write(t.Context(), websocket.MessageText, []byte(big)))
	typ, reply, err := conn.Read(t.Context())
	require.NoError(t, err)
	require.Equal(t, websocket.MessageText, typ)
	require.True(t, strings.HasPrefix(string(reply), "ack:xxxxxxxx:{\"type\":\"res"))
	_ = conn.Close(websocket.StatusNormalClosure, "")

	// 429 Handshake rejection preserves status, quota headers, and error body
	rejHdr := http.Header{}
	rejHdr.Set("X-Force-429", "1")
	conn2, rejResp, handled, err := mgr.DialWebSocket(context.Background(), "codex", wsURL, rejHdr, core.Egress{})
	require.Error(t, err)
	require.True(t, handled)
	require.Nil(t, conn2)
	require.NotNil(t, rejResp)
	require.Equal(t, http.StatusTooManyRequests, rejResp.StatusCode)
	require.Equal(t, "100", rejResp.Header.Get("x-codex-primary-used-percent"))
	rejBody, err := io.ReadAll(rejResp.Body)
	require.NoError(t, err)
	_ = rejResp.Body.Close()
	require.JSONEq(t, `{"error":{"message":"quota_exceeded"}}`, string(rejBody))
}
