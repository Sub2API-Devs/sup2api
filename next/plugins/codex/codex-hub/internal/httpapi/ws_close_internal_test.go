package httpapi

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/coder/websocket"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
)

func TestSanitizeAndUpstreamWSCloseCodes(t *testing.T) {
	t.Parallel()

	// 1. Abnormal upstream disconnect (CloseStatus == -1) while pumpCtx is live -> 1011 StatusInternalError.
	liveCtx := context.Background()
	if got := upstreamErrToDownstreamCloseCode(io.ErrUnexpectedEOF, liveCtx); got != websocket.StatusInternalError {
		t.Fatalf("upstreamErrToDownstreamCloseCode(EOF, liveCtx) = %d, want %d (1011)", got, websocket.StatusInternalError)
	}

	// 2. When pumpCtx is already canceled (downstream initiated shutdown), EOF maps to 1000 StatusNormalClosure.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := upstreamErrToDownstreamCloseCode(io.EOF, canceledCtx); got != websocket.StatusNormalClosure {
		t.Fatalf("upstreamErrToDownstreamCloseCode(EOF, canceledCtx) = %d, want %d (1000)", got, websocket.StatusNormalClosure)
	}

	// 3. Unassigned RFC 6455 range [1015, 3000) and non-wire codes normalize to StatusNormalClosure.
	for _, code := range []websocket.StatusCode{-1, 999, 1004, websocket.StatusNoStatusRcvd, websocket.StatusAbnormalClosure, 1015, 1016, 2500, 2999, 5000} {
		if got := sanitizeWSCloseCode(code); got != websocket.StatusNormalClosure {
			t.Fatalf("sanitizeWSCloseCode(%d) = %d, want %d", code, got, websocket.StatusNormalClosure)
		}
	}

	// 4. Valid RFC 6455 / application close codes pass through unchanged.
	for _, code := range []websocket.StatusCode{websocket.StatusNormalClosure, websocket.StatusPolicyViolation, websocket.StatusInternalError, 3000, 4001, 4999} {
		if got := sanitizeWSCloseCode(code); got != code {
			t.Fatalf("sanitizeWSCloseCode(%d) = %d, want %d", code, got, code)
		}
	}
}

func TestEnforceGatewaySigPolicyResetsUserID(t *testing.T) {
	t.Parallel()
	var srv Server
	p := &authz.Principal{
		Kind:      authz.PrincipalAccountKey,
		AccountID: 7,
		APIKeyID:  42,
		RawToken:  "cxh_ak_unverified_caller",
	}
	meta := engine.RelayMeta{
		APIKeyID:           9999,
		UserID:             8888,
		SessionFingerprint: "probe-spoofed-1",
	}
	isProbe := true
	srv.enforceGatewaySigPolicy(context.Background(), http.Header{}, p, &meta, &isProbe)
	if isProbe || meta.APIKeyID != 42 || meta.UserID != 0 || meta.SessionFingerprint != "sfp-spoofed-1" {
		t.Fatalf("expected unverified account key to reset UserID=0, APIKeyID=42, isProbe=false, fp=sfp-spoofed-1; got isProbe=%v meta=%+v", isProbe, meta)
	}
}

