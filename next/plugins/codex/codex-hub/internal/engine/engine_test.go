package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type fakePersistenceKV struct {
	mu      sync.Mutex
	records map[string]DurableKVEntry
	sets    int
	deletes int
}

func newFakePersistenceKV() *fakePersistenceKV {
	return &fakePersistenceKV{records: make(map[string]DurableKVEntry)}
}

func (f *fakePersistenceKV) key(ns, k string) string { return ns + "\x00" + k }

func (f *fakePersistenceKV) LoadAll(_ context.Context) ([]DurableKVEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]DurableKVEntry, 0, len(f.records))
	for _, r := range f.records {
		cp := r
		cp.Value = bytes.Clone(r.Value)
		out = append(out, cp)
	}
	return out, nil
}

func (f *fakePersistenceKV) Set(_ context.Context, ns, key string, val []byte, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets++
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	f.records[f.key(ns, key)] = DurableKVEntry{
		Namespace: ns,
		Key:       key,
		Value:     bytes.Clone(val),
		ExpiresAt: exp,
	}
	return nil
}

func (f *fakePersistenceKV) Delete(_ context.Context, ns, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes++
	delete(f.records, f.key(ns, key))
	return nil
}

func (f *fakePersistenceKV) Has(ns, key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.records[f.key(ns, key)]
	return ok
}

func makeTestJWT(email, acctID, plan, subUntil string, iat, exp int64) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	claims := map[string]any{
		"email": email,
		"iat":   iat,
		"exp":   exp,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id":                acctID,
			"chatgpt_plan_type":                 plan,
			"chatgpt_subscription_active_until": subUntil,
		},
	}
	body, _ := json.Marshal(claims)
	return header + "." + base64.RawURLEncoding.EncodeToString(body) + ".sig"
}

func decodeMaybeZstd(t *testing.T, r *http.Request) []byte {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "zstd") {
		zr, zErr := zstd.NewReader(bytes.NewReader(raw))
		if zErr != nil {
			t.Fatalf("zstd reader: %v", zErr)
		}
		defer zr.Close()
		plain, rErr := io.ReadAll(zr)
		if rErr != nil {
			t.Fatalf("zstd decode: %v", rErr)
		}
		return plain
	}
	return raw
}

