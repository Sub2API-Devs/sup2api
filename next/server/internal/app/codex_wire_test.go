package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pkgsig"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

type recordedCodexWireCall struct {
	Method          string
	Host            string
	Path            string
	Proto           string
	ALPN            string
	SNI             string
	TLSVersion      uint16
	Headers         http.Header
	RawWireBytes    []byte
	Body            []byte
	WSFrames        [][]byte
	ContentEncoding string
}

type mockCodexWireUpstream struct {
	t      *testing.T
	tlsSrv *httptest.Server
	prxSrv *httptest.Server
	caPEM  string

	mu           sync.Mutex
	connectHosts []string
	devicePolled map[string]bool
	authCalls    []recordedCodexWireCall
	httpCalls    []recordedCodexWireCall
	wsHandshakes []recordedCodexWireCall
	wsTurnFrames []string
}

func newMockCodexWireUpstream(t *testing.T) *mockCodexWireUpstream {
	t.Helper()
	m := &mockCodexWireUpstream{
		t:            t,
		devicePolled: map[string]bool{},
	}

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Hour)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "sub2api-codex-wire-test-ca"},
		NotBefore:             now,
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(t.TempDir(), "codex-test-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	m.caPEM = caFile

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "chatgpt.com"},
		DNSNames:     []string{"chatgpt.com", "auth.openai.com"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    now,
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafKeyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	tlsCert, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: leafKeyDER}),
	)
	if err != nil {
		t.Fatal(err)
	}

	tlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(m.serveHTTPS))
	tlsSrv.EnableHTTP2 = true
	tlsSrv.TLS = &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
		MinVersion:   tls.VersionTLS12,
	}
	tlsSrv.StartTLS()
	t.Cleanup(tlsSrv.Close)
	m.tlsSrv = tlsSrv

	targetAddr := tlsSrv.Listener.Addr().String()
	prxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		m.mu.Lock()
		m.connectHosts = append(m.connectHosts, r.Host)
		m.mu.Unlock()

		upConn, err := net.DialTimeout("tcp", targetAddr, 5*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upConn.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		clientConn, brw, err := hj.Hijack()
		if err != nil {
			_ = upConn.Close()
			return
		}
		_, _ = brw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = brw.Flush()

		go func() {
			defer upConn.Close()
			defer clientConn.Close()
			if n := brw.Reader.Buffered(); n > 0 {
				buf := make([]byte, n)
				_, _ = io.ReadFull(brw.Reader, buf)
				_, _ = upConn.Write(buf)
			}
			_, _ = io.Copy(upConn, clientConn)
		}()
		go func() {
			defer upConn.Close()
			defer clientConn.Close()
			_, _ = io.Copy(clientConn, upConn)
		}()
	}))
	t.Cleanup(prxSrv.Close)
	m.prxSrv = prxSrv
	return m
}

func (m *mockCodexWireUpstream) recordCall(r *http.Request) recordedCodexWireCall {
	raw, _ := io.ReadAll(r.Body)
	enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	plain := raw
	if enc == "zstd" {
		zr, err := zstd.NewReader(bytes.NewReader(raw))
		if err == nil {
			plain, _ = io.ReadAll(zr)
			zr.Close()
		}
	}
	var alpn, sni string
	var tlsVer uint16
	if r.TLS != nil {
		alpn = r.TLS.NegotiatedProtocol
		sni = r.TLS.ServerName
		tlsVer = r.TLS.Version
	}
	return recordedCodexWireCall{
		Method:          r.Method,
		Host:            r.Host,
		Path:            r.URL.Path,
		Proto:           r.Proto,
		ALPN:            alpn,
		SNI:             sni,
		TLSVersion:      tlsVer,
		Headers:         r.Header.Clone(),
		RawWireBytes:    raw,
		Body:            plain,
		ContentEncoding: enc,
	}
}

func wireIDToken(accountID, email, plan string) string {
	seg := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	return seg(map[string]any{"alg": "none"}) + "." + seg(map[string]any{
		"email":                       email,
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": accountID, "chatgpt_plan_type": plan},
	}) + ".sig"
}

