package httpapi_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

func TestAuditRemediationErrorClassificationPreSendCountsAndOverviewError(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)

	// 1. Pre-send InvalidArgument (malformed JSON) MUST NOT increment total_requests!
	badSt, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, "{invalid-json")
	if badSt != http.StatusBadRequest {
		t.Fatalf("malformed /v1/responses status = %d, want 400", badSt)
	}
	view0, err := env.st.GetAccountViewByID(context.Background(), accID)
	if err != nil || view0.TotalRequests != 0 {
		t.Fatalf("TotalRequests after pre-send InvalidArgument = %d (err=%v), want 0", view0.TotalRequests, err)
	}

	// 2. Transient concurrency 429 (without quota-window exhaustion) MUST keep account status = "active"!
	transient429 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":"rate_limit_exceeded","message":"Too many concurrent requests"}}`))
	})
	env.upstream.responsesOverride.Store(&transient429)
	st1, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{"model": "gpt-5.4-codex", "input": "hi"})
	if st1 != http.StatusTooManyRequests {
		t.Fatalf("transient 429 status = %d, want 429", st1)
	}
	view1, _ := env.st.GetAccountViewByID(context.Background(), accID)
	if view1.Status != store.StatusActive {
		t.Fatalf("account status after transient concurrency 429 = %q, want active", view1.Status)
	}

	// 3. Quota-window exhaustion 429 MUST transition account status -> "rate_limited"!
	window429 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Codex-Primary-Used-Percent", "100")
		w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"type":"usage_limit_reached","message":"You have hit your usage limit"}}`))
	})
	env.upstream.responsesOverride.Store(&window429)
	_, _, _ = env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{"model": "gpt-5.4-codex", "input": "hi"})
	waitAccountStatus(t, env, accID, store.StatusRateLimited)

	// 4. Terminal 403 codex_workspace_access_denied MUST transition account status -> "error" and appear in /api/v1/overview.error!
	term403 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"codex_workspace_access_denied","message":"Workspace has no Codex access"}}`))
	})
	env.upstream.responsesOverride.Store(&term403)
	_, _, _ = env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{"model": "gpt-5.4-codex", "input": "hi"})
	env.upstream.responsesOverride.Store(nil)

	waitAccountStatus(t, env, accID, store.StatusError)
	ovSt, _, ovRaw := env.doJSON(t, http.MethodGet, "/api/v1/overview", adminTok, nil, nil)
	if ovSt != http.StatusOK || gjson.GetBytes(ovRaw, "data.error").Int() != 1 || gjson.GetBytes(ovRaw, "data.auth_expired").Int() != 0 {
		t.Fatalf("expected /api/v1/overview error=1 auth_expired=0, got %d %s", ovSt, ovRaw)
	}
}