func TestLocalHostKVCASLocksAndPersistenceHook(t *testing.T) {
	ctx := context.Background()
	persist := newFakePersistenceKV()

	lh, err := NewLocalHost(LocalHostConfig{Persistence: persist})
	if err != nil {
		t.Fatalf("NewLocalHost: %v", err)
	}
	defer lh.Close()

	// 1. Durable vs RAM-only namespace filtering.
	if err := lh.KV().Set(ctx, "telemetry", "cli:pool:7", []byte(`{"s_seq":1}`), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := lh.KV().Set(ctx, "telemetry", "thr:meta:7:t1", []byte(`{"w":0}`), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := lh.KV().Set(ctx, "auto_reset", "7", []byte(`{"state":"done"}`), 0); err != nil {
		t.Fatal(err)
	}
	if err := lh.KV().Set(ctx, "auto_history", "7", []byte(`[{"kind":"reset_ok"}]`), 0); err != nil {
		t.Fatal(err)
	}
	// Plaintext cli:auth:* and non-durable namespaces must NOT write through to Valkey.
	if err := lh.KV().Set(ctx, "telemetry", "cli:auth:7", []byte(`{"access_token":"secret"}`), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := lh.KV().Set(ctx, "subscription", "7", []byte(`{"plan":"pro"}`), 0); err != nil {
		t.Fatal(err)
	}

	if !persist.Has("telemetry", "cli:pool:7") || !persist.Has("telemetry", "thr:meta:7:t1") ||
		!persist.Has("auto_reset", "7") || !persist.Has("auto_history", "7") {
		t.Fatal("durable keys missing from PersistenceKV")
	}
	if persist.Has("telemetry", "cli:auth:7") || persist.Has("subscription", "7") {
		t.Fatal("non-durable or plaintext auth key leaked into PersistenceKV")
	}

	// 2. Concurrent KVCompareAndSwap atomicity + write-through ordering.
	const workers = 16
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				raw, found, gErr := lh.KV().Get(ctx, "telemetry", "cli:counter:n")
				if gErr != nil {
					t.Errorf("KV.Get: %v", gErr)
					return
				}
				cur := 0
				if found {
					cur, _ = strconv.Atoi(string(raw))
				}
				next := []byte(strconv.Itoa(cur + 1))
				res, cErr := pluginsdk.KVCompareAndSwap(ctx, lh.KV(), "telemetry", "cli:counter:n", pluginsdk.KVCASRequest{
					ExpectFound: found,
					Expect:      raw,
					Value:       next,
				})
				if cErr != nil {
					t.Errorf("KVCompareAndSwap: %v", cErr)
					return
				}
				if res.Swapped {
					return
				}
			}
		}()
	}
	wg.Wait()

	finalVal, found, err := lh.KV().Get(ctx, "telemetry", "cli:counter:n")
	if err != nil || !found || string(finalVal) != strconv.Itoa(workers) {
		t.Fatalf("CAS counter = %q (found=%v, err=%v), want %d", finalVal, found, err, workers)
	}

	// 3. Preload into a restarted LocalHost instance.
	lh2, err := NewLocalHost(LocalHostConfig{Persistence: persist})
	if err != nil {
		t.Fatal(err)
	}
	defer lh2.Close()
	if err := lh2.Preload(ctx); err != nil {
		t.Fatalf("Preload: %v", err)
	}
	vals, err := pluginsdk.KVGetMany(ctx, lh2.KV(), "telemetry", []string{"cli:counter:n"})
	if err != nil || len(vals) != 1 || !vals[0].Found || string(vals[0].Value) != strconv.Itoa(workers) {
		t.Fatalf("preloaded CAS counter = %+v, err=%v", vals, err)
	}
	if _, authFound, _ := lh2.KV().Get(ctx, "telemetry", "cli:auth:7"); authFound {
		t.Fatal("cli:auth:7 must not persist across restart")
	}

	// 4. 0ms in-process Locks (TryAcquire / Renew / Release / WithLock).
	lk, ok, err := lh.Locks().TryAcquire(ctx, "acct:lock:7", 10*time.Second)
	if err != nil || !ok || lk == nil {
		t.Fatalf("TryAcquire 1: ok=%v err=%v", ok, err)
	}
	if _, ok2, err2 := lh.Locks().TryAcquire(ctx, "acct:lock:7", 10*time.Second); err2 != nil || ok2 {
		t.Fatalf("expected second TryAcquire to return ok=false, got ok=%v err=%v", ok2, err2)
	}
	if renewed, rErr := lk.Renew(ctx); rErr != nil || !renewed {
		t.Fatalf("Renew: renewed=%v err=%v", renewed, rErr)
	}
	if err := lk.Release(ctx); err != nil {
		t.Fatalf("Release: %v", err)
	}
	ran, err := lh.Locks().WithLock(ctx, "acct:lock:7", 5*time.Second, func(context.Context) error {
		return nil
	})
	if err != nil || !ran {
		t.Fatalf("WithLock after release: ran=%v err=%v", ran, err)
	}

	// 5. Direct 0ms pluginsdk.SendAccountRequest through LocalHost with 401 singleflight refresh retry.
	var sendCalls atomic.Int32
	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := sendCalls.Add(1)
		if n == 1 || r.Header.Get("Authorization") != "Bearer tok-fresh" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer mockUp.Close()

	br, err := bridge.Start(ctx, bridge.Config{ForceDirect: true, AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer br.Close()

	mem := NewMemoryAccountBackend()
	mem.Put(AccountRuntimeInfo{ID: 7, AuthType: TypeOAuth, Credentials: AccountCredentials{AccessToken: "tok-stale"}})
	lhSend, err := NewLocalHost(LocalHostConfig{
		Bridge:   br,
		Accounts: mem,
		RefreshOn401: func(_ context.Context, accountID int64, failed string) (*AccountCredentials, error) {
			if accountID != 7 || failed != "tok-stale" {
				return nil, fmt.Errorf("unexpected refresh args %d %q", accountID, failed)
			}
			return &AccountCredentials{AccessToken: "tok-fresh"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer lhSend.Close()

	sendResp, err := pluginsdk.SendAccountRequest(ctx, lhSend, &pluginv1.SendAccountRequestRequest{
		AccountId: 7,
		Method:    http.MethodGet,
		Url:       mockUp.URL + "/backend-api/wham/accounts/check",
		Headers:   map[string]string{"authorization": "Bearer tok-stale"},
	})
	if err != nil || sendResp.GetStatus() != http.StatusOK || string(sendResp.GetBody()) != `{"status":"ok"}` {
		t.Fatalf("SendAccountRequest 401 retry failed: resp=%+v err=%v", sendResp, err)
	}
}

func TestExecuteResponsesHTTPShapingSingleflight401AndAutoReset(t *testing.T) {
	now := time.Unix(1_770_000_000, 0).UTC()
	var refreshCalls atomic.Int32
	var consumeCalls atomic.Int32
	var lastShapedHeader atomic.Value
	var lastShapedBody atomic.Value

	freshAT := makeTestJWT("dev@example.com", "chatgpt-acc-1", "pro", "2027-02-01T00:00:00Z", now.Unix(), now.Add(time.Hour).Unix())
	reset7dAt := now.Add(5 * 24 * time.Hour).Unix()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			refreshCalls.Add(1)
			time.Sleep(30 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  freshAT,
				"refresh_token": "rt-rotated-2",
				"id_token":      freshAT,
				"expires_in":    3600,
			})
		case "/backend-api/codex/responses":
			if !strings.EqualFold(r.Header.Get("Content-Encoding"), "zstd") {
				t.Errorf("expected Content-Encoding: zstd on /responses, got %q", r.Header.Get("Content-Encoding"))
			}
			body := decodeMaybeZstd(t, r)
			if r.Header.Get("Authorization") != "Bearer "+freshAT {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"token expired"}}`))
				return
			}
			lastShapedHeader.Store(r.Header.Clone())
			lastShapedBody.Store(body)

			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("x-codex-primary-window-minutes", "300")
			w.Header().Set("x-codex-primary-used-percent", "25")
			w.Header().Set("x-codex-primary-reset-at", strconv.FormatInt(now.Add(2*time.Hour).Unix(), 10))
			w.Header().Set("x-codex-secondary-window-minutes", "10080")
			w.Header().Set("x-codex-secondary-used-percent", "100")
			w.Header().Set("x-codex-secondary-reset-at", strconv.FormatInt(reset7dAt, 10))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\"}}\n\ndata: [DONE]\n\n"))
		case "/backend-api/wham/rate-limit-reset-credits/consume":
			consumeCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "reset", "windows_reset": 2})
		case "/backend-api/wham/usage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"plan_type": "pro",
				"rate_limit": map[string]any{
					"allowed":       true,
					"limit_reached": false,
					"primary_window": map[string]any{
						"used_percent":         0,
						"limit_window_seconds": 18000,
						"reset_at":             now.Add(5 * time.Hour).Unix(),
					},
					"secondary_window": map[string]any{
						"used_percent":         0,
						"limit_window_seconds": 604800,
						"reset_at":             reset7dAt,
					},
				},
			})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	instID := codexprim.NewUUIDv4()
	zeroDelay := time.Duration(0)
	mem.Put(AccountRuntimeInfo{
		ID:               101,
		Name:             "Pro Account 101",
		AuthType:         TypeOAuth,
		Status:           "active",
		ChatGPTAccountID: "chatgpt-acc-1",
		InstallationID:   instID,
		AutoResetMode:    "on",
		Credentials: AccountCredentials{
			AccessToken:      "at-expired-initial",
			RefreshToken:     "rt-initial-1",
			ChatGPTAccountID: "chatgpt-acc-1",
			InstallationID:   instID,
			ExpiresAt:        now.Add(30 * time.Minute).Unix(),
		},
	})

	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		DisableProactiveLoop: true,
		AutoResetDelay:       &zeroDelay,
		UsageRetryDelays:     []time.Duration{},
		Clock:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New Engine: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("Start Engine: %v", err)
	}
	defer eng.Shutdown(context.Background())

	acc, _ := mem.GetAccount(context.Background(), 101)

	// Launch 8 concurrent requests that all hit 401 with at-expired-initial:
	// singleflight MUST coalesce them into 1 POST /oauth/token call!
	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := range callers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, eErr := eng.ExecuteResponsesHTTP(
				context.Background(),
				*acc,
				RelayMeta{RequestID: fmt.Sprintf("req-%d", idx), APIKeyID: 55, Stream: true},
				map[string]string{
					"X-Codex-Hub-Client-Protocol": "openai.responses",
					"User-Agent":                  "foreign-sdk/1.0",
				},
				[]byte(`{"model":"gpt-6-sol","input":"hello world"}`),
			)
			if eErr != nil {
				errs <- eErr
				return
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Close()
			if res.StatusCode != http.StatusOK || !strings.Contains(string(body), "response.completed") {
				errs <- fmt.Errorf("unexpected status=%d body=%q", res.StatusCode, body)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for eErr := range errs {
		t.Fatalf("concurrent ExecuteResponsesHTTP error: %v", eErr)
	}

	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 singleflight refresh call across %d concurrent 401s, got %d", callers, got)
	}

	// Verify 0.180.0 wire shaping & zero X-Codex-Hub-* leak.
	hdr := lastShapedHeader.Load().(http.Header)
	if hdr.Get("Originator") != DefaultOriginator || !strings.Contains(hdr.Get("User-Agent"), OfficialVersion) {
		t.Fatalf("unexpected shaped persona headers: originator=%q ua=%q", hdr.Get("Originator"), hdr.Get("User-Agent"))
	}
	if hdr.Get("X-Codex-Installation-Id") != instID || hdr.Get("X-Codex-Hub-Client-Protocol") != "" {
		t.Fatalf("installation id mismatch or X-Codex-Hub-* leaked: %v", hdr)
	}
	shapedDoc := gjson.ParseBytes(lastShapedBody.Load().([]byte))
	if shapedDoc.Get("store").Raw != "false" || shapedDoc.Get("stream").Raw != "true" ||
		shapedDoc.Get("client_metadata.x-codex-installation-id").Str != instID {
		t.Fatalf("unexpected shaped ResponsesApiRequest body: %s", shapedDoc.Raw)
	}

	// Wait for async auto_reset worker triggered by 7d=100% rate-limit header.
	deadline := time.Now().Add(3 * time.Second)
	for consumeCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if consumeCalls.Load() != 1 {
		t.Fatalf("expected auto_reset consume call = 1 after 7d=100%%, got %d", consumeCalls.Load())
	}
}

func TestExecuteImagesHTTPGenerationsEditsAndTestAccount(t *testing.T) {
	var genBodies [][]byte
	var editBodies [][]byte
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Content-Encoding"), "zstd") && strings.Contains(r.URL.Path, "/images/") {
			t.Errorf("/images/* request must NEVER be zstd-compressed: %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/backend-api/codex/images/generations":
			mu.Lock()
			genBodies = append(genBodies, raw)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"created":1770000100,"output_format":"png","data":[{"b64_json":"aW1nMS==","revised_prompt":"dot"}]}`))
		case "/backend-api/codex/images/edits":
			mu.Lock()
			editBodies = append(editBodies, raw)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"created":1770000200,"output_format":"png","background":"opaque","data":[{"b64_json":"ZWRpdDE="}],"usage":{"total_tokens":42}}`))
		case "/backend-api/codex/responses":
			if r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
				w.WriteHeader(http.StatusUpgradeRequired)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6-luna\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"OK\"}]}],\"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n\ndata: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		DisableProactiveLoop: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	acc := AccountRuntimeInfo{
		ID:               202,
		AuthType:         TypeOAuth,
		ChatGPTAccountID: "acct-img",
		InstallationID:   codexprim.NewUUIDv4(),
		Credentials:      AccountCredentials{AccessToken: "at-img"},
	}

	// 1. POST /v1/images/generations (JSON response).
	genRes, err := eng.ExecuteImagesHTTP(
		context.Background(),
		acc,
		RelayMeta{},
		"/v1/images/generations",
		nil,
		[]byte(`{"prompt":"draw a lighthouse","n":1,"quality":"high"}`),
	)
	if err != nil {
		t.Fatalf("ExecuteImagesHTTP generations: %v", err)
	}
	genOut, _ := io.ReadAll(genRes.Body)
	_ = genRes.Close()
	if genRes.StatusCode != http.StatusOK || genRes.UpstreamModel != DefaultImageModel || !strings.Contains(string(genOut), "aW1nMS==") {
		t.Fatalf("unexpected image generation result: status=%d model=%q body=%s", genRes.StatusCode, genRes.UpstreamModel, genOut)
	}

	// 2. POST /v1/images/edits with stream: true -> SSE image_edit.completed framing!
	editRes, err := eng.ExecuteImagesHTTP(
		context.Background(),
		acc,
		RelayMeta{Stream: true},
		"/v1/images/edits",
		nil,
		[]byte(`{"prompt":"make it sunset","stream":true,"images":[{"image_url":"data:image/png;base64,AAAA"}]}`),
	)
	if err != nil {
		t.Fatalf("ExecuteImagesHTTP edits: %v", err)
	}
	editOut, _ := io.ReadAll(editRes.Body)
	_ = editRes.Close()
	if !strings.Contains(editRes.Headers.Get("Content-Type"), "text/event-stream") ||
		!strings.Contains(string(editOut), "event: image_edit.completed") ||
		!strings.Contains(string(editOut), `"b64_json":"ZWRpdDE="`) {
		t.Fatalf("expected SSE image_edit.completed response, got ct=%q body=%s", editRes.Headers.Get("Content-Type"), editOut)
	}

	mu.Lock()
	if len(genBodies) != 1 || gjson.GetBytes(genBodies[0], "model").Str != DefaultImageModel {
		t.Fatalf("unexpected shaped generation wire body: %s", genBodies)
	}
	if len(editBodies) != 1 || len(gjson.GetBytes(editBodies[0], "images").Array()) != 1 {
		t.Fatalf("unexpected shaped edit wire body: %s", editBodies)
	}
	mu.Unlock()

	// 3. Native-path TestAccount (Responses turn with WS 426 -> HTTP SSE fallback & gpt-image-2).
	pingTest, err := eng.TestAccount(context.Background(), acc, "gpt-6-luna")
	if err != nil || !pingTest.OK || pingTest.StatusCode != http.StatusOK || pingTest.Transport != "http" ||
		pingTest.OutputText != "OK" || pingTest.InputTokens != 10 || pingTest.OutputTokens != 2 || pingTest.LatencyMs <= 0 {
		t.Fatalf("TestAccount responses failed: %+v err=%v", pingTest, err)
	}
	imgTest, err := eng.TestAccount(context.Background(), acc, "gpt-image-2")
	if err != nil || !imgTest.OK || imgTest.Transport != "images_http" || imgTest.Model != "gpt-image-2" || imgTest.OutputText != "[image generated]" {
		t.Fatalf("TestAccount image failed: %+v err=%v", imgTest, err)
	}
}

func TestWebSocketHandshakeTurnFrameShapingAndRateLimits(t *testing.T) {
	now := time.Unix(1_770_100_000, 0).UTC()
	var refuseNextWS atomic.Bool
	refuseNextWS.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if refuseNextWS.CompareAndSwap(true, false) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUpgradeRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"websocket disabled"}}`))
			return
		}
		if r.Header.Get("Openai-Beta") == "" || r.Header.Get("X-Codex-Installation-Id") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("X-Codex-Turn-State", "ts-handshake-1")
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx := context.Background()
		_, firstMsg, err := c.Read(ctx)
		if err != nil {
			return
		}
		_ = c.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(
			`{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":33.5,"window_minutes":300,"reset_at":%d},"secondary":{"used_percent":62.0,"window_minutes":10080,"reset_at":%d},"credits":{"has_credits":true,"unlimited":false,"balance":"18.50"}}}`,
			now.Add(2*time.Hour).Unix(), now.Add(4*24*time.Hour).Unix(),
		)))
		_ = c.Write(ctx, websocket.MessageText, firstMsg)
		_ = c.Close(websocket.StatusNormalClosure, "done")
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	instID := codexprim.NewUUIDv4()
	acc := AccountRuntimeInfo{
		ID:               303,
		AuthType:         TypeDevice,
		ChatGPTAccountID: "acct-ws",
		InstallationID:   instID,
		Credentials:      AccountCredentials{AccessToken: "at-ws", ChatGPTAccountID: "acct-ws", InstallationID: instID},
	}
	mem.Put(acc)

	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		DisableProactiveLoop: true,
		Clock:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	// 1. Handshake refusal (426) returns non-nil UpstreamHTTPResult without error.
	wsNil, refusal, err := eng.OpenResponsesWS(
		context.Background(),
		acc,
		RelayMeta{},
		map[string]string{"X-Refuse-WS": "426"},
		[]byte(`{"model":"gpt-6-sol","input":"hi"}`),
	)
	if err != nil || wsNil != nil || refusal == nil || refusal.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("expected 426 handshake refusal, got ws=%v refusal=%+v err=%v", wsNil, refusal, err)
	}
	_ = refusal.Close()

	// 2. 101 WS Upgrade + initial frame + subsequent ShapeWSTurnFrame + codex.rate_limits observation.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sess, refusal2, err := eng.OpenResponsesWS(
		ctx,
		acc,
		RelayMeta{APIKeyID: 9},
		nil,
		[]byte(`{"model":"gpt-6-sol","input":"first turn","max_output_tokens":99}`),
	)
	if err != nil || refusal2 != nil || sess == nil {
		t.Fatalf("OpenResponsesWS failed: refusal=%+v err=%v", refusal2, err)
	}
	defer sess.Close(websocket.StatusNormalClosure, "")

	if sess.HandshakeTurnState != "ts-handshake-1" {
		t.Fatalf("HandshakeTurnState = %q, want ts-handshake-1", sess.HandshakeTurnState)
	}
	firstDoc := gjson.ParseBytes(sess.ShapedInitialFrame)
	if firstDoc.Get("type").Str != "response.create" || firstDoc.Get("max_output_tokens").Exists() ||
		firstDoc.Get("client_metadata.__sub2api_obs_ctx").Exists() {
		t.Fatalf("unexpected shaped initial WS frame: %s", sess.ShapedInitialFrame)
	}

	nextFrame, err := eng.ShapeWSTurnFrame(
		ctx,
		acc,
		RelayMeta{APIKeyID: 9},
		map[string]string{"x-codex-turn-state": sess.HandshakeTurnState},
		[]byte(`{"type":"response.create","model":"gpt-6-sol","previous_response_id":"resp_prev1","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"second turn"}]}]}`),
	)
	if err != nil {
		t.Fatalf("ShapeWSTurnFrame: %v", err)
	}
	var topKeys []string
	gjson.ParseBytes(nextFrame).ForEach(func(k, _ gjson.Result) bool {
		topKeys = append(topKeys, k.Str)
		return true
	})
	wantPrefix := []string{"type", "model", "stream", "previous_response_id", "input"}
	if len(topKeys) < len(wantPrefix) || !slices.Equal(topKeys[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("unexpected ResponseCreateWsRequest key order: %v", topKeys)
	}

	if err := sess.WriteTextFrame(ctx, nextFrame); err != nil {
		t.Fatalf("WriteTextFrame: %v", err)
	}
	// First frame back is codex.rate_limits, passively observed by ReadFrame!
	_, rlFrame, err := sess.ReadFrame(ctx)
	if err != nil || gjson.GetBytes(rlFrame, "type").Str != "codex.rate_limits" {
		t.Fatalf("ReadFrame 1 = %q, err=%v", rlFrame, err)
	}
	_, echoFrame, err := sess.ReadFrame(ctx)
	if err != nil || !bytes.Equal(echoFrame, nextFrame) {
		t.Fatalf("ReadFrame 2 mismatch: err=%v", err)
	}

	eng.FlushQuotaSnapshots(ctx)
	snap, ok := mem.Snapshot(acc.ID)
	if !ok || snap.Quota5hPercent == nil || *snap.Quota5hPercent != 33.5 ||
		snap.Quota7dPercent == nil || *snap.Quota7dPercent != 62.0 ||
		snap.CreditsBalance == nil || *snap.CreditsBalance != "18.50" {
		t.Fatalf("WS codex.rate_limits not recorded in AccountBackend: %+v (ok=%v)", snap, ok)
	}
}

