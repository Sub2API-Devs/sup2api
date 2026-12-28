package httpapi_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

func TestB1StatelessHTTPPreviousResponseIDRejected400(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)

	// Seed an initial real upstream 500 error so we can confirm HTTP 400 on previous_response_id
	// never mutates gpt_accounts.last_error and never reaches upstream.
	var upstreamHits atomic.Int32
	err500 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"seeded upstream 500"}}`))
	})
	env.upstream.responsesOverride.Store(&err500)
	st500, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "seed error",
	})
	if st500 != http.StatusInternalServerError {
		t.Fatalf("seed 500 = %d", st500)
	}
	vSeeded := waitForAccountRequests(t, env, accID, 1)
	if vSeeded.LastError == "" {
		t.Fatalf("expected seeded LastError, got %+v", vSeeded)
	}
	upstreamHits.Store(0)
	env.upstream.responsesOverride.Store(nil)

	// Non-empty previous_response_id on stateless HTTP POST /v1/responses -> immediate 400 unsupported_parameter!
	st400, _, raw400 := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model":                "gpt-5.4-codex",
		"previous_response_id": "resp_prev_stateless_123",
		"input":                "follow-up turn",
	})
	if st400 != http.StatusBadRequest {
		t.Fatalf("POST /v1/responses with previous_response_id status = %d, want 400 (%s)", st400, raw400)
	}
	if gjson.GetBytes(raw400, "error.type").Str != "invalid_request_error" ||
		gjson.GetBytes(raw400, "error.param").Str != "previous_response_id" ||
		gjson.GetBytes(raw400, "error.code").Str != "unsupported_parameter" ||
		gjson.GetBytes(raw400, "error.message").Str != "previous_response_id is not supported on stateless HTTP /v1/responses; send full input history or use WebSocket /v1/responses" {
		t.Fatalf("unexpected previous_response_id 400 JSON: %s", raw400)
	}

	time.Sleep(50 * time.Millisecond)
	vAfter, err := env.st.GetAccountViewByID(context.Background(), accID)
	if err != nil {
		t.Fatal(err)
	}
	if vAfter.TotalRequests != 1 || vAfter.LastError != vSeeded.LastError {
		t.Fatalf("previous_response_id 400 must not hit upstream or mutate account stats/last_error: before=%+v after=%+v", vSeeded, vAfter)
	}

	// Empty string or null previous_response_id is permitted and completes normally (clearing seeded LastError).
	stOK, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model":                "gpt-5.4-codex",
		"previous_response_id": "",
		"input":                "empty previous_response_id is ok",
	})
	if stOK != http.StatusOK {
		t.Fatalf("empty previous_response_id POST /v1/responses = %d, want 200", stOK)
	}
	vCleared := waitForAccountRequests(t, env, accID, 2)
	if vCleared.LastError != "" {
		t.Fatalf("expected valid completed SSE turn to clear LastError, got %+v", vCleared)
	}
}

func TestB4SSETruncatedEOFAndWSStatusCode429(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)

	// Degrade account via 429 usage_limit_reached so status="rate_limited" and LastError != "".
	resetAt := env.upstream.now.Unix() + 3600
	unshielded429 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("x-codex-primary-used-percent", "100")
		w.Header().Set("x-codex-primary-window-minutes", "300")
		w.Header().Set("x-codex-primary-reset-at", fmt.Sprintf("%d", resetAt))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(fmt.Sprintf(`{"error":{"code":"usage_limit_reached","resets_at":%d}}`, resetAt)))
	})
	env.upstream.responsesOverride.Store(&unshielded429)
	st429, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "degrade account",
	})
	if st429 != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", st429)
	}
	waitAccountStatus(t, env, accID, store.StatusRateLimited)
	vDegraded := waitForAccountLastError(t, env, accID, false)

	// 1. Truncated HTTP 200 text/event-stream closing cleanly after response.created WITHOUT response.completed/incomplete
	//    MUST set streamFailed=true (preserving status="rate_limited" and non-empty LastError!).
	truncatedSSE := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_trunc\"}}\n\n"))
	})
	env.upstream.responsesOverride.Store(&truncatedSSE)
	stTrunc, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "truncated sse eof",
	})
	if stTrunc != http.StatusOK {
		t.Fatalf("expected 200 truncated SSE, got %d", stTrunc)
	}
	vAfterTrunc := waitForAccountRequests(t, env, accID, vDegraded.TotalRequests+1)
	if vAfterTrunc.Status != store.StatusRateLimited || vAfterTrunc.LastError != vDegraded.LastError {
		t.Fatalf("truncated SSE EOF falsely cleared LastError or promoted degraded account: got status=%q last_error=%q, want status=%q last_error=%q",
			vAfterTrunc.Status, vAfterTrunc.LastError, store.StatusRateLimited, vDegraded.LastError)
	}

	// 1b. Bare "event: response.completed\n" EOF, "event: response.completed\n\n" without data:,
	//     and truncated JSON "data: {..." + "\n\n" MUST ALSO set streamFailed=true!
	expectedReqs := vAfterTrunc.TotalRequests
	for _, badSSE := range []struct {
		name string
		body string
	}{
		{name: "event header only EOF", body: "event: response.completed\n"},
		{name: "event header blank line without data", body: "event: response.completed\n\n"},
		{name: "truncated terminal data JSON", body: "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\n\n"},
	} {
		hBad := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(badSSE.body))
		})
		env.upstream.responsesOverride.Store(&hBad)
		stBad, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
			"model": "gpt-5.4-codex",
			"input": badSSE.name,
		})
		if stBad != http.StatusOK {
			t.Fatalf("%s: expected 200 SSE, got %d", badSSE.name, stBad)
		}
		expectedReqs++
		vBad := waitForAccountRequests(t, env, accID, expectedReqs)
		if vBad.Status != store.StatusRateLimited || vBad.LastError != vDegraded.LastError {
			t.Fatalf("%s falsely promoted degraded account: got status=%q last_error=%q, want status=%q last_error=%q",
				badSSE.name, vBad.Status, vBad.LastError, store.StatusRateLimited, vDegraded.LastError)
		}
	}

	// 2. Non-SSE HTTP 200 JSON image generation response does NOT require SSE terminal events -> clears LastError and promotes to active!
	env.upstream.responsesOverride.Store(nil)
	stImg, _, rawImg := env.doJSON(t, http.MethodPost, "/v1/images/generations", ak, nil, map[string]any{
		"model":  "gpt-image-2",
		"prompt": "a clean blue circle",
	})
	if stImg != http.StatusOK {
		t.Fatalf("POST /v1/images/generations = %d %s", stImg, rawImg)
	}
	waitAccountStatus(t, env, accID, store.StatusActive)
	waitForAccountLastError(t, env, accID, true)

	// 2b. Streaming /v1/images/generations (image_generation.completed), /v1/images/edits (image_edit.completed),
	//     and /v1/responses with legacy response.done MUST all recognize terminal SSE completion (streamFailed=false)
	//     and promote degraded accounts back to active while clearing LastError!
	for _, tc := range []struct {
		name     string
		path     string
		reqBody  map[string]any
		override http.HandlerFunc
	}{
		{
			name: "streaming images/generations (image_generation.completed)",
			path: "/v1/images/generations",
			reqBody: map[string]any{
				"model":  "gpt-image-2",
				"prompt": "streaming ocean sunset",
				"stream": true,
			},
		},
		{
			name: "streaming images/edits (image_edit.completed)",
			path: "/v1/images/edits",
			reqBody: map[string]any{
				"model":  "gpt-image-2",
				"prompt": "add clouds",
				"images": []map[string]string{{"image_url": "data:image/png;base64,aGVsbG8="}},
				"stream": true,
			},
		},
		{
			name: "responses SSE with legacy response.done terminal event",
			path: "/v1/responses",
			reqBody: map[string]any{
				"model": "gpt-5.4-codex",
				"input": "legacy response.done alias",
			},
			override: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_done_1\"}}\n\nevent: response.done\ndata: {\"type\":\"response.done\",\"response\":{\"id\":\"resp_done_1\",\"status\":\"completed\"}}\n\n"))
			},
		},
		{
			name: "responses SSE with 100 KB single-line response.completed streamed in chunks",
			path: "/v1/responses",
			reqBody: map[string]any{
				"model": "gpt-5.4-codex",
				"input": "100kb single-line terminal event",
			},
			override: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				fl, _ := w.(http.Flusher)
				payload := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_100k\"}}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_100k\",\"output\":[{\"type\":\"output_text\",\"text\":\"" + strings.Repeat("a", 100*1024) + "\"}]}}\n\n"
				for off := 0; off < len(payload); off += 4096 {
					end := min(off+4096, len(payload))
					_, _ = io.WriteString(w, payload[off:end])
					if fl != nil {
						fl.Flush()
					}
				}
			},
		},
		{
			name: "responses SSE with 200 KB single-line response.completed streamed in chunks",
			path: "/v1/responses",
			reqBody: map[string]any{
				"model": "gpt-5.4-codex",
				"input": "200kb single-line terminal event",
			},
			override: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				fl, _ := w.(http.Flusher)
				payload := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_200k\"}}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_200k\",\"output\":[{\"type\":\"output_text\",\"text\":\"" + strings.Repeat("b", 200*1024) + "\"}]}}\n\n"
				for off := 0; off < len(payload); off += 4096 {
					end := min(off+4096, len(payload))
					_, _ = io.WriteString(w, payload[off:end])
					if fl != nil {
						fl.Flush()
					}
				}
			},
		},
	} {
		env.upstream.responsesOverride.Store(&unshielded429)
		if st, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{"model": "gpt-5.4-codex", "input": "re-degrade"}); st != http.StatusTooManyRequests {
			t.Fatalf("%s: re-degrade 429 = %d", tc.name, st)
		}
		waitAccountStatus(t, env, accID, store.StatusRateLimited)
		waitForAccountLastError(t, env, accID, false)

		if tc.override != nil {
			fn := tc.override
			env.upstream.responsesOverride.Store(&fn)
		} else {
			env.upstream.responsesOverride.Store(nil)
		}
		stStream, hdrStream, rawStream := env.doJSON(t, http.MethodPost, tc.path, ak, nil, tc.reqBody)
		if stStream != http.StatusOK || !strings.Contains(hdrStream.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("%s: status=%d ct=%q body=%s", tc.name, stStream, hdrStream.Get("Content-Type"), rawStream)
		}
		waitAccountStatus(t, env, accID, store.StatusActive)
		waitForAccountLastError(t, env, accID, true)
	}
	env.upstream.responsesOverride.Store(nil)

	// 3. WebSocket error frame using status_code: 429 (without "status": 429 or known rate-limit code)
	//    triggers handleWSRateLimitFrame (injecting codex_hub_rate_limit_shield when auto-reset shield is active!).
	_, _, _ = env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket_enabled": true,
	})
	_, _, _ = env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, map[string]any{
		"auto_reset_mode": "on",
	})
	reset7d := env.upstream.now.Unix() + 4*86400
	wsStatus429 := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upConn, aErr := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if aErr != nil {
			return
		}
		defer upConn.Close(websocket.StatusNormalClosure, "")
		_, _, _ = upConn.Read(r.Context())
		frame := fmt.Sprintf(`{"type":"response.failed","headers":{"x-codex-secondary-used-percent":"100","x-codex-secondary-window-minutes":"10080","x-codex-secondary-reset-at":"%d"},"response":{"error":{"status_code":429,"code":"generic_429","message":"rate limited","resets_at":%d}}}`, reset7d, reset7d)
		_ = upConn.Write(r.Context(), websocket.MessageText, []byte(frame))
	})
	env.upstream.wsOverride.Store(&wsStatus429)
	defer env.upstream.wsOverride.Store(nil)

	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	wsConn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + ak}},
	})
	if err != nil {
		t.Fatalf("WS dial: %v", err)
	}
	defer wsConn.CloseNow()
	if err := wsConn.Write(dialCtx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4-codex","input":"ws status_code 429"}`)); err != nil {
		t.Fatalf("WS write: %v", err)
	}
	_, gotFrame, err := wsConn.Read(dialCtx)
	if err != nil {
		t.Fatalf("WS read: %v", err)
	}
	if gjson.GetBytes(gotFrame, "codex_hub_rate_limit_shield").Str != engine.RateLimitShieldAutoReset {
		t.Fatalf("expected status_code:429 WS frame to trigger rate-limit shield injection, got %s", gotFrame)
	}
}