func TestSSEFailureDetectorTerminalCompletenessAndWSStatusCode429(t *testing.T) {
	t.Parallel()

	// 1. SSE EOF after response.created without terminal event -> failed=true!
	detTrunc := sseFailureDetector{requireTerminal: true}
	detTrunc.feed([]byte("event: response.created\ndata: {\"type\":\"response.created\"}\n\n"))
	if !detTrunc.finish() {
		t.Fatal("expected SSE EOF after response.created without terminal event to fail")
	}

	// 2. Empty SSE stream -> failed=true!
	detEmptySSE := sseFailureDetector{requireTerminal: true}
	if !detEmptySSE.finish() {
		t.Fatal("expected empty SSE stream without terminal event to fail")
	}

	// 3. SSE with response.completed, response.incomplete, response.done, image_generation.completed,
	//    or image_edit.completed -> failed=false!
	for _, chunk := range []string{
		"event: response.created\ndata: {\"type\":\"response.created\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\"}\n\n",
		"data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\"}}\n\n",
		"event: response.done\ndata: {\"type\":\"response.done\",\"response\":{\"status\":\"completed\"}}\n\n",
		"data: {\"type\":\"response.done\",\"response\":{\"status\":\"completed\"}}\n\n",
		"event: image_generation.partial_image\ndata: {\"type\":\"image_generation.partial_image\"}\n\nevent: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"aGVsbG8=\"}\n\n",
		"data: {\"type\":\"image_generation.completed\",\"b64_json\":\"aGVsbG8=\"}\n\n",
		"event: image_edit.completed\ndata: {\"type\":\"image_edit.completed\",\"b64_json\":\"aGVsbG8=\"}\n\n",
		"data: {\"type\":\"image_edit.completed\",\"b64_json\":\"aGVsbG8=\"}\n\n",
	} {
		detOK := sseFailureDetector{requireTerminal: true}
		detOK.feed([]byte(chunk))
		if detOK.finish() {
			t.Fatalf("expected terminal SSE stream to succeed: %q", chunk)
		}
	}

	// 3b. Truncated streaming image SSE without image_generation.completed / image_edit.completed -> failed=true!
	detTruncImg := sseFailureDetector{requireTerminal: true}
	detTruncImg.feed([]byte("event: image_generation.partial_image\ndata: {\"type\":\"image_generation.partial_image\",\"b64_json\":\"cGFydA==\"}\n\n"))
	if !detTruncImg.finish() {
		t.Fatal("expected truncated streaming image SSE without terminal event to fail")
	}

	// 3c. Event-frame completeness guards:
	// - bare "event: response.completed\n" + EOF -> failed=true
	// - "event: response.completed\n\n" without data: -> failed=true
	// - truncated JSON data + "\n\n" -> failed=true
	// - valid JSON data WITHOUT trailing blank line ("\n\n") + EOF -> failed=true
	// - truncated error event at EOF -> failed=true
	for _, incomplete := range []string{
		"event: response.completed\n",
		"event: response.completed\n\n",
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\n\n",
		"data: {\"type\":\"response.completed\",\"response\":{\n\n",
		"event: response.completed\ndata: {\"type\":\"response.completed\"}\n",
		"event: response.completed\ndata: {\"type\":\"response.completed\"}",
		"data: {\"type\":\"response.failed\",\"response\":{\"error\":{",
	} {
		detBad := sseFailureDetector{requireTerminal: true}
		detBad.feed([]byte(incomplete))
		if !detBad.finish() {
			t.Fatalf("expected incomplete/malformed terminal SSE frame to fail: %q", incomplete)
		}
	}

	// 3d. Keepalive comments, CRLF framing, multi-line data:, and 100 KB / 200 KB single-line
	//     terminal payloads streamed in small chunks -> failed=false!
	detMulti := sseFailureDetector{requireTerminal: true}
	detMulti.feed([]byte(": keepalive\r\nevent: response.completed\r\ndata: {\"type\":\"response.completed\",\r\n: mid-event comment\r\ndata: \"response\":{\"status\":\"completed\"}}\r\n\r\ndata: [DONE]\r\n\r\n"))
	if detMulti.finish() {
		t.Fatal("expected CRLF multi-line SSE terminal event with comments and [DONE] to succeed")
	}

	for _, payloadBytes := range []int{100 * 1024, 200 * 1024} {
		largeText := bytes.Repeat([]byte("x"), payloadBytes)
		var frame bytes.Buffer
		frame.WriteString("event: response.created\ndata: {\"type\":\"response.created\"}\n\n")
		frame.WriteString("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"text\":\"")
		frame.Write(largeText)
		frame.WriteString("\"}]}}\n\n")
		raw := frame.Bytes()

		detLarge := sseFailureDetector{requireTerminal: true}
		for off := 0; off < len(raw); off += 517 {
			end := min(off+517, len(raw))
			detLarge.feed(raw[off:end])
		}
		if detLarge.finish() {
			t.Fatalf("expected %d-byte single-line terminal SSE event streamed in 517B chunks to succeed", payloadBytes)
		}
	}

	// 4. Non-SSE JSON response (requireTerminal=false) -> failed=false!
	detJSON := sseFailureDetector{requireTerminal: false}
	detJSON.feed([]byte(`{"created":1700000000,"data":[{"b64_json":"aGVsbG8="}]}`))
	if detJSON.finish() {
		t.Fatal("non-SSE JSON response must not require SSE terminal events")
	}

	// 5. WebSocket status_code: 429 aliases.
	for _, frame := range []string{
		`{"type":"error","status_code":429,"error":{"message":"Too Many Requests"}}`,
		`{"type":"error","error":{"status_code":429,"message":"Too Many Requests"}}`,
		`{"type":"response.failed","response":{"error":{"status_code":429,"message":"Too Many Requests"}}}`,
	} {
		if !isWSRateLimitOrQuotaFrame([]byte(frame)) {
			t.Fatalf("expected isWSRateLimitOrQuotaFrame=true for %s", frame)
		}
	}
}