func TestOAuthPKCEAndDeviceFlows(t *testing.T) {
	now := time.Unix(1_770_200_000, 0).UTC()
	var devicePolls atomic.Int32

	tokJWT := makeTestJWT("alice@openai.com", "org-acct-77", "team", "2027-06-15T00:00:00Z", now.Unix(), now.Add(2*time.Hour).Unix())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			raw, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(raw))
			if vals.Get("grant_type") != "authorization_code" || vals.Get("code") == "" || vals.Get("code_verifier") == "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_request"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  tokJWT,
				"refresh_token": "rt-oauth-77",
				"id_token":      tokJWT,
				"expires_in":    7200,
			})
		case "/api/accounts/deviceauth/usercode":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_auth_id": "dev-id-123",
				"user_code":      "ABCD-EFGH",
				"interval":       1,
			})
		case "/api/accounts/deviceauth/token":
			n := devicePolls.Add(1)
			switch n {
			case 1:
				w.WriteHeader(http.StatusForbidden)
			case 2:
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"authorization_code": "dev-code-xyz",
					"code_verifier":      "dev-verifier-123",
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	preservedInst := codexprim.NewUUIDv4()
	mem.Put(AccountRuntimeInfo{ID: 77, AuthType: TypeOAuth, InstallationID: preservedInst})

	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		DisableProactiveLoop: true,
		Clock:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	// 1. PKCE Sign in with Codex (re-authorizing AccountID=77 preserves InstallationID + Life Sciences state suffix).
	startRes, err := eng.StartCodexOAuth(context.Background(), OAuthStartInput{
		AccountID: 77,
	})
	if err != nil {
		t.Fatalf("StartCodexOAuth: %v", err)
	}
	parsedAuthURL, err := url.Parse(startRes.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	state := parsedAuthURL.Query().Get("state")
	if state == "" || parsedAuthURL.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("unexpected authorize URL: %s", startRes.AuthorizeURL)
	}

	callbackURL := fmt.Sprintf("http://127.0.0.1:1455/auth/callback?code=pkce-code-1&state=%s.onboarding_entrypoint=life_sciences", url.QueryEscape(state))
	authed, err := eng.ExchangeCodexOAuth(context.Background(), CodexOAuthExchangeInput{
		SessionID:   startRes.SessionID,
		CallbackURL: callbackURL,
	})
	if err != nil {
		t.Fatalf("ExchangeCodexOAuth: %v", err)
	}
	if authed.AuthType != TypeOAuth || authed.Email != "alice@openai.com" ||
		authed.ChatGPTAccountID != "org-acct-77" || authed.PlanType != "team" ||
		authed.SubscriptionActiveUntil != "2027-06-15T00:00:00Z" || authed.InstallationID != preservedInst {
		t.Fatalf("unexpected exchanged payload: %+v", authed)
	}

	// 2. Device Code flow (403 pending -> 429 slow-down -> 200 done with generated UUIDv4 installation_id).
	curNow := now
	eng.clock = func() time.Time { return curNow }

	devStart, err := eng.StartDeviceOAuth(context.Background(), OAuthStartInput{})
	if err != nil || devStart.UserCode != "ABCD-EFGH" {
		t.Fatalf("StartDeviceOAuth: %+v err=%v", devStart, err)
	}

	p1, err := eng.PollDeviceOAuth(context.Background(), DeviceOAuthPollInput{SessionID: devStart.SessionID})
	if err != nil || p1.Status != DevicePollPending {
		t.Fatalf("poll 1: %+v err=%v", p1, err)
	}
	curNow = curNow.Add(10 * time.Second)
	p2, err := eng.PollDeviceOAuth(context.Background(), DeviceOAuthPollInput{SessionID: devStart.SessionID})
	if err != nil || p2.Status != DevicePollPending || p2.Interval <= 1 {
		t.Fatalf("poll 2 (429 slow-down): %+v err=%v", p2, err)
	}
	curNow = curNow.Add(15 * time.Second)
	p3, err := eng.PollDeviceOAuth(context.Background(), DeviceOAuthPollInput{SessionID: devStart.SessionID})
	if err != nil || p3.Status != DevicePollDone || p3.Account == nil ||
		p3.Account.AuthType != TypeDevice || !codexprim.IsUUIDv4(p3.Account.InstallationID) {
		t.Fatalf("poll 3 (done): %+v err=%v", p3, err)
	}
}

