package httpapi_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
)

func waitForAccountRequests(t *testing.T, env *hubTestEnv, accID, wantTotal int64) *store.AccountView {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var last *store.AccountView
	for time.Now().Before(deadline) {
		v, err := env.st.GetAccountViewByID(context.Background(), accID)
		if err == nil {
			last = v
			if v.TotalRequests >= wantTotal {
				return v
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("account %d TotalRequests did not reach %d (last=%+v)", accID, wantTotal, last)
	return nil
}

func waitForAccountLastError(t *testing.T, env *hubTestEnv, accID int64, wantEmpty bool) *store.AccountView {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var last *store.AccountView
	for time.Now().Before(deadline) {
		v, err := env.st.GetAccountViewByID(context.Background(), accID)
		if err == nil {
			last = v
			if wantEmpty && v.LastError == "" && v.LastErrorAt == nil {
				return v
			}
			if !wantEmpty && v.LastError != "" && v.LastErrorAt != nil {
				return v
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("account %d LastError did not reach wantEmpty=%v (last=%+v)", accID, wantEmpty, last)
	return nil
}

func TestDataplaneLastErrorClient4xxFilterAnd2xxAutoClear(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)
	ctx := context.Background()

	// 1. Pure caller request 4xx responses (400 encrypted_content, 400 invalid schema, 404 model_not_found, 405, 413, 415, 422)
	// MUST increment total_requests and update last_used_at WITHOUT polluting gpt_accounts.last_error!
	caller4xxCases := []struct {
		status int
		body   string
	}{
		{http.StatusBadRequest, `{"error":{"type":"invalid_request_error","param":"input[0].content[1].encrypted_content","message":"Missing required parameter: 'input[0].content[1].encrypted_content'."}}`},
		{http.StatusBadRequest, `{"error":{"type":"invalid_request_error","code":"invalid_json_schema","message":"Invalid schema for response_format 'codex_output_schema': Missing 'risk_level'."}}`},
		{http.StatusNotFound, `{"error":{"type":"invalid_request_error","code":"model_not_found","message":"The model 'gpt-99' does not exist"}}`},
		{http.StatusMethodNotAllowed, `{"error":{"type":"invalid_request_error","message":"Method not allowed"}}`},
		{http.StatusRequestEntityTooLarge, `{"error":{"type":"invalid_request_error","message":"Payload too large"}}`},
		{http.StatusUnsupportedMediaType, `{"error":{"type":"invalid_request_error","message":"Unsupported media type"}}`},
		{http.StatusUnprocessableEntity, `{"error":{"type":"invalid_request_error","message":"Unprocessable entity"}}`},
	}

	var expectedReqs int64
	for _, tc := range caller4xxCases {
		h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		})
		env.upstream.responsesOverride.Store(&h)
		st, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
			"model": "gpt-5.4-codex",
			"input": "caller error probe",
		})
		if st != tc.status {
			t.Fatalf("POST /v1/responses status = %d, want %d", st, tc.status)
		}
		expectedReqs++
		v := waitForAccountRequests(t, env, accID, expectedReqs)
		if v.LastError != "" || v.LastErrorAt != nil {
			t.Fatalf("caller HTTP %d polluted LastError=%q LastErrorAt=%v", tc.status, v.LastError, v.LastErrorAt)
		}
		if v.LastUsedAt == nil {
			t.Fatalf("expected LastUsedAt updated after HTTP %d", tc.status)
		}
	}

	// 2. Shielded 429 on a clean account (auto_reset_mode="on" + full 7d window) MUST NOT pollute last_error!
	stPatch, _, rawPatch := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, map[string]any{
		"auto_reset_mode": "on",
	})
	if stPatch != http.StatusOK {
		t.Fatalf("PATCH auto_reset_mode=on: %d %s", stPatch, rawPatch)
	}
	reset7d := env.upstream.now.Unix() + 4*86400
	shielded429 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("x-codex-secondary-used-percent", "100")
		w.Header().Set("x-codex-secondary-window-minutes", "10080")
		w.Header().Set("x-codex-secondary-reset-at", fmt.Sprintf("%d", reset7d))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(fmt.Sprintf(`{"error":{"code":"usage_limit_reached","resets_at":%d}}`, reset7d)))
	})
	env.upstream.responsesOverride.Store(&shielded429)
	st429, hdr429, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "shielded 429 on clean account",
	})
	if st429 != http.StatusTooManyRequests || hdr429.Get(engine.HeaderRateLimitShield) != engine.RateLimitShieldAutoReset {
		t.Fatalf("expected shielded 429, got status=%d shield=%q", st429, hdr429.Get(engine.HeaderRateLimitShield))
	}
	expectedReqs++
	vShieldClean := waitForAccountRequests(t, env, accID, expectedReqs)
	if vShieldClean.LastError != "" || vShieldClean.LastErrorAt != nil {
		t.Fatalf("shielded 429 polluted LastError=%q LastErrorAt=%v", vShieldClean.LastError, vShieldClean.LastErrorAt)
	}

	// 3. Upstream 502 server failure records redacted last_error (scrubbing caller token) and non-nil last_error_at.
	err502 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(fmt.Sprintf(`{"error":{"message":"upstream bad gateway for token %s"}}`, ak)))
	})
	env.upstream.responsesOverride.Store(&err502)
	st502, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "trigger 502",
	})
	if st502 != http.StatusBadGateway {
		t.Fatalf("POST /v1/responses = %d, want 502", st502)
	}
	expectedReqs++
	v502 := waitForAccountRequests(t, env, accID, expectedReqs)
	if v502.LastError == "" || v502.LastErrorAt == nil {
		t.Fatalf("expected non-empty LastError and LastErrorAt after 502, got %+v", v502)
	}
	if strings.Contains(v502.LastError, ak) {
		t.Fatalf("caller token leaked into LastError: %q", v502.LastError)
	}
	savedErr := v502.LastError
	savedErrAt := *v502.LastErrorAt

	// 4. Caller 400 after an earlier real error neither overwrites last_error with "HTTP 400" NOR wipes savedErr!
	err400 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"Invalid schema"}}`))
	})
	env.upstream.responsesOverride.Store(&err400)
	_, _, _ = env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "caller 400 after 502",
	})
	expectedReqs++
	vAfter400 := waitForAccountRequests(t, env, accID, expectedReqs)
	if vAfter400.LastError != savedErr || vAfter400.LastErrorAt == nil || !vAfter400.LastErrorAt.Equal(savedErrAt) {
		t.Fatalf("caller 400 mutated prior LastError: got (%q, %v), want (%q, %v)", vAfter400.LastError, vAfter400.LastErrorAt, savedErr, savedErrAt)
	}

	// 5. Mid-stream HTTP 200 SSE failure (streamFailed: true) MUST NOT prematurely clear savedErr!
	midStreamFail := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\"}\n\n"))
		_, _ = w.Write([]byte("event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n\n"))
	})
	env.upstream.responsesOverride.Store(&midStreamFail)
	stMid, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "mid-stream fail should not clear last_error",
	})
	if stMid != http.StatusOK {
		t.Fatalf("expected 200 before SSE failure, got %d", stMid)
	}
	expectedReqs++
	vAfterMid := waitForAccountRequests(t, env, accID, expectedReqs)
	if vAfterMid.LastError != savedErr || vAfterMid.LastErrorAt == nil {
		t.Fatalf("mid-stream SSE failure prematurely cleared LastError: got %+v", vAfterMid)
	}

	// 6. WebSocket handshake-only (wsHandshakeOnly: true, closing after response.failed without response.completed)
	// MUST NOT prematurely clear savedErr!
	_, _, _ = env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket_enabled": true,
	})
	wsNoComplete := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upConn, aErr := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if aErr != nil {
			return
		}
		_ = upConn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.failed","response":{"status":"failed"}}`))
		_ = upConn.Close(websocket.StatusNormalClosure, "failed turn")
	})
	env.upstream.wsOverride.Store(&wsNoComplete)
	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	wsInit := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-5.4-codex"}`))
	dialCtx, cancelDial := context.WithTimeout(ctx, 5*time.Second)
	wsConn1, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":       []string{"Bearer " + ak},
			"X-Codex-Hub-WS-Init": []string{wsInit},
		},
	})
	if err != nil {
		cancelDial()
		t.Fatalf("WS dial failed: %v", err)
	}
	_, _, _ = wsConn1.Read(dialCtx)
	_ = wsConn1.Close(websocket.StatusNormalClosure, "")
	cancelDial()
	env.upstream.wsOverride.Store(nil)

	expectedReqs++
	vAfterWSHandshakeOnly := waitForAccountRequests(t, env, accID, expectedReqs)
	if vAfterWSHandshakeOnly.LastError != savedErr || vAfterWSHandshakeOnly.LastErrorAt == nil {
		t.Fatalf("WebSocket handshake without response.completed prematurely cleared LastError: got %+v", vAfterWSHandshakeOnly)
	}

	// 7. Genuine completed HTTP 200 SSE turn (!streamFailed && !wsHandshakeOnly) clears stale LastError & LastErrorAt!
	env.upstream.responsesOverride.Store(nil)
	stOK, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "completed 200 turn clears stale last_error",
	})
	if stOK != http.StatusOK {
		t.Fatalf("POST /v1/responses 200 recovery = %d, want 200", stOK)
	}
	expectedReqs++
	vCleared := waitForAccountRequests(t, env, accID, expectedReqs)
	if vCleared.LastError != "" || vCleared.LastErrorAt != nil {
		t.Fatalf("completed 200 turn failed to clear stale LastError: got (%q, %v)", vCleared.LastError, vCleared.LastErrorAt)
	}

	// 8. Account-effect 4xx (HTTP 408 server timeout cooldown) records LastError, and a completed WebSocket turn clears it!
	err408 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestTimeout)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream request timed out"}}`))
	})
	env.upstream.responsesOverride.Store(&err408)
	st408, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "trigger 408 cooldown",
	})
	env.upstream.responsesOverride.Store(nil)
	if st408 != http.StatusRequestTimeout {
		t.Fatalf("POST /v1/responses = %d, want 408", st408)
	}
	expectedReqs++
	v408 := waitForAccountRequests(t, env, accID, expectedReqs)
	if v408.LastError == "" || v408.LastErrorAt == nil {
		t.Fatalf("expected HTTP 408 (cooldown effect) to record LastError, got %+v", v408)
	}

	dialCtx2, cancelDial2 := context.WithTimeout(ctx, 5*time.Second)
	defer cancelDial2()
	wsConn2, _, err := websocket.Dial(dialCtx2, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + ak}},
	})
	if err != nil {
		t.Fatalf("WS direct dial failed: %v", err)
	}
	defer wsConn2.CloseNow()
	if err := wsConn2.Write(dialCtx2, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4-codex","input":"ws turn complete"}`)); err != nil {
		t.Fatalf("WS write failed: %v", err)
	}
	for {
		_, frame, rErr := wsConn2.Read(dialCtx2)
		if rErr != nil {
			t.Fatalf("WS read before response.completed failed: %v", rErr)
		}
		if strings.Contains(string(frame), `"response.completed"`) {
			break
		}
	}
	vWSCleared := waitForAccountLastError(t, env, accID, true)
	if vWSCleared.LastError != "" || vWSCleared.LastErrorAt != nil {
		t.Fatalf("completed WS turn failed to clear LastError: %+v", vWSCleared)
	}
}

// A model test refused for the request's own fault says nothing about the account.
func TestModelTestClientFaultIsNoAccountError(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, _ := importTestAccount(t, env, adminTok, nil)
	var status atomic.Int32
	answer := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(`{"error":{"code":"model_not_found","message":"The model does not exist"}}`))
	})
	env.upstream.responsesOverride.Store(&answer)
	for i, tc := range []struct {
		status int32
		clean  bool
	}{{http.StatusNotFound, true}, {http.StatusBadRequest, true}, {http.StatusInternalServerError, false}} {
		status.Store(tc.status)
		st, _, raw := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil,
			map[string]any{"model": "gpt-99", "transport": "http"})
		if st != http.StatusOK {
			t.Fatalf("test = %d %s", st, raw)
		}
		if v := waitForAccountRequests(t, env, accID, int64(i+1)); (v.LastError == "") != tc.clean {
			t.Errorf("last_error after HTTP %d = %q", tc.status, v.LastError)
		}
	}
}
