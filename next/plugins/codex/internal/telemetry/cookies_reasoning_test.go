package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func TestCookieJarWhitelistExpiryAffinityAndHostIsolation(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	if !IsChatGPTCookieTarget("https://chatgpt.com/backend-api/codex/responses", "chatgpt.com") {
		t.Fatal("chatgpt.com should allow cookies")
	}
	if !IsChatGPTCookieTarget("http://127.0.0.1:19000/backend-api/wham/usage", "127.0.0.1") {
		t.Fatal("configured mock ChatGPT host should allow cookies")
	}
	for _, rejected := range []string{
		"https://ab.chatgpt.com/otlp/v1/metrics",
		"https://ab.chatgpt.com/v1/rgstr?k=client-test",
		"http://127.0.0.1:19000/otlp/v1/metrics",
		"http://127.0.0.1:19000/v1/rgstr",
		"https://api.openai.com/v1/responses",
		"https://auth.openai.com/oauth/token",
	} {
		if IsChatGPTCookieTarget(rejected, "127.0.0.1") {
			t.Fatalf("URL %q must NEVER receive or collect ChatGPT cookies", rejected)
		}
	}

	var jar CookieJar
	changed := jar.ApplySetCookies([]string{
		"__cf_bm=bm_tok_1; Path=/; HttpOnly",
		"__oailb=lb_worker_1; Path=/",
		"__cflb=cflb_worker_1; Path=/",
		"cf_clearance=clr_1; Path=/",
		"cf_chl_seq_1=chl_1; Path=/",
		"untrusted_session=evil; Path=/",
	}, now)
	if !changed {
		t.Fatal("expected jar change")
	}
	got := jar.HeaderValue()
	want := "__cf_bm=bm_tok_1; __cflb=cflb_worker_1; __oailb=lb_worker_1; cf_chl_seq_1=chl_1; cf_clearance=clr_1"
	if got != want {
		t.Fatalf("HeaderValue = %q, want %q", got, want)
	}

	// Evict routing affinity on 529: clears __oailb & __cflb, keeps __cf_bm, cf_clearance, cf_chl_*.
	if !jar.EvictRoutingAffinity(now) {
		t.Fatal("expected affinity eviction")
	}
	gotAfter529 := jar.HeaderValue()
	wantAfter529 := "__cf_bm=bm_tok_1; cf_chl_seq_1=chl_1; cf_clearance=clr_1"
	if gotAfter529 != wantAfter529 {
		t.Fatalf("after EvictRoutingAffinity = %q, want %q", gotAfter529, wantAfter529)
	}

	// Max-Age=0 deletes cookie.
	if !jar.ApplySetCookies([]string{"cf_chl_seq_1=deleted; Max-Age=0; Path=/"}, now) {
		t.Fatal("expected Max-Age=0 deletion")
	}
	if strings.Contains(jar.HeaderValue(), "cf_chl_seq_1") {
		t.Fatalf("expired cookie remained: %q", jar.HeaderValue())
	}

	// Enforce <= 16 cookies per jar.
	many := make([]string, 0, 25)
	for i := range 25 {
		many = append(many, fmt.Sprintf("cf_chl_%02d=val%d; Path=/", i, i))
	}
	jar.ApplySetCookies(many, now)
	if len(jar.Cookies) > MaxCookiesPerJar {
		t.Fatalf("cookie count = %d, want <= %d", len(jar.Cookies), MaxCookiesPerJar)
	}
}

func TestBridgeWireObservationDecoding(t *testing.T) {
	line := `{"kind":"turn_done","transport":"ws","url":"wss://chatgpt.com/backend-api/codex/responses","status":101,"account_id":42,"proxy_fp":"direct","thread_id":"01970000-0000-7000-8000-000000000001","turn_id":"01970000-0000-7000-8000-000000000002","request_kind":"response","set_cookies":["__cf_bm=abc; Path=/"],"turn_state":"ts-99","models_etag":"W/\"etag-2\"","response_id":"resp_123","completed_status":"completed","ttft_ms":120,"duration_ms":850,"connect_ms":35,"ws_timing":{"overhead_ms":14,"inference_ms":800,"engine_iapi_ttft_ms":95,"engine_service_ttft_ms":90,"engine_iapi_tbt_ms":12.5,"engine_service_tbt_ms":11},"usage":{"input_tokens":1000,"cached_input_tokens":400,"cache_write_input_tokens":0,"output_tokens":200,"reasoning_output_tokens":80,"total_tokens":1200},"tools":{"total":2,"shell_command":1,"web_search":1,"web_search_query_present":true},"reasoning_items":[{"anchor_kind":"call_direct","anchor":"call_1","raw_json":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y"}}]}`

	obs, ok := ParseBridgeWireObservation([]byte(line))
	if !ok {
		t.Fatal("failed to parse BridgeWireObservation")
	}
	if obs.IsUpstreamFailure() {
		t.Fatal("WS status 101 + completed should not be classified as failure")
	}
	if obs.AccountID != 42 || obs.ResponseID != "resp_123" || obs.ModelsETag != `W/"etag-2"` {
		t.Fatalf("unexpected observation metadata: %+v", obs)
	}
	if obs.WSTiming == nil || obs.WSTiming.EngineIAPITBTMs == nil || *obs.WSTiming.EngineIAPITBTMs != 12.5 {
		t.Fatalf("unexpected ws_timing: %+v", obs.WSTiming)
	}
	if len(obs.ReasoningItems) != 1 || !strings.Contains(obs.ReasoningItems[0].RawJSON, `"encrypted_content"`) {
		t.Fatalf("unexpected reasoning_items: %+v", obs.ReasoningItems)
	}
}