func TestPreInitWSCapMidHandshakeRevocationReauthAndVerifyKeyHashGuard(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()
	adminTok := loginTestAdmin(t, env)

	// Import account 1 WITHOUT chatgpt_account_id (prevChatGPTID == "") to also test reauth session revocation!
	nowUnix := env.upstream.now.Unix()
	noOrgJWT := makeSyntheticJWT("noorg@example.com", "", "pro", "2027-06-01T00:00:00Z", "noorg1", nowUnix-60, nowUnix+3600)
	accID1, ak1 := importTestAccount(t, env, adminTok, map[string]any{
		"name":         "acc-1",
		"access_token": noOrgJWT,
		"id_token":     noOrgJWT,
	})
	accID2, ak2 := importTestAccount(t, env, adminTok, map[string]any{"name": "acc-2"})

	// 1. A5 (Hub side): X-Codex-Hub-Verify-Key-Hash mismatch on GET / PATCH / DELETE /api/v1/accounts/:id -> 409 account_key_mismatch!
	wrongHashHdr := map[string]string{httpapi.HeaderVerifyKeyHash: crypto.HashToken(ak2)}
	rightHashHdr := map[string]string{httpapi.HeaderVerifyKeyHash: crypto.HashToken(ak1)}

	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		var body any
		if method == http.MethodPatch {
			body = map[string]any{"name": "hijacked-name"}
		}
		st, _, raw := env.doJSON(t, method, fmt.Sprintf("/api/v1/accounts/%d", accID1), adminTok, wrongHashHdr, body)
		if st != http.StatusConflict ||
			gjson.GetBytes(raw, "error.code").Str != "account_key_mismatch" ||
			gjson.GetBytes(raw, "error.message").Str != "account_api_key does not belong to target remote_account_id" {
			t.Fatalf("%s /api/v1/accounts/%d with mismatched key hash = %d %s, want 409 account_key_mismatch", method, accID1, st, raw)
		}
	}
	for _, actionSubpath := range []string{"rotate-key", "reveal-key", "test", "refresh-usage", "reset-credits/consume"} {
		st, _, raw := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/%s", accID1, actionSubpath), adminTok, wrongHashHdr, map[string]any{})
		if st != http.StatusConflict || gjson.GetBytes(raw, "error.code").Str != "account_key_mismatch" {
			t.Fatalf("POST /api/v1/accounts/%d/%s with mismatched key hash = %d %s, want 409 account_key_mismatch", accID1, actionSubpath, st, raw)
		}
	}
	stGetOK, _, _ := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/accounts/%d", accID1), adminTok, rightHashHdr, nil)
	stPatchOK, _, _ := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID1), adminTok, rightHashHdr, map[string]any{"name": "verified-acc-1"})
	if stGetOK != http.StatusOK || stPatchOK != http.StatusOK {
		t.Fatalf("expected matching X-Codex-Hub-Verify-Key-Hash GET/PATCH 200, got get=%d patch=%d", stGetOK, stPatchOK)
	}
	// Delete accID2 with matching hash succeeds!
	stDel2, _, _ := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/accounts/%d", accID2), adminTok, map[string]string{httpapi.HeaderVerifyKeyHash: crypto.HashToken(ak2)}, nil)
	if stDel2 != http.StatusOK {
		t.Fatalf("DELETE accID2 with matching key hash = %d, want 200", stDel2)
	}

	// 2. Pre-Initialized WS max_connections reservation BEFORE upstream dial + mid-handshake revocation window!
	_, _, _ = env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket_enabled": true,
		"ws_max_connections":       1,
	})

	var upstreamWSDials atomic.Int32
	dialEntered := make(chan struct{})
	releaseDial := make(chan struct{})
	wsHoldHandshake := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamWSDials.Add(1)
		select {
		case dialEntered <- struct{}{}:
		default:
		}
		<-releaseDial
		upConn, aErr := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if aErr != nil {
			return
		}
		defer upConn.Close(websocket.StatusNormalClosure, "")
		_, _, _ = upConn.Read(r.Context())
	})
	env.upstream.wsOverride.Store(&wsHoldHandshake)

	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	wsInit := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-5.4-codex"}`))
	wsHeaders1 := http.Header{
		"Authorization":       []string{"Bearer " + ak1},
		"X-Codex-Hub-WS-Init": []string{wsInit},
	}

	type dialResult struct {
		conn *websocket.Conn
		err  error
	}
	resCh := make(chan dialResult, 1)
	dialCtx, cancelDial := context.WithTimeout(ctx, 5*time.Second)
	defer cancelDial()
	go func() {
		c, _, dErr := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{HTTPHeader: wsHeaders1})
		resCh <- dialResult{conn: c, err: dErr}
	}()

	// Wait until connection #1 is paused mid-handshake inside OpenResponsesWS!
	<-dialEntered

	// 2a. While connection #1 is still dialing upstream, connection #2 MUST be rejected at wsReg with 426 local_ws_capacity!
	c2, resp2, err2 := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{HTTPHeader: wsHeaders1})
	if err2 == nil {
		_ = c2.CloseNow()
		t.Fatal("expected 2nd pre-init WS connection during inflight dial to be rejected with 426!")
	}
	if resp2 == nil || resp2.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("expected 426 local_ws_capacity during inflight pre-init WS dial, got resp=%+v err=%v", resp2, err2)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if gjson.GetBytes(body2, "error.code").Str != "local_ws_capacity" {
		t.Fatalf("unexpected 426 body: %s", body2)
	}
	if gotDials := upstreamWSDials.Load(); gotDials != 1 {
		t.Fatalf("expected 2nd pre-init WS rejected before OpenResponsesWS dial (dials=1), got dials=%d", gotDials)
	}

	// 2b. Revoke key (rotate-key) WHILE connection #1 is mid-handshake dialing upstream, then release upstream 101!
	rotSt, _, rotRaw := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/rotate-key", accID1), adminTok, nil, nil)
	if rotSt != http.StatusOK {
		t.Fatalf("rotate-key during handshake: %d %s", rotSt, rotRaw)
	}
	newAK1 := gjson.GetBytes(rotRaw, "data.account_api_key").Str
	close(releaseDial)

	dRes := <-resCh
	if dRes.err == nil && dRes.conn != nil {
		readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
		_, _, rErr := dRes.conn.Read(readCtx)
		readCancel()
		_ = dRes.conn.CloseNow()
		if rErr == nil || websocket.CloseStatus(rErr) != websocket.StatusPolicyViolation {
			t.Fatalf("expected mid-handshake revoked pre-init WS to close immediately with 1008 StatusPolicyViolation, got err=%v code=%d", rErr, websocket.CloseStatus(rErr))
		}
	}
	env.upstream.wsOverride.Store(nil)

	// 2c. Verify wsSessionRegistry released connection #1's slot (ws_max_connections=1):
	//     a Direct WS connection (which checks wsSessionRegistry maxConns=1 pre-101) upgrades to 101 cleanly!
	liveConn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + newAK1},
		},
	})
	if err != nil {
		t.Fatalf("fresh WS after mid-handshake revocation failed (wsSessionRegistry slot leaked!): %v", err)
	}
	defer liveConn.CloseNow()

	// 3. Reauth of existing account (accID1 > 0) transitioning from prevChatGPTID == "" to nextChatGPTID == "org-new-99"
	//    MUST revoke active WebSocket sessions!
	newOrgJWT := makeSyntheticJWT("noorg@example.com", "org-new-99", "pro", "2027-06-01T00:00:00Z", "withorg2", nowUnix, nowUnix+7200)
	reImpSt, _, reImpRaw := env.doJSON(t, http.MethodPost, "/api/v1/accounts/import", adminTok, nil, map[string]any{
		"account_id":    accID1,
		"access_token":  newOrgJWT,
		"id_token":      newOrgJWT,
		"refresh_token": "rt_new_org_99",
	})
	if reImpSt != http.StatusOK {
		t.Fatalf("re-import existing account with new ChatGPT org: %d %s", reImpSt, reImpRaw)
	}
	reauthReadCtx, reauthReadCancel := context.WithTimeout(ctx, 2*time.Second)
	defer reauthReadCancel()
	_, _, reauthCloseErr := liveConn.Read(reauthReadCtx)
	if reauthCloseErr == nil || websocket.CloseStatus(reauthCloseErr) != websocket.StatusPolicyViolation {
		t.Fatalf("expected reauth from empty prevChatGPTID to org-new-99 to revoke active WS with 1008, got err=%v code=%d", reauthCloseErr, websocket.CloseStatus(reauthCloseErr))
	}
}