func TestWSSessionRegistryMidHandshakeRevocationNoLeak(t *testing.T) {
	t.Parallel()
	reg := newWSSessionRegistry()

	h1, ok := reg.tryReserve(77, 501, 1)
	if !ok || reg.CountByAccount(77) != 1 {
		t.Fatalf("expected initial reserve ok=true count=1, got ok=%v count=%d", ok, reg.CountByAccount(77))
	}
	if _, ok2 := reg.tryReserve(77, 501, 1); ok2 {
		t.Fatal("expected 2nd reserve at maxPerAccount=1 to fail")
	}

	// Revoke account while h1 is mid-handshake (before bindReservedWSSession).
	reg.revokeAccount(77)
	if reg.CountByAccount(77) != 0 {
		t.Fatalf("expected revokeAccount to immediately remove entry from registry, got count=%d", reg.CountByAccount(77))
	}

	canceled := false
	boundOK := h1.bindReservedWSSession(func() { canceled = true }, nil, nil)
	if boundOK || !canceled {
		t.Fatalf("expected bindReservedWSSession=false and cancel invoked on revoked reservation, got boundOK=%v canceled=%v", boundOK, canceled)
	}
	h1.unregister()
	if reg.CountByAccount(77) != 0 {
		t.Fatalf("expected 0 leaked entries after unregister, got %d", reg.CountByAccount(77))
	}

	// Fresh reservation at maxPerAccount=1 succeeds immediately.
	h3, ok3 := reg.tryReserve(77, 502, 1)
	if !ok3 {
		t.Fatal("expected fresh reservation to succeed after mid-handshake revocation")
	}
	h3.unregister()
}

type trackingReadCloser struct {
	io.Reader
	closed bool
}

func (t *trackingReadCloser) Close() error {
	t.closed = true
	return nil
}

func TestBuffer429UpstreamBodyPreservesUnderlyingCloserOver1MiB(t *testing.T) {
	t.Parallel()

	largePayload := bytes.Repeat([]byte("a"), maxControlBodyBytes+256)
	tracker := &trackingReadCloser{Reader: bytes.NewReader(largePayload)}
	res := &engine.UpstreamHTTPResult{
		StatusCode: http.StatusTooManyRequests,
		Body:       tracker,
	}

	prefix := buffer429UpstreamBody(res)
	if len(prefix) != maxErrorTeeBytes {
		t.Fatalf("len(prefix) = %d, want %d", len(prefix), maxErrorTeeBytes)
	}
	if tracker.closed {
		t.Fatal("expected >1MiB 429 body stream to remain open before downstream drain and res.Close()")
	}
	drained, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read buffered >1MiB 429 body: %v", err)
	}
	if !bytes.Equal(drained, largePayload) {
		t.Fatalf("drained body len=%d, want exact %d bytes", len(drained), len(largePayload))
	}
	if err := res.Close(); err != nil {
		t.Fatalf("res.Close(): %v", err)
	}
	if !tracker.closed {
		t.Fatal("expected res.Close() on >1MiB 429 UpstreamHTTPResult to close underlying stream")
	}
}