func TestQueryUsageListAndConsumeResetCreditAndLifecycle(t *testing.T) {
	now := time.Unix(1_770_300_000, 0).UTC()
	var resetConsumed atomic.Bool
	var seenRedeemID atomic.Value
	var failFirstConsume atomic.Bool
	failFirstConsume.Store(true)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/wham/usage":
			w.Header().Add("Set-Cookie", "cf_clearance=tok123; Path=/; HttpOnly")
			used7d := 100.0
			limitReached := true
			availResets := 2
			if resetConsumed.Load() {
				used7d = 0.0
				limitReached = false
				availResets = 1
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"plan_type": "pro",
				"rate_limit": map[string]any{
					"allowed":       !limitReached,
					"limit_reached": limitReached,
					"primary_window": map[string]any{
						"used_percent":         12.5,
						"limit_window_seconds": 18000,
						"reset_at":             now.Add(3 * time.Hour).Unix(),
					},
					"secondary_window": map[string]any{
						"used_percent":         used7d,
						"limit_window_seconds": 604800,
						"reset_at":             now.Add(5 * 24 * time.Hour).Unix(),
					},
				},
				"rate_limit_reset_credits": map[string]any{
					"available_count": availResets,
				},
				"credits": map[string]any{
					"has_credits": true,
					"unlimited":   false,
					"balance":     42.75,
				},
			})
		case "/backend-api/wham/rate-limit-reset-credits":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"available_count": 2,
				"credits": []map[string]any{
					{"id": "cr-open", "title": "Bonus", "status": "available", "granted_at": "2026-12-01T00:00:00Z"},
					{"id": "cr-soon", "title": "Expiring", "status": "available", "granted_at": "2026-12-01T00:00:00Z", "expires_at": "2027-01-10T00:00:00Z"},
				},
			})
		case "/backend-api/wham/rate-limit-reset-credits/consume":
			raw, _ := io.ReadAll(r.Body)
			rid := gjson.GetBytes(raw, "redeem_request_id").String()
			if failFirstConsume.CompareAndSwap(true, false) {
				seenRedeemID.Store(rid)
				hj, ok := w.(http.Hijacker)
				if ok {
					conn, _, hErr := hj.Hijack()
					if hErr == nil {
						_ = conn.Close()
						return
					}
				}
			}
			firstRID, _ := seenRedeemID.Load().(string)
			if firstRID != "" && rid != firstRID {
				t.Errorf("idempotency retry changed redeem_request_id: %q vs %q", rid, firstRID)
			}
			resetConsumed.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "reset", "windows_reset": 2})
		case "/backend-api/codex/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.completed\"}\n\ndata: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	instID := codexprim.NewUUIDv4()
	acc := AccountRuntimeInfo{
		ID:               404,
		AuthType:         TypeOAuth,
		Status:           "active",
		ChatGPTAccountID: "acct-404",
		InstallationID:   instID,
		Credentials:      AccountCredentials{AccessToken: "at-404", ChatGPTAccountID: "acct-404", InstallationID: instID},
	}
	mem.Put(acc)

	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		DisableProactiveLoop: true,
		Clock:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	// Seed an active user session slot on account 404.
	res, err := eng.ExecuteResponsesHTTP(
		context.Background(),
		acc,
		RelayMeta{APIKeyID: 1},
		nil,
		[]byte(`{"model":"gpt-6-sol","input":"allocate session slot"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Close()
	if st := eng.AccountTelemetryStatus(acc.ID); st.ActiveSessions != 1 {
		t.Fatalf("expected 1 active session slot before reset, got %+v", st)
	}

	// 1. QueryUsage before reset.
	usage1, err := eng.QueryUsage(context.Background(), acc)
	if err != nil {
		t.Fatalf("QueryUsage: %v", err)
	}
	if usage1.PlanType != "pro" || usage1.Quota5hPercent == nil || *usage1.Quota5hPercent != 12.5 ||
		usage1.Quota7dPercent == nil || *usage1.Quota7dPercent != 100.0 ||
		usage1.ResetCreditsAvailable == nil || *usage1.ResetCreditsAvailable != 2 ||
		usage1.Credits == nil || usage1.Credits.Balance != "42.75" {
		t.Fatalf("unexpected QueryUsage result: %+v", usage1)
	}

	// 2. ListResetCredits sorted soonest-expiry-first.
	creditsList, err := eng.ListResetCredits(context.Background(), acc)
	if err != nil || creditsList.AvailableCount != 2 || len(creditsList.Credits) != 2 || creditsList.Credits[0].ID != "cr-soon" {
		t.Fatalf("unexpected ListResetCredits result: %+v err=%v", creditsList, err)
	}

	// 3. ConsumeResetCredit: idempotency retry with same redeem_request_id + RotateSessionSlots + immediate QueryUsage refresh!
	consumeRes, err := eng.ConsumeResetCredit(context.Background(), acc, "cr-soon")
	if err != nil {
		t.Fatalf("ConsumeResetCredit: %v", err)
	}
	if consumeRes.Outcome != "reset" || consumeRes.WindowsReset != 2 || !consumeRes.UsageRefreshed ||
		consumeRes.Usage == nil || consumeRes.Usage.Quota7dPercent == nil || *consumeRes.Usage.Quota7dPercent != 0.0 ||
		!consumeRes.Usage.Recovered {
		t.Fatalf("unexpected ConsumeResetCredit result: %+v (usage=%+v)", consumeRes, consumeRes.Usage)
	}
	if st := eng.AccountTelemetryStatus(acc.ID); st.ActiveSessions != 0 {
		t.Fatalf("expected RotateSessionSlots to clear idle session slots after reset, got %+v", st)
	}

	// 4. OnAccountDisabledOrDeleted evicts runtime state and stops background telemetry owner cleanly.
	eng.OnAccountUpdated(context.Background(), acc.ID)
	eng.OnAccountDisabledOrDeleted(context.Background(), acc.ID)
	_ = eng.Simulator().WaitAsync(context.Background())
	if st := eng.AccountTelemetryStatus(acc.ID); st.TelemetryActive || st.ActiveSessions != 0 {
		t.Fatalf("expected telemetry stopped and sessions=0 after disable, got %+v", st)
	}
}