func TestMultiTurnWSHandshakeTurnStateDoesNotLeakPastTurn1(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	adminTok := loginTestAdmin(t, env)
	_, ak := importTestAccount(t, env, adminTok, nil)

	_, _, _ = env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket_enabled": true,
	})

	const turn1HSState = "ts_turn1_from_handshake_101"
	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"

	for _, preInit := range []bool{false, true} {
		var gotTurnStates []string
		wsCapture := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Codex-Turn-State", turn1HSState)
			upConn, aErr := websocket.Accept(w, r, &websocket.AcceptOptions{
				CompressionMode:    websocket.CompressionDisabled,
				InsecureSkipVerify: true,
			})
			if aErr != nil {
				return
			}
			defer upConn.Close(websocket.StatusNormalClosure, "")
			frameIdx := 0
			for {
				typ, data, rErr := upConn.Read(r.Context())
				if rErr != nil {
					return
				}
				if typ != websocket.MessageText {
					continue
				}
				frameIdx++
				gotTurnStates = append(gotTurnStates, gjson.GetBytes(data, "client_metadata.x-codex-turn-state").Str)
				respEvent := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_mt_%d","status":"completed"}}`, frameIdx)
				if err := upConn.Write(r.Context(), websocket.MessageText, []byte(respEvent)); err != nil {
					return
				}
			}
		})
		env.upstream.wsOverride.Store(&wsCapture)

		hdrs := http.Header{"Authorization": []string{"Bearer " + ak}}
		if preInit {
			wsInit := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-5.4-codex","has_turn_input":true,"first_user_sample":"turn 1 hello"}`))
			hdrs.Set("X-Codex-Hub-WS-Init", wsInit)
		}
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdrs})
		if err != nil {
			t.Fatalf("preInit=%v WS dial: %v", preInit, err)
		}

		framesToSend := []string{
			// 1. Turn 1 user prompt
			`{"type":"response.create","model":"gpt-5.4-codex","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"turn 1 hello"}]}]}`,
			// 2. Turn 1 tool-output continuation (belongs to Turn 1 -> keeps HandshakeTurnState)
			`{"type":"response.create","model":"gpt-5.4-codex","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"turn 1 hello"}]},{"type":"function_call","call_id":"call_t1","name":"ls","arguments":"{}"},{"type":"function_call_output","call_id":"call_t1","output":"ok"}]}`,
			// 3. Turn 2 new user prompt (permanently purges HandshakeTurnState from turnHeaders)
			`{"type":"response.create","model":"gpt-5.4-codex","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"turn 2 fresh prompt"}]}]}`,
			// 4. Turn 2 tool-output continuation (MUST NEVER replay Turn 1's HandshakeTurnState!)
			`{"type":"response.create","model":"gpt-5.4-codex","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"turn 2 fresh prompt"}]},{"type":"function_call","call_id":"call_t2","name":"ls","arguments":"{}"},{"type":"function_call_output","call_id":"call_t2","output":"ok2"}]}`,
			// 5. Turn 2 custom_tool_call_output / mcp_approval_response continuation (also MUST NEVER replay Turn 1's HandshakeTurnState!)
			`{"type":"response.create","model":"gpt-5.4-codex","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"turn 2 fresh prompt"}]},{"type":"mcp_approval_response","approval_request_id":"mcpr_2","approve":true}]}`,
		}

		for i, f := range framesToSend {
			if err := conn.Write(ctx, websocket.MessageText, []byte(f)); err != nil {
				_ = conn.CloseNow()
				t.Fatalf("preInit=%v write frame %d: %v", preInit, i+1, err)
			}
			if _, _, err := conn.Read(ctx); err != nil {
				_ = conn.CloseNow()
				t.Fatalf("preInit=%v read response %d: %v", preInit, i+1, err)
			}
		}
		_ = conn.Close(websocket.StatusNormalClosure, "")

		if len(gotTurnStates) != 5 {
			t.Fatalf("preInit=%v captured %d frames, want 5: %v", preInit, len(gotTurnStates), gotTurnStates)
		}
		if gotTurnStates[0] != turn1HSState || gotTurnStates[1] != turn1HSState {
			t.Fatalf("preInit=%v Turn 1 prompt/tool frames lost HandshakeTurnState: got %v, want [%q, %q, ...]",
				preInit, gotTurnStates, turn1HSState, turn1HSState)
		}
		for idx := 2; idx < len(gotTurnStates); idx++ {
			if gotTurnStates[idx] != "" {
				t.Fatalf("preInit=%v Turn 2 frame #%d leaked Turn 1 HandshakeTurnState %q (all states=%v)",
					preInit, idx+1, gotTurnStates[idx], gotTurnStates)
			}
		}
	}
	env.upstream.wsOverride.Store(nil)
}