func TestReasoningBackfillIdempotencyAnd48KiBBudget(t *testing.T) {
	enc1 := "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y"
	enc2 := "gAAAAABpKLMNuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq99"

	asstItem := []byte(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking file."}]}`)
	msgHash, ok := AssistantMessageHash(asstItem)
	if !ok {
		t.Fatal("expected assistant message hash")
	}

	// Verify offline pure-memory L1 degradation (Host == nil) as well.
	eng := NewEngine(EngineConfig{Host: nil})
	defer func() { _ = eng.Shutdown(context.Background()) }()

	ctx := context.Background()
	_, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:        59,
		LogicalThreadID:  "logical-thr-1",
		SessionPoolSize:  0,
		TurnPoolSize:     0,
		TelemetryEnabled: false,
	})
	if err != nil {
		t.Fatalf("PrepareRequest offline: %v", err)
	}

	obsLine, _ := json.Marshal(BridgeWireObservation{
		Kind:      ObsKindTurnDone,
		AccountID: 59,
		ThreadID:  "logical-thr-1",
		Status:    200,
		ReasoningItems: []ReasoningObservedItem{
			{
				AnchorKind: ReasoningAnchorMsgHash,
				Anchor:     msgHash,
				RawJSON:    fmt.Sprintf(`{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"plan"}],"encrypted_content":%q}`, enc1),
			},
			{
				AnchorKind: ReasoningAnchorCallPreFallback,
				Anchor:     "call_1",
				RawJSON:    fmt.Sprintf(`{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"plan"}],"encrypted_content":%q}`, enc1),
			},
			{
				AnchorKind: ReasoningAnchorCallDirect,
				Anchor:     "call_2",
				RawJSON:    fmt.Sprintf(`{"id":"rs_2","type":"reasoning","summary":[],"encrypted_content":%q}`, enc2),
			},
		},
	})
	eng.OnStdoutLine(obsLine)
	if err := eng.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// Case 1: Both assistant message and function_call(call_1) present -> splices enc1 ONCE before assistant message.
	reqWithMsg := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"hi"},{"type":"reasoning","summary":[]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking file."}]},{"type":"function_call","call_id":"call_1","name":"read","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"ok"}],"stream":true}`)
	patched1 := eng.BackfillReasoning(reqWithMsg, 59, "logical-thr-1")
	arr1 := gjson.GetBytes(patched1, "input").Array()
	if len(arr1) != 5 {
		t.Fatalf("len(input) = %d, want 5: %s", len(arr1), patched1)
	}
	if arr1[1].Get("type").Str != "reasoning" || arr1[1].Get("encrypted_content").Str != enc1 || arr1[1].Get("id").Exists() {
		t.Fatalf("expected clean encrypted reasoning at input[1], got %s", arr1[1].Raw)
	}

	// Idempotency: calling BackfillReasoning again MUST NOT duplicate the reasoning block!
	patchedAgain := eng.BackfillReasoning(patched1, 59, "logical-thr-1")
	if string(patchedAgain) != string(patched1) {
		t.Fatalf("BackfillReasoning was not idempotent:\ngot:  %s\nwant: %s", patchedAgain, patched1)
	}

	// Case 2: Stateless client dropped assistant text and replayed only function_call(call_1) -> fallback splices enc1 before call_1.
	reqDroppedMsg := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"hi"},{"type":"function_call","call_id":"call_1","name":"read","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`)
	patched2 := eng.BackfillReasoning(reqDroppedMsg, 59, "logical-thr-1")
	arr2 := gjson.GetBytes(patched2, "input").Array()
	if len(arr2) != 4 || arr2[1].Get("encrypted_content").Str != enc1 {
		t.Fatalf("expected fallback reasoning before call_1, got %s", patched2)
	}

	// Case 3: Hard budget <= 24 items AND <= 48 KiB.
	var cache ThreadReasoningCache
	bigPad := strings.Repeat("A", 3000)
	var bulk []ReasoningObservedItem
	for i := range 35 {
		enc := fmt.Sprintf("gAAAAAB%08d%s", i, bigPad)
		bulk = append(bulk, ReasoningObservedItem{
			AnchorKind: ReasoningAnchorCallDirect,
			Anchor:     fmt.Sprintf("call_bulk_%d", i),
			RawJSON:    fmt.Sprintf(`{"type":"reasoning","summary":[],"encrypted_content":%q}`, enc),
		})
	}
	marshaled, ok := cache.MergeObserved(bulk, 1700000000000)
	if !ok {
		t.Fatal("expected bulk MergeObserved to succeed")
	}
	if len(cache.Entries) > MaxReasoningCacheEntries {
		t.Fatalf("entries = %d, want <= %d", len(cache.Entries), MaxReasoningCacheEntries)
	}
	if len(marshaled) > MaxReasoningCacheBytes {
		t.Fatalf("serialized bytes = %d, want <= %d (48 KiB)", len(marshaled), MaxReasoningCacheBytes)
	}
}