func (m *mockCodexWireUpstream) serveHTTPS(w http.ResponseWriter, r *http.Request) {
	host, _, _ := strings.Cut(r.Host, ":")
	if host == "" && r.TLS != nil {
		host = r.TLS.ServerName
	}
	if host == "auth.openai.com" {
		call := m.recordCall(r)
		m.mu.Lock()
		m.authCalls = append(m.authCalls, call)
		idx := len(m.authCalls)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_auth_id": fmt.Sprintf("dev-%d", idx),
				"user_code":      "WIRE-1234",
				"interval":       "1",
			})
		case "/api/accounts/deviceauth/token":
			devID := gjson.GetBytes(call.Body, "device_auth_id").String()
			m.mu.Lock()
			ok := m.devicePolled[devID]
			m.devicePolled[devID] = true
			m.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"authorization_code": "authcode-" + devID,
				"code_verifier":      "verifier-" + devID,
			})
		case "/oauth/token":
			vals, _ := url.ParseQuery(string(call.Body))
			code := vals.Get("code")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "at-wire-" + code,
				"refresh_token": "rt-wire-" + code,
				"id_token":      wireIDToken("acct-wire-1", "wire@example.com", "pro"),
				"expires_in":    86400,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return
	}

	if r.URL.Path == "/backend-api/codex/responses" && r.Method == http.MethodGet {
		var alpn, sni string
		var tlsVer uint16
		if r.TLS != nil {
			alpn = r.TLS.NegotiatedProtocol
			sni = r.TLS.ServerName
			tlsVer = r.TLS.Version
		}
		hs := recordedCodexWireCall{
			Method:     r.Method,
			Host:       r.Host,
			Path:       r.URL.Path,
			Proto:      r.Proto,
			ALPN:       alpn,
			SNI:        sni,
			TLSVersion: tlsVer,
			Headers:    r.Header.Clone(),
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			CompressionMode: websocket.CompressionContextTakeover,
		})
		if err != nil {
			m.t.Logf("mock upstream websocket.Accept failed: %v", err)
			return
		}
		conn.SetReadLimit(16 << 20)
		defer conn.CloseNow()
		m.mu.Lock()
		m.wsHandshakes = append(m.wsHandshakes, hs)
		m.mu.Unlock()

		ctx := context.Background()
		for turn := 1; ; turn++ {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			m.mu.Lock()
			m.wsTurnFrames = append(m.wsTurnFrames, string(data))
			m.mu.Unlock()

			model := gjson.GetBytes(data, "model").String()
			respID := fmt.Sprintf("resp_ws_%d", turn)
			msgID := fmt.Sprintf("msg_ws_%d", turn)
			send := func(v map[string]any) bool {
				b, _ := json.Marshal(v)
				return conn.Write(ctx, websocket.MessageText, b) == nil
			}
			if !send(map[string]any{"type": "response.created", "sequence_number": 0, "response": map[string]any{"id": respID, "object": "response", "status": "in_progress", "model": model, "output": []any{}}}) {
				return
			}
			if !send(map[string]any{"type": "response.output_text.delta", "sequence_number": 1, "item_id": msgID, "output_index": 0, "content_index": 0, "delta": fmt.Sprintf("ws-ok-%d", turn)}) {
				return
			}
			if !send(map[string]any{"type": "response.completed", "sequence_number": 2, "response": map[string]any{
				"id": respID, "object": "response", "status": "completed", "model": model,
				"output": []any{map[string]any{"type": "message", "id": msgID, "status": "completed", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": fmt.Sprintf("ws-ok-%d", turn), "annotations": []any{}}}}},
				"usage":  map[string]any{"input_tokens": 30, "output_tokens": 12, "input_tokens_details": map[string]any{"cached_tokens": 6}, "total_tokens": 42},
			}}) {
				return
			}
		}
	}

	if r.URL.Path == "/backend-api/codex/responses" && r.Method == http.MethodPost {
		call := m.recordCall(r)
		m.mu.Lock()
		m.httpCalls = append(m.httpCalls, call)
		idx := len(m.httpCalls)
		m.mu.Unlock()

		if !gjson.GetBytes(call.Body, "stream").Bool() || gjson.GetBytes(call.Body, "store").Bool() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"detail":"Codex backend requires stream=true and store=false"}`)
			return
		}

		cookieTag := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		resetUnix := strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Set-Cookie", fmt.Sprintf("__cf_bm=cf_bm_%s; Path=/; Domain=.chatgpt.com; Secure; HttpOnly", cookieTag))
		w.Header().Set("X-Codex-Primary-Used-Percent", "37.5")
		w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
		w.Header().Set("X-Codex-Primary-Reset-At", resetUnix)
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)

		model := gjson.GetBytes(call.Body, "model").String()
		respID := fmt.Sprintf("resp_http_%d", idx)
		msgID := fmt.Sprintf("msg_http_%d", idx)
		emit := func(typ string, payload map[string]any) {
			payload["type"] = typ
			b, _ := json.Marshal(payload)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
			if fl != nil {
				fl.Flush()
			}
		}

		hasImageTool := gjson.GetBytes(call.Body, "tools.0.type").String() == "image_generation"
		baseResp := func(status string) map[string]any {
			out := map[string]any{"id": respID, "object": "response", "created_at": time.Now().Unix(), "status": status, "model": model, "output": []any{}}
			if hasImageTool {
				out["tools"] = []any{map[string]any{"type": "image_generation", "model": "gpt-image-2-codex", "size": "auto"}}
			}
			return out
		}
		emit("response.created", map[string]any{"response": baseResp("in_progress")})
		outIdx := 0
		if hasImageTool {
			emit("response.output_item.done", map[string]any{
				"output_index": 0,
				"item": map[string]any{
					"id": "ig_" + msgID, "type": "image_generation_call", "status": "completed",
					"background": "opaque", "output_format": "png", "quality": "low", "size": "1024x1024", "result": "d2lyZS1pbWFnZQ==",
				},
			})
			outIdx = 1
		}
		text := fmt.Sprintf("http-ok-%d", idx)
		emit("response.output_text.delta", map[string]any{"item_id": msgID, "output_index": outIdx, "content_index": 0, "delta": text})
		emit("response.output_item.done", map[string]any{
			"output_index": outIdx,
			"item": map[string]any{
				"type": "message", "id": msgID, "status": "completed", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
			},
		})
		completed := baseResp("completed")
		completed["usage"] = map[string]any{
			"input_tokens": 25, "output_tokens": 9,
			"input_tokens_details":  map[string]any{"cached_tokens": 5},
			"output_tokens_details": map[string]any{"reasoning_tokens": 0},
			"total_tokens":          34,
		}
		if hasImageTool {
			completed["tool_usage"] = map[string]any{
				"image_gen": map[string]any{
					"input_tokens": 10, "output_tokens": 200,
					"input_tokens_details":  map[string]any{"text_tokens": 10, "image_tokens": 0},
					"output_tokens_details": map[string]any{"text_tokens": 0, "image_tokens": 200},
					"total_tokens":          210,
				},
			}
		}
		emit("response.completed", map[string]any{"response": completed})
		return
	}

	w.WriteHeader(http.StatusNotFound)
}

func buildSignedCodexPluginBundle(t *testing.T, builtinDir string) string {
	t.Helper()
	_, thisFile, _, _ := goruntime.Caller(0)
	serverDir := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	codexDir := filepath.Clean(filepath.Join(serverDir, "..", "plugins", "codex"))

	manifestBytes, err := os.ReadFile(filepath.Join(codexDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		t.Fatal(err)
	}

	binTmp := filepath.Join(t.TempDir(), "codex-plugin")
	if goruntime.GOOS == "windows" {
		binTmp += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", binTmp, ".")
	cmd.Dir = codexDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build codex plugin: %v\n%s", err, out)
	}
	binBytes, err := os.ReadFile(binTmp)
	if err != nil {
		t.Fatal(err)
	}

	files := map[string][]byte{
		"manifest.json": manifestBytes,
	}
	binEntry := strings.NewReplacer("{os}", goruntime.GOOS, "{arch}", goruntime.GOARCH).Replace(m.Entry.GRPC.Binaries)
	if goruntime.GOOS == "windows" && !strings.HasSuffix(binEntry, ".exe") {
		binEntry += ".exe"
	}
	files[binEntry] = binBytes

	if m.Icon != "" {
		if iconBytes, err := os.ReadFile(filepath.Join(codexDir, filepath.FromSlash(m.Icon))); err == nil {
			files[m.Icon] = iconBytes
		} else {
			files[m.Icon] = []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)
		}
	}
	if m.UI != nil && m.UI.Native != nil && m.UI.Native.Entry != "" {
		entryRel := m.UI.Native.Entry
		if uiBytes, err := os.ReadFile(filepath.Join(codexDir, filepath.FromSlash(entryRel))); err == nil {
			files[entryRel] = uiBytes
		} else {
			files[entryRel] = []byte("export function register() {}\n")
		}
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const keyID = "codex-wire-dev"
	sig, err := pkgsig.Sign(files, m.Publisher, keyID, priv)
	if err != nil {
		t.Fatal(err)
	}
	sigBytes, err := json.Marshal(sig)
	if err != nil {
		t.Fatal(err)
	}
	files[pkgsig.SignatureFile] = sigBytes

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for _, p := range paths {
		fw, err := zw.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(files[p]); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	pkgName := fmt.Sprintf("%s-%s.s2plugin", m.Key, m.Version)
	if err := os.WriteFile(filepath.Join(builtinDir, pkgName), zipBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(builtinDir, "install-only.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	return keyID + "=" + pubB64
}

func assertCodex0172Headers(t *testing.T, what string, h http.Header, wantToken, wantModelHint string, isWS bool) {
	t.Helper()
	if got := h.Get("Authorization"); got != "Bearer "+wantToken {
		t.Fatalf("%s: authorization=%q, want Bearer %s", what, got, wantToken)
	}
	if got := h.Get("Chatgpt-Account-Id"); got != "acct-wire-1" {
		t.Fatalf("%s: chatgpt-account-id=%q", what, got)
	}
	if got := h.Get("Originator"); got != "codex_cli_rs" {
		t.Fatalf("%s: originator=%q", what, got)
	}
	if got := h.Get("Version"); got != "0.172.0" {
		t.Fatalf("%s: version=%q", what, got)
	}
	if ua := h.Get("User-Agent"); !strings.HasPrefix(ua, "codex_cli_rs/0.172.0 (") {
		t.Fatalf("%s: user-agent=%q", what, ua)
	}
	sid := h.Get("Session-Id")
	tid := h.Get("Thread-Id")
	cid := h.Get("X-Client-Request-Id")
	if len(sid) != 36 || len(tid) != 36 || tid != cid {
		t.Fatalf("%s: session-id=%q thread-id=%q x-client-request-id=%q", what, sid, tid, cid)
	}
	if got := h.Get("X-Codex-Window-Id"); got != tid+":0" {
		t.Fatalf("%s: x-codex-window-id=%q, want %s:0", what, got, tid)
	}
	tm := h.Get("X-Codex-Turn-Metadata")
	if gjson.Get(tm, "turn_id").String() == "" {
		t.Fatalf("%s: x-codex-turn-metadata=%q", what, tm)
	}
	if got := h.Get("X-Codex-Beta-Features"); got != "remote_compaction_v2" {
		t.Fatalf("%s: x-codex-beta-features=%q", what, got)
	}
	if got := h.Get("X-Codex-Routing-Hint"); got != wantModelHint {
		t.Fatalf("%s: x-codex-routing-hint=%q, want %q", what, got, wantModelHint)
	}
	if got := h.Get("X-Codex-Exclude"); got != "tools,usage.attribution" {
		t.Fatalf("%s: x-codex-exclude=%q", what, got)
	}
	if got := h.Get("X-Codex-Exclude-Stream-Fields"); got != "delta.sequence_number,reasoning.added.encrypted_content" {
		t.Fatalf("%s: x-codex-exclude-stream-fields=%q", what, got)
	}
	for _, forbidden := range []string{"Session_id", "Conversation_id", "X-Codex-Installation-Id"} {
		if got := h.Get(forbidden); got != "" {
			t.Fatalf("%s: unexpected forbidden header %s=%q", what, forbidden, got)
		}
	}
	if isWS {
		if got := h.Get("Openai-Beta"); got != "responses_websockets=2026-02-06" {
			t.Fatalf("%s: openai-beta=%q", what, got)
		}
		if h.Get("Accept") != "" || h.Get("Content-Type") != "" {
			t.Fatalf("%s: unexpected accept/content-type on WS handshake: %v", what, h)
		}
	} else {
		if h.Get("Accept") != "text/event-stream" || h.Get("Content-Type") != "application/json" {
			t.Fatalf("%s: accept=%q content-type=%q", what, h.Get("Accept"), h.Get("Content-Type"))
		}
		if got := h.Get("Accept-Encoding"); got != "gzip, zstd" {
			t.Fatalf("%s: accept-encoding=%q, want 'gzip, zstd'", what, got)
		}
	}
}

func assertCodex0172Body(t *testing.T, what string, raw []byte, isWS bool) gjson.Result {
	t.Helper()
	if !gjson.ValidBytes(raw) {
		t.Fatalf("%s: invalid JSON body: %q", what, raw)
	}
	j := gjson.ParseBytes(raw)
	if j.Get("store").Raw != "false" || j.Get("stream").Raw != "true" {
		t.Fatalf("%s: store=%s stream=%s in %s", what, j.Get("store").Raw, j.Get("stream").Raw, raw)
	}
	for _, forbidden := range []string{"instructions", "temperature", "max_output_tokens", "max_completion_tokens", "user", "metadata", "truncation"} {
		if j.Get(forbidden).Exists() {
			t.Fatalf("%s: forbidden field %q still present in %s", what, forbidden, raw)
		}
	}
	if !isWS && j.Get("previous_response_id").Exists() {
		t.Fatalf("%s: previous_response_id must not exist on HTTP: %s", what, raw)
	}
	if !j.Get("input").IsArray() {
		t.Fatalf("%s: input must be an array: %s", what, raw)
	}
	if !j.Get("tool_choice").Exists() || !j.Get("parallel_tool_calls").Exists() {
		t.Fatalf("%s: missing tool_choice or parallel_tool_calls: %s", what, raw)
	}
	hasEncrypted := false
	for _, inc := range j.Get("include").Array() {
		if inc.String() == "reasoning.encrypted_content" {
			hasEncrypted = true
		}
	}
	if !hasEncrypted {
		t.Fatalf("%s: include missing reasoning.encrypted_content: %s", what, raw)
	}
	if j.Get("prompt_cache_key").String() == "" {
		t.Fatalf("%s: missing prompt_cache_key: %s", what, raw)
	}
	cm := j.Get("client_metadata")
	for _, key := range []string{"x-codex-installation-id", "session_id", "thread_id", "turn_id", "x-codex-window-id", "x-codex-turn-metadata"} {
		if cm.Get(key).String() == "" {
			t.Fatalf("%s: client_metadata missing %s: %s", what, key, raw)
		}
	}
	if j.Get("prompt_cache_key").String() != cm.Get("session_id").String() {
		t.Fatalf("%s: prompt_cache_key=%q, want session_id %q", what, j.Get("prompt_cache_key").String(), cm.Get("session_id").String())
	}
	tm := gjson.Parse(cm.Get("x-codex-turn-metadata").String())
	if tm.Get("sandbox").String() == "" || len(tm.Get("context_window_id").String()) != 36 || tm.Get("turn_started_at_unix_ms").Int() <= 0 {
		t.Fatalf("%s: turn_metadata missing sandbox, context_window_id, or turn_started_at_unix_ms: %s", what, cm.Get("x-codex-turn-metadata").String())
	}
	if isWS && cm.Get("x-codex-ws-stream-request-start-ms").String() == "" {
		t.Fatalf("%s: WS frame missing x-codex-ws-stream-request-start-ms: %s", what, raw)
	}
	return j
}

// TestCodexEndToEndWireAlignment boots a complete standalone Core node with
// PostgreSQL, Redis, the real compiled codex plugin (0.3.0) and the real Rust
// sub2api-codex-cli transport process, driving OAuth login, console account
// test, client HTTP (/v1/responses streaming & non-streaming,
// /v1/chat/completions, /v1/images/generations) and client WebSocket
// (/v1/responses multi-turn) through an HTTP CONNECT proxy to a TLS HTTP/2 +
// WebSocket upstream.
func TestCodexEndToEndWireAlignment(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	up := newMockCodexWireUpstream(t)
	t.Setenv("CODEX_CA_CERTIFICATE", up.caPEM)

	workDir, err := os.MkdirTemp("", "s2w-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	builtinDir := filepath.Join(workDir, "builtin")
	if err := os.MkdirAll(builtinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	trustKey := buildSignedCodexPluginBundle(t, builtinDir)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	coreAddr := ln.Addr().String()
	_ = ln.Close()

	const (
		adminEmail = "admin@codex-wire.test"
		adminPass  = "Codex-Wire-Admin-Pass-123!"
	)
	cfg := &config.Config{
		HTTPAddr:               coreAddr,
		PublicURL:              "http://" + coreAddr,
		NodeID:                 "codex-wire-node",
		DatabaseURL:            testutil.DSN(db),
		RedisURL:               "redis://" + mr.Addr(),
		MasterKey:              bytes.Repeat([]byte{7}, 32),
		BootstrapAdminEmail:    adminEmail,
		BootstrapAdminPassword: adminPass,
		AllowPrivateUpstream:   true,
		Plugins: config.PluginConfig{
			DataDir:            filepath.Join(workDir, "p"),
			RunDir:             filepath.Join(workDir, "r"),
			BuiltinDir:         builtinDir,
			DevMode:            true,
			VerifySignatures:   true,
			OfficialRootKeys:   []string{trustKey},
			EgressAllowPrivate: true,
			MaxPackageBytes:    64 << 20,
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, cfg, "0.1.305", slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("core node did not shut down within 15s")
		}
	})

	baseURL := "http://" + coreAddr
	httpCli := &http.Client{Timeout: 30 * time.Second}

	deadline := time.Now().Add(30 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for core /healthz 200 (builtin codex convergence)")
		}
		select {
		case err := <-done:
			t.Fatalf("core exited early: %v", err)
		default:
		}
		resp, err := httpCli.Get(baseURL + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}

	var token string
	apiCall := func(method, path string, body any) (int, gjson.Result) {
		t.Helper()
		doOnce := func(proof string) (int, []byte) {
			var rdr io.Reader
			if body != nil {
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				rdr = bytes.NewReader(raw)
			}
			req, err := http.NewRequest(method, baseURL+"/api/v1"+path, rdr)
			if err != nil {
				t.Fatal(err)
			}
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			if proof != "" {
				req.Header.Set("X-Verify-Proof", proof)
			}
			resp, err := httpCli.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			defer resp.Body.Close()
			out, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, out
		}
		status, raw := doOnce("")
		if status == http.StatusForbidden && gjson.GetBytes(raw, "error.code").String() == "verification_required" {
			det := gjson.GetBytes(raw, "error.details")
			vBody, _ := json.Marshal(map[string]string{
				"scope":    det.Get("scope").String(),
				"context":  det.Get("context").String(),
				"method":   "password",
				"password": adminPass,
			})
			vReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/me/verify", bytes.NewReader(vBody))
			vReq.Header.Set("Content-Type", "application/json")
			vReq.Header.Set("Authorization", "Bearer "+token)
			vResp, err := httpCli.Do(vReq)
			if err != nil {
				t.Fatal(err)
			}
			vRaw, _ := io.ReadAll(vResp.Body)
			_ = vResp.Body.Close()
			if vResp.StatusCode != http.StatusOK {
				t.Fatalf("step-up verify failed: %d %s", vResp.StatusCode, vRaw)
			}
			if fresh := gjson.GetBytes(vRaw, "data.access_token").String(); fresh != "" {
				token = fresh
			}
			status, raw = doOnce(gjson.GetBytes(vRaw, "data.proof").String())
		}
		return status, gjson.ParseBytes(raw)
	}
	mustOK := func(method, path string, body any) gjson.Result {
		t.Helper()
		status, res := apiCall(method, path, body)
		if status < 200 || status >= 300 {
			t.Fatalf("%s %s -> HTTP %d: %s", method, path, status, res.Raw)
		}
		return res.Get("data")
	}

	// Login as bootstrap super_admin.
	loginData := mustOK(http.MethodPost, "/auth/login", map[string]any{"email": adminEmail, "password": adminPass})
	token = loginData.Get("access_token").String()
	adminID := loginData.Get("user.id").Int()

	// Create HTTP CONNECT proxy pointing to our TLS upstream tunnel.
	prxURL, err := url.Parse(up.prxSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	prxPort, _ := strconv.Atoi(prxURL.Port())
	proxyID := mustOK(http.MethodPost, "/proxies", map[string]any{
		"name":     "codex-wire-proxy",
		"protocol": "http",
		"host":     prxURL.Hostname(),
		"port":     prxPort,
	}).Get("id").Int()

	// 1. OAuth Device Login through proxy-ticket -> sub2api-codex-cli -> TLS HTTP/2 auth.openai.com.
	ticket := func() string {
		return mustOK(http.MethodPost, "/account-types/codex/codex_device/proxy-ticket", map[string]any{"proxy_id": proxyID}).Get("ticket").String()
	}
	devStart := mustOK(http.MethodPost, "/p/codex/auth/device/start", map[string]any{"proxy_ticket": ticket()})
	devSession := devStart.Get("session_id").String()
	poll1 := mustOK(http.MethodPost, "/p/codex/auth/device/poll", map[string]any{"session_id": devSession, "proxy_ticket": ticket()})
	if poll1.Get("status").String() != "pending" {
		t.Fatalf("expected first poll pending, got %s", poll1.Raw)
	}
	poll2 := mustOK(http.MethodPost, "/p/codex/auth/device/poll", map[string]any{"session_id": devSession, "proxy_ticket": ticket()})
	if poll2.Get("status").String() != "done" {
		t.Fatalf("expected second poll done, got %s", poll2.Raw)
	}
	creds := poll2.Get("credentials")
	accessToken := creds.Get("access_token").String()
	savedInstID := creds.Get("installation_id").String()
	if !strings.HasPrefix(accessToken, "at-wire-authcode-") || creds.Get("chatgpt_account_id").String() != "acct-wire-1" ||
		len(savedInstID) != 36 || savedInstID[14] != '4' {
		t.Fatalf("unexpected credentials (expected saved installation_id UUIDv4): %s", creds.Raw)
	}

	up.mu.Lock()
	authCalls := append([]recordedCodexWireCall(nil), up.authCalls...)
	up.mu.Unlock()
	if len(authCalls) != 4 {
		t.Fatalf("expected 4 auth.openai.com calls, got %d", len(authCalls))
	}
	for i, ac := range authCalls {
		if ac.Proto != "HTTP/2.0" || ac.ALPN != "h2" || ac.SNI != "auth.openai.com" {
			t.Fatalf("auth call %d TLS/HTTP2 mismatch: proto=%s alpn=%s sni=%s", i, ac.Proto, ac.ALPN, ac.SNI)
		}
		if ac.Headers.Get("Originator") != "codex_cli_rs" || !strings.HasPrefix(ac.Headers.Get("User-Agent"), "codex_cli_rs/0.172.0 (") {
			t.Fatalf("auth call %d headers: %v", i, ac.Headers)
		}
	}

	// Create group, Codex account, prices, balance, and gateway API key.
	groupID := mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-wire-grp", "description": "wire test", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()

	var credMap map[string]any
	_ = json.Unmarshal([]byte(creds.Raw), &credMap)
	accountID := mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-wire-acct", "plugin_key": "codex", "type": "codex_device",
		"group_ids": []int64{groupID}, "proxy_id": proxyID, "priority": 10, "max_concurrency": 10,
		"schedulable": true, "credentials": credMap,
	}).Get("id").Int()

	for _, mName := range []string{"gpt-6-sol", "gpt-6-luna"} {
		mustOK(http.MethodPost, "/prices", map[string]any{
			"model": mName, "mode": "per_token", "config": map[string]float64{"p": 2, "c": 10, "cr": 0.2}, "note": "wire test",
		})
	}
	mustOK(http.MethodPost, "/prices", map[string]any{
		"model": "gpt-image-2", "mode": "expression", "expression": "p*5 + img_o*30 + c*10", "note": "wire image test",
	})
	mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "100", "credit": true, "note": "seed",
	})
	apiKey := mustOK(http.MethodPost, "/me/api-keys", map[string]any{
		"name": "codex-wire-key", "group_id": groupID,
	}).Get("key").String()

	// 2. Console Account Test (POST /api/v1/accounts/:id/test) -> identical to official Codex 0.172.0!
	testRes := mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", accountID), map[string]any{"model": "gpt-6-luna"})
	if !testRes.Get("ok").Bool() || testRes.Get("status").Int() != 200 || testRes.Get("model").String() != "gpt-6-luna" ||
		testRes.Get("protocol").String() != "openai.responses" || !strings.Contains(testRes.Get("body").String(), "response.completed") {
		t.Fatalf("console account test failed: %s", testRes.Raw)
	}
	up.mu.Lock()
	if len(up.httpCalls) != 1 {
		up.mu.Unlock()
		t.Fatalf("expected 1 upstream HTTP call after account test, got %d", len(up.httpCalls))
	}
	testWire := up.httpCalls[0]
	up.mu.Unlock()
	if testWire.Proto != "HTTP/2.0" || testWire.ALPN != "h2" || testWire.SNI != "chatgpt.com" || testWire.ContentEncoding != "zstd" ||
		len(testWire.RawWireBytes) < 4 || !bytes.Equal(testWire.RawWireBytes[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		t.Fatalf("account test wire transport mismatch: proto=%s alpn=%s sni=%s enc=%s magic=%x",
			testWire.Proto, testWire.ALPN, testWire.SNI, testWire.ContentEncoding, testWire.RawWireBytes[:min(4, len(testWire.RawWireBytes))])
	}
	assertCodex0172Headers(t, "account test", testWire.Headers, accessToken, "model=gpt-6-luna", false)
	testBody := assertCodex0172Body(t, "account test", testWire.Body, false)
	if testBody.Get("model").String() != "gpt-6-luna" || testBody.Get("input.0.content.0.text").String() != "ping" ||
		testBody.Get("client_metadata.x-codex-installation-id").String() != savedInstID {
		t.Fatalf("account test body: %s", testWire.Body)
	}

	gwPost := func(path string, payload map[string]any) (int, http.Header, []byte) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, baseURL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpCli.Do(req)
		if err != nil {
			t.Fatalf("gateway POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Clone(), b
	}

	// 3. Client HTTP POST /v1/responses (streaming & non-streaming).
	stCode, stHdr, stBody := gwPost("/v1/responses", map[string]any{
		"model":                "gpt-6-sol",
		"instructions":         "Follow strict format.",
		"input":                "hello stream",
		"stream":               true,
		"service_tier":         "fast",
		"temperature":          0.6,
		"max_output_tokens":    256,
		"stream_options":       map[string]any{"include_usage": true},
		"previous_response_id": "resp_must_strip_on_http",
		"prompt_cache_key":     "pck-wire-session",
	})
	if stCode != 200 || !strings.Contains(stHdr.Get("Content-Type"), "text/event-stream") || !strings.Contains(string(stBody), "http-ok-2") {
		t.Fatalf("streaming /v1/responses: %d %v %s", stCode, stHdr, stBody)
	}

	nsCode, _, nsBody := gwPost("/v1/responses", map[string]any{
		"model":            "gpt-6-sol",
		"input":            "hello non-stream",
		"stream":           false,
		"prompt_cache_key": "pck-wire-session",
	})
	if nsCode != 200 || gjson.GetBytes(nsBody, "object").String() != "response" ||
		gjson.GetBytes(nsBody, "output.0.content.0.text").String() != "http-ok-3" {
		t.Fatalf("non-streaming /v1/responses: %d %s", nsCode, nsBody)
	}

	up.mu.Lock()
	respCall1, respCall2 := up.httpCalls[1], up.httpCalls[2]
	up.mu.Unlock()
	for i, c := range []recordedCodexWireCall{respCall1, respCall2} {
		if c.Proto != "HTTP/2.0" || c.ALPN != "h2" || c.ContentEncoding != "zstd" || !bytes.Equal(c.RawWireBytes[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}) {
			t.Fatalf("responses HTTP call %d wire mismatch: proto=%s alpn=%s enc=%s", i, c.Proto, c.ALPN, c.ContentEncoding)
		}
	}
	assertCodex0172Headers(t, "responses stream", respCall1.Headers, accessToken, "model=gpt-6-sol;tier=priority", false)
	assertCodex0172Headers(t, "responses non-stream", respCall2.Headers, accessToken, "model=gpt-6-sol", false)
	// Per-account Cloudflare cookie store in sub2api-codex-cli must forward Account 1's __cf_bm!
	wantCookie1 := "__cf_bm=cf_bm_" + accessToken
	if !strings.Contains(respCall2.Headers.Get("Cookie"), wantCookie1) {
		t.Fatalf("expected Account 1 Cloudflare cookie %q on subsequent HTTP request, got Cookie=%q", wantCookie1, respCall2.Headers.Get("Cookie"))
	}
	// Same (account, api_key, prompt_cache_key) must produce identical session-id/thread-id!
	if respCall1.Headers.Get("Session-Id") != respCall2.Headers.Get("Session-Id") {
		t.Fatalf("session-id drifted across turns: %q vs %q", respCall1.Headers.Get("Session-Id"), respCall2.Headers.Get("Session-Id"))
	}
	jb1 := assertCodex0172Body(t, "responses stream", respCall1.Body, false)
	if jb1.Get("service_tier").String() != "priority" || jb1.Get("stream_options").Exists() ||
		jb1.Get("input.0.role").String() != "developer" || jb1.Get("input.0.content.0.text").String() != "Follow strict format." ||
		jb1.Get("input.1.role").String() != "user" || jb1.Get("input.1.content.0.text").String() != "hello stream" {
		t.Fatalf("responses stream body rewrite mismatch: %s", respCall1.Body)
	}
	_ = assertCodex0172Body(t, "responses non-stream", respCall2.Body, false)

	// 4. Client HTTP POST /v1/chat/completions (adapted to Codex Responses).
	ccCode, _, ccBody := gwPost("/v1/chat/completions", map[string]any{
		"model":  "gpt-6-sol",
		"stream": false,
		"messages": []any{
			map[string]any{"role": "system", "content": "Act concisely."},
			map[string]any{"role": "user", "content": "hello from chat completions"},
		},
	})
	if ccCode != 200 || gjson.GetBytes(ccBody, "object").String() != "chat.completion" ||
		gjson.GetBytes(ccBody, "choices.0.message.content").String() != "http-ok-4" {
		t.Fatalf("/v1/chat/completions: %d %s", ccCode, ccBody)
	}
	up.mu.Lock()
	ccWire := up.httpCalls[3]
	up.mu.Unlock()
	assertCodex0172Headers(t, "chat completions", ccWire.Headers, accessToken, "model=gpt-6-sol", false)
	_ = assertCodex0172Body(t, "chat completions", ccWire.Body, false)

	// 5. Client HTTP POST /v1/images/generations (adapted to Codex Responses + image_generation tool).
	imgCode, _, imgBody := gwPost("/v1/images/generations", map[string]any{
		"model":  "gpt-image-2",
		"prompt": "a small green triangle",
		"size":   "1024x1024",
	})
	if imgCode != 200 || gjson.GetBytes(imgBody, "data.0.b64_json").String() != "d2lyZS1pbWFnZQ==" {
		t.Fatalf("/v1/images/generations: %d %s", imgCode, imgBody)
	}
	up.mu.Lock()
	imgWire := up.httpCalls[4]
	up.mu.Unlock()
	assertCodex0172Headers(t, "images generations", imgWire.Headers, accessToken, "model=gpt-6-luna", false)
	imgJB := assertCodex0172Body(t, "images generations", imgWire.Body, false)
	if imgJB.Get("model").String() != "gpt-6-luna" || imgJB.Get("tools.0.type").String() != "image_generation" ||
		imgJB.Get("input.0.role").String() != "developer" {
		t.Fatalf("images generations upstream body: %s", imgWire.Body)
	}

	// 6. Client WebSocket GET /v1/responses (multi-turn over pure rustls empty-ALPN wss://).
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer wsCancel()
	wsConn, _, err := websocket.Dial(wsCtx, "ws://"+coreAddr+"/v1/responses", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + apiKey}},
	})
	if err != nil {
		t.Fatalf("client websocket dial: %v", err)
	}
	defer wsConn.CloseNow()

	runWSTurn := func(msg map[string]any) gjson.Result {
		t.Helper()
		raw, _ := json.Marshal(msg)
		if err := wsConn.Write(wsCtx, websocket.MessageText, raw); err != nil {
			t.Fatalf("ws write: %v", err)
		}
		for {
			_, frame, err := wsConn.Read(wsCtx)
			if err != nil {
				t.Fatalf("ws read: %v", err)
			}
			ev := gjson.ParseBytes(frame)
			if ev.Get("type").String() == "response.completed" {
				return ev
			}
			if ev.Get("type").String() == "error" || ev.Get("type").String() == "response.failed" {
				t.Fatalf("unexpected ws error event: %s", frame)
			}
		}
	}

	ev1 := runWSTurn(map[string]any{
		"type":             "response.create",
		"model":            "gpt-6-sol",
		"instructions":     "WS system instruction.",
		"input":            "ws turn one",
		"prompt_cache_key": "pck-wire-ws",
	})
	if ev1.Get("response.id").String() != "resp_ws_1" {
		t.Fatalf("ws turn 1 completed: %s", ev1.Raw)
	}
	ev2 := runWSTurn(map[string]any{
		"type":                 "response.create",
		"model":                "gpt-6-sol",
		"input":                "ws turn two",
		"previous_response_id": "resp_ws_1",
		"service_tier":         "fast",
		"stream_options":       map[string]any{"include_usage": true},
		"prompt_cache_key":     "pck-wire-ws",
	})
	if ev2.Get("response.id").String() != "resp_ws_2" {
		t.Fatalf("ws turn 2 completed: %s", ev2.Raw)
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "")

	up.mu.Lock()
	wsHS := append([]recordedCodexWireCall(nil), up.wsHandshakes...)
	wsFrames := append([]string(nil), up.wsTurnFrames...)
	up.mu.Unlock()
	if len(wsHS) != 1 || len(wsFrames) != 2 {
		t.Fatalf("expected 1 WS handshake and 2 WS frames, got %d and %d", len(wsHS), len(wsFrames))
	}
	// Pure rustls WebSocket client MUST NOT advertise h2 ALPN even when server enables HTTP/2!
	if wsHS[0].Proto != "HTTP/1.1" || wsHS[0].ALPN != "" || wsHS[0].SNI != "chatgpt.com" {
		t.Fatalf("WS TLS/ALPN mismatch: proto=%s alpn=%q sni=%s", wsHS[0].Proto, wsHS[0].ALPN, wsHS[0].SNI)
	}
	assertCodex0172Headers(t, "WS handshake", wsHS[0].Headers, accessToken, "model=gpt-6-sol", true)
	if !strings.Contains(wsHS[0].Headers.Get("Sec-Websocket-Extensions"), "permessage-deflate") {
		t.Fatalf("WS handshake missing permessage-deflate offer: %q", wsHS[0].Headers.Get("Sec-Websocket-Extensions"))
	}
	if !strings.Contains(wsHS[0].Headers.Get("Cookie"), wantCookie1) {
		t.Fatalf("WS handshake missing Account 1 Cloudflare cookie: %q", wsHS[0].Headers.Get("Cookie"))
	}

	wsJB1 := assertCodex0172Body(t, "WS turn 1", []byte(wsFrames[0]), true)
	if wsJB1.Get("type").String() != "response.create" || wsJB1.Get("input.0.role").String() != "developer" ||
		wsJB1.Get("input.0.content.0.text").String() != "WS system instruction." {
		t.Fatalf("WS turn 1 frame: %s", wsFrames[0])
	}
	wsJB2 := assertCodex0172Body(t, "WS turn 2", []byte(wsFrames[1]), true)
	if wsJB2.Get("previous_response_id").String() != "resp_ws_1" || wsJB2.Get("service_tier").String() != "priority" ||
		wsJB2.Get("stream_options").Exists() {
		t.Fatalf("WS turn 2 frame: %s", wsFrames[1])
	}

	// Verify passive 5h quota window sampled from X-Codex-Primary-* headers and all 6 gateway requests billed!
	acctView := mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota", accountID), nil)
	if acctView.Get(`windows.#(key=="5h").utilization`).Float() != 37.5 {
		t.Fatalf("expected 5h quota window utilization=37.5, got %s", acctView.Raw)
	}

	billDeadline := time.Now().Add(15 * time.Second)
	for {
		items := mustOK(http.MethodGet, fmt.Sprintf("/usage?user_id=%d&page_size=50", adminID), nil).Array()
		billed := 0
		for _, it := range items {
			if it.Get("account_id").Int() == accountID && it.Get("billing_status").String() == "billed" && it.Get("success").Bool() {
				billed++
			}
		}
		if billed == 6 {
			break
		}
		if time.Now().After(billDeadline) {
			t.Fatalf("expected 6 billed usage records (2 responses + 1 chat + 1 image + 2 ws turns), got %d", billed)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 7. Multi-Account Isolation: create Account 2 in the SAME workspace ("acct-wire-1")
	// with custom user_agent and verify its installation_id, User-Agent, HTTP/2 pool, and
	// Cloudflare cookie jar are 100% isolated from Account 1!
	group2ID := mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-wire-grp-2", "description": "wire isolation", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
	account2ID := mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-wire-acct-2", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{group2ID}, "proxy_id": proxyID, "priority": 10, "max_concurrency": 10,
		"schedulable": true,
		"credentials": map[string]any{
			"access_token":       "at-wire-acct2",
			"refresh_token":      "rt-wire-acct2",
			"chatgpt_account_id": "acct-wire-1",
			"user_agent":         "codex_exec/0.172.0 (Mac OS 15.5.0; arm64) iTerm.app/3.5.11",
			"originator":         "codex_exec",
		},
	}).Get("id").Int()

	// Verify ValidateCredentials persisted a dedicated UUIDv4 installation_id onto Account 2 in sub2api!
	acct2Detail := mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", account2ID), nil)
	acct2InstID := acct2Detail.Get("credentials.installation_id").String()
	if len(acct2InstID) != 36 || acct2InstID == savedInstID {
		t.Fatalf("expected unique persisted installation_id on Account 2, got %q (Account 1 = %q)", acct2InstID, savedInstID)
	}

	test2Res := mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", account2ID), map[string]any{"model": "gpt-6-luna"})
	if !test2Res.Get("ok").Bool() {
		t.Fatalf("Account 2 first test failed: %s", test2Res.Raw)
	}
	test2ResSecond := mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", account2ID), map[string]any{"model": "gpt-6-luna"})
	if !test2ResSecond.Get("ok").Bool() {
		t.Fatalf("Account 2 second test failed: %s", test2ResSecond.Raw)
	}

	up.mu.Lock()
	acct2Call1 := up.httpCalls[len(up.httpCalls)-2]
	acct2Call2 := up.httpCalls[len(up.httpCalls)-1]
	up.mu.Unlock()

	// Account 2's first request MUST NOT carry Account 1's cookie!
	if gotCookie := acct2Call1.Headers.Get("Cookie"); gotCookie != "" {
		t.Fatalf("Account 2 first request leaked cookie %q from Account 1!", gotCookie)
	}
	// Account 2's second request MUST carry Account 2's own cookie (__cf_bm=cf_bm_at-wire-acct2)!
	if gotCookie := acct2Call2.Headers.Get("Cookie"); !strings.Contains(gotCookie, "__cf_bm=cf_bm_at-wire-acct2") || strings.Contains(gotCookie, accessToken) {
		t.Fatalf("Account 2 second request cookie mismatch: %q", gotCookie)
	}
	if acct2Call1.Headers.Get("User-Agent") != "codex_exec/0.172.0 (Mac OS 15.5.0; arm64) iTerm.app/3.5.11" || acct2Call1.Headers.Get("Originator") != "codex_exec" {
		t.Fatalf("Account 2 custom headers mismatch: %v", acct2Call1.Headers)
	}
	acct2TM := gjson.Parse(gjson.GetBytes(acct2Call1.Body, "client_metadata.x-codex-turn-metadata").String())
	if acct2TM.Get("sandbox").String() != "seatbelt" {
		t.Fatalf("Account 2 macOS User-Agent must align sandbox=seatbelt, got %q in %s", acct2TM.Get("sandbox").String(), acct2TM.Raw)
	}
	if gotInst := gjson.GetBytes(acct2Call1.Body, "client_metadata.x-codex-installation-id").String(); gotInst != acct2InstID {
		t.Fatalf("Account 2 installation_id=%q, want saved %q", gotInst, acct2InstID)
	}
}