func waitAccountStatus(t *testing.T, env *hubTestEnv, accID int64, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		v, err := env.st.GetAccountViewByID(context.Background(), accID)
		if err == nil {
			last = v.Status
			if last == want {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("account %d status = %q after waiting for async outcome persistence, want %q", accID, last, want)
}

func TestAuditRemediationBoundsMultipartDeleteKeyRedeemIDAndUpstreamModel(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)

	// 1. Control-plane MaxBytesReader (1 MiB) on POST /api/v1/admin/login -> 413!
	bigJSON := append([]byte(`{"username":"`), bytes.Repeat([]byte("a"), (1<<20)+512)...)
	bigJSON = append(bigJSON, []byte(`","password":"x"}`)...)
	loginSt, _, loginRaw := env.doJSON(t, http.MethodPost, "/api/v1/admin/login", "", nil, bigJSON)
	if loginSt != http.StatusRequestEntityTooLarge || gjson.GetBytes(loginRaw, "error.code").Str != "payload_too_large" {
		t.Fatalf("oversized /api/v1/admin/login = %d %s, want 413 payload_too_large", loginSt, loginRaw)
	}

	// 2. Multipart /v1/images/edits:
	//    (a) unused "mask" / "mask[]" fields are ignored (matching JSON /v1/images/edits) instead of rejected with 400!
	statusMask, bodyMask := postImageMultipart(t, env, ak, map[string]string{"prompt": "edit"}, map[string][]byte{
		"image":  {0x89, 0x50, 0x4e, 0x47},
		"mask":   {0x89, 0x50, 0x4e, 0x47},
		"mask[]": {0x89, 0x50, 0x4e, 0x47},
	})
	if statusMask != http.StatusOK {
		t.Fatalf("multipart /v1/images/edits with ignored mask = %d %s, want 200", statusMask, bodyMask)
	}
	maskUpstreamReq, ok := env.upstream.lastRequestForPath("/backend-api/codex/images/edits")
	if !ok || gjson.GetBytes(maskUpstreamReq.Body, "mask").Exists() {
		t.Fatalf("expected mask to be stripped from upstream images/edits body: %s", maskUpstreamReq.Body)
	}

	//    (b) configurable MaxBodyBytes ceiling returns 413 (never silently truncated)!
	smallSrv, err := httpapi.NewServer(context.Background(), httpapi.Config{
		Store:          env.st,
		Valkey:         env.vk,
		Enforcer:       env.enf,
		Engine:         env.eng,
		AccountBackend: httpapi.NewStoreAccountBackend(env.st),
		MaxBodyBytes:   1 << 20,
	})
	if err != nil {
		t.Fatalf("httpapi.NewServer(MaxBodyBytes=1MiB): %v", err)
	}
	defer func() { _ = smallSrv.Shutdown(context.Background()) }()
	smallTS := httptest.NewServer(smallSrv.Handler())
	defer smallTS.Close()
	smallEnv := *env
	smallEnv.httpSrv = smallTS
	statusBigImg, bodyBigImg := postImageMultipart(t, &smallEnv, ak, map[string]string{"prompt": "edit"}, map[string][]byte{
		"image": bytes.Repeat([]byte{0x42}, (1<<20)+128),
	})
	if statusBigImg != http.StatusRequestEntityTooLarge {
		t.Fatalf("multipart /v1/images/edits >MaxBodyBytes image = %d %s, want 413", statusBigImg, bodyBigImg)
	}

	//    (c) frame_count & frame_duration_ms parsed into JSON when output_format=gif!
	statusFrames, bodyFrames := postImageMultipart(t, env, ak, map[string]string{
		"prompt":            "animate",
		"output_format":     "gif",
		"frame_count":       "6",
		"frame_duration_ms": "120",
	}, map[string][]byte{
		"image": {0x89, 0x50, 0x4e, 0x47},
	})
	if statusFrames != http.StatusOK {
		t.Fatalf("multipart /v1/images/edits with frame_count = %d %s, want 200", statusFrames, bodyFrames)
	}
	imgReq, ok := env.upstream.lastRequestForPath("/backend-api/codex/images/edits")
	if !ok || gjson.GetBytes(imgReq.Body, "frame_count").Int() != 6 || gjson.GetBytes(imgReq.Body, "frame_duration_ms").Int() != 120 {
		t.Fatalf("upstream images/edits body missing frame_count/frame_duration_ms: %s", imgReq.Body)
	}

	// 3. DELETE /api/v1/api-keys/:id MUST NEVER delete an account's cxh_ak_... key!
	resolvedAK, err := env.st.ResolveAPIKey(context.Background(), ak)
	if err != nil {
		t.Fatalf("ResolveAPIKey: %v", err)
	}
	delSt, _, delRaw := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/api-keys/%d", resolvedAK.ID), adminTok, nil, nil)
	if delSt != http.StatusNotFound {
		t.Fatalf("DELETE /api/v1/api-keys/%d (account key) = %d %s, want 404", resolvedAK.ID, delSt, delRaw)
	}
	infoSt, _, _ := env.doJSON(t, http.MethodGet, "/api/v1/account/info", ak, nil, nil)
	if infoSt != http.StatusOK {
		t.Fatalf("cxh_ak_ key stopped working after rejected DELETE /api/v1/api-keys/:id: status=%d", infoSt)
	}

	// 4. POST /api/v1/account/reset-credits/consume forwards caller redeem_request_id verbatim!
	callerRedeemID := "550e8400-e29b-41d4-a716-446655440000"
	rcSt, _, rcRaw := env.doJSON(t, http.MethodPost, "/api/v1/account/reset-credits/consume", ak, nil, map[string]string{
		"credit_id":         "rc_01",
		"redeem_request_id": callerRedeemID,
	})
	if rcSt != http.StatusOK {
		t.Fatalf("POST /api/v1/account/reset-credits/consume = %d %s", rcSt, rcRaw)
	}
	consumeReq, ok := env.upstream.lastRequestForPath("/backend-api/wham/rate-limit-reset-credits/consume")
	if !ok || gjson.GetBytes(consumeReq.Body, "redeem_request_id").Str != callerRedeemID {
		t.Fatalf("upstream reset consume body = %s, want redeem_request_id=%s", consumeReq.Body, callerRedeemID)
	}

	// 5. X-Codex-Hub-Upstream-Model & X-Codex-Hub-Is-Probe on HTTP POST /v1/responses!
	respSt, _, respRaw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, map[string]string{
		"X-Codex-Hub-Upstream-Model": "gpt-5.4-codex",
		"X-Codex-Hub-Is-Probe":       "1",
		"X-Codex-Hub-Account-Id":     fmt.Sprintf("%d", accID),
	}, map[string]any{
		"model": "gpt-6-alias",
		"input": "probe ping",
	})
	if respSt != http.StatusOK {
		t.Fatalf("POST /v1/responses with UpstreamModel & Probe = %d %s", respSt, respRaw)
	}
	upRespReq, ok := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if !ok || gjson.GetBytes(upRespReq.Body, "model").Str != "gpt-5.4-codex" {
		t.Fatalf("upstream /responses model = %q, want gpt-5.4-codex (%s)", gjson.GetBytes(upRespReq.Body, "model").Str, upRespReq.Body)
	}
}

func postImageMultipart(t *testing.T, env *hubTestEnv, bearer string, fields map[string]string, files map[string][]byte) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	for field, content := range files {
		fw, err := mw.CreateFormFile(field, field+".png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequest(http.MethodPost, env.httpSrv.URL+"/v1/images/edits", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}
