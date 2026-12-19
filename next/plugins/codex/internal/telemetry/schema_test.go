package telemetry

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func TestAnalyticsEventsSchemaRustV01790(t *testing.T) {
	persona := ResolvePersona(
		"codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)",
		"codex-tui",
		"0.179.0",
	)

	// 1. codex_thread_initialized exact schema check
	initBytes, err := BuildThreadInitializedPayload(
		persona,
		"01970000-0000-7000-8000-000000000010",
		"01970000-0000-7000-8000-000000000010",
		"gpt-5.3-codex",
		"user",
		"",
		"",
		false,
		1767225600,
	)
	if err != nil {
		t.Fatalf("BuildThreadInitializedPayload: %v", err)
	}
	initDoc := gjson.ParseBytes(initBytes)
	ev0 := initDoc.Get("events.0")
	if ev0.Get("event_type").Str != "codex_thread_initialized" {
		t.Fatalf("event_type = %q", ev0.Get("event_type").Str)
	}
	ep := ev0.Get("event_params")
	for _, requiredNull := range []string{"subagent_source", "parent_thread_id", "forked_from_thread_id"} {
		f := ep.Get(requiredNull)
		if !f.Exists() || f.Type != gjson.Null {
			t.Fatalf("field %q must exist as explicit JSON null, got raw=%q", requiredNull, f.Raw)
		}
	}
	if ep.Get("app_server_client.product_client_id").Str != "codex-tui" ||
		ep.Get("app_server_client.client_name").Str != "codex-tui" ||
		ep.Get("app_server_client.client_version").Str != "0.179.0" ||
		ep.Get("app_server_client.rpc_transport").Str != "in_process" ||
		!ep.Get("app_server_client.experimental_api_enabled").Bool() {
		t.Fatalf("unexpected app_server_client: %s", ep.Get("app_server_client").Raw)
	}
	if ep.Get("runtime.codex_rs_version").Str != "0.179.0" ||
		ep.Get("runtime.runtime_os").Str != "linux" ||
		ep.Get("runtime.runtime_os_version").Str != "24.4.0" ||
		ep.Get("runtime.runtime_arch").Str != "x86_64" {
		t.Fatalf("unexpected runtime: %s", ep.Get("runtime").Raw)
	}
	if ep.Get("ephemeral").Bool() || ep.Get("is_worktree").Bool() ||
		ep.Get("initialization_mode").Str != "new" || ep.Get("created_at").Uint() != 1767225600 {
		t.Fatalf("unexpected thread initialized params: %s", ep.Raw)
	}

	// 2. codex_turn_event + conditional web_search, image_generation, compaction
	ttft := int64(180)
	dur := int64(2400)
	overhead := float64(40)
	turnBytes, err := BuildTurnEventsPayload(
		turnAnalyticsContext{
			Persona:       persona,
			ThreadID:      "01970000-0000-7000-8000-000000000010",
			SessionID:     "01970000-0000-7000-8000-000000000010",
			TurnID:        "01970000-0000-7000-8000-000000000020",
			RootTurnID:    "01970000-0000-7000-8000-000000000020",
			Model:         "gpt-5.3-codex",
			ServiceTier:   "",
			Effort:        "high",
			IsFirstTurn:   true,
			CompletedAtMs: 1767225610_400,
		},
		BridgeWireObservation{
			Kind:            ObsKindTurnDone,
			Transport:       "ws",
			Status:          101,
			ResponseID:      "resp_abc123",
			CompletedStatus: "completed",
			RequestKind:     "compaction",
			TTFTMs:          &ttft,
			DurationMs:      &dur,
			WSTiming:        &WSTimingObservation{OverheadMs: &overhead},
			Usage: &UsageObservation{
				InputTokens:           5000,
				CachedInputTokens:     2000,
				CacheWriteInputTokens: 100,
				OutputTokens:          600,
				ReasoningOutputTokens: 250,
				TotalTokens:           5600,
			},
			Tools: &ToolsObservation{
				Total:                     3,
				ShellCommand:              1,
				WebSearch:                 1,
				ImageGeneration:           1,
				WebSearchQueryPresent:     true,
				ImageRevisedPromptPresent: true,
			},
		},
	)
	if err != nil {
		t.Fatalf("BuildTurnEventsPayload: %v", err)
	}

	rawStr := string(turnBytes)
	// Strictly forbid 0.180-alpha unreleased fields!
	for _, forbidden := range []string{
		"windows_mxc_opt_out",
		"granular_approval_config",
		"sampling_request_id",
		"predecessor_response_ids",
	} {
		if strings.Contains(rawStr, forbidden) {
			t.Fatalf("0.180-alpha field %q leaked into rust-v0.179.0 payload: %s", forbidden, rawStr)
		}
	}

	turnDoc := gjson.ParseBytes(turnBytes)
	events := turnDoc.Get("events").Array()
	if len(events) != 4 {
		t.Fatalf("expected 4 events (turn + web_search + image_generation + compaction), got %d: %s", len(events), rawStr)
	}
	tp := events[0].Get("event_params")
	if events[0].Get("event_type").Str != "codex_turn_event" {
		t.Fatalf("events[0] = %q", events[0].Get("event_type").Str)
	}
	// Verify flat critical_path_* fields at top level of event_params (not nested).
	for _, cpKey := range []string{
		"critical_path_status",
		"critical_path_duration_ms",
		"critical_path_inference_ms",
		"critical_path_sampling_ms",
		"critical_path_sampling_engine_ttft_ms",
		"critical_path_sampling_engine_generation_ms",
		"critical_path_compaction_ms",
		"critical_path_auto_review_ms",
		"critical_path_auto_review_overhead_ms",
		"critical_path_user_wait_ms",
		"critical_path_tools_ms",
		"critical_path_overhead_ms",
		"critical_path_unknown_ms",
	} {
		if !tp.Get(cpKey).Exists() {
			t.Fatalf("missing flattened %q in codex_turn_event", cpKey)
		}
	}
	if tp.Get("service_tier").Str != "default" {
		t.Fatalf("service_tier = %q, want default", tp.Get("service_tier").Str)
	}
	// started_at and completed_at MUST be Unix seconds, while duration_ms is milliseconds.
	if tp.Get("started_at").Uint() != 1767225608 || tp.Get("completed_at").Uint() != 1767225610 {
		t.Fatalf("started_at/completed_at must be Unix seconds, got %d / %d", tp.Get("started_at").Uint(), tp.Get("completed_at").Uint())
	}
	if tp.Get("total_tool_call_count").Int() != 3 || tp.Get("web_search_count").Int() != 1 ||
		tp.Get("image_generation_count").Int() != 1 || tp.Get("input_tokens").Int() != 5000 ||
		tp.Get("total_tokens").Int() != 5600 {
		t.Fatalf("unexpected tool/token counts: %s", tp.Raw)
	}

	// Verify tool item events use millisecond started_at_ms / completed_at_ms, while compaction uses seconds.
	if events[1].Get("event_type").Str != "codex_web_search_event" ||
		events[1].Get("event_params.completed_at_ms").Uint() != 1767225610_400 {
		t.Fatalf("unexpected web_search event: %s", events[1].Raw)
	}
	if events[2].Get("event_type").Str != "codex_image_generation_event" ||
		!events[2].Get("event_params.revised_prompt_present").Bool() {
		t.Fatalf("unexpected image_generation event: %s", events[2].Raw)
	}
	if events[3].Get("event_type").Str != "codex_compaction_event" ||
		events[3].Get("event_params.completed_at").Uint() != 1767225610 {
		t.Fatalf("unexpected compaction event: %s", events[3].Raw)
	}
}

func TestOTLPDualPostAndStatsigDisabledFilter(t *testing.T) {
	persona := ResolvePersona(
		"codex-tui/0.179.0 (Mac OS 15.3.0; arm64) Apple_Terminal/455 (codex-tui; 0.179.0)",
		"codex-tui",
		"0.179.0",
	)
	now := time.Date(2026, 12, 18, 16, 1, 0, 0, time.UTC)
	sh := newOtelMinuteShard(now.Unix()/60-1, "node-1", now.UnixNano())

	// Attempt to record all 11 STATSIG_DISABLED_METRICS: every single one MUST be dropped!
	for name := range statsigDisabledMetrics {
		sh.AddCounter(name, 5, map[string]string{"model": "gpt-5"}, now.UnixNano())
		sh.AddDurationMs(name, 42, map[string]string{"model": "gpt-5"}, now.UnixNano())
	}
	if sh.HasMetrics() {
		t.Fatal("all 11 STATSIG_DISABLED_METRICS must be filtered out")
	}

	ttft := int64(150)
	dur := int64(900)
	conn := int64(25)
	ovh := float64(12)
	inf := float64(850)
	dis1 := float64(99)
	tbt := float64(8)
	sh.RecordTurnMetrics(persona, "gpt-5.3-codex", false, BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		Transport:       "ws",
		Status:          101,
		CompletedStatus: "completed",
		TTFTMs:          &ttft,
		DurationMs:      &dur,
		ConnectMs:       &conn,
		WSTiming: &WSTimingObservation{
			OverheadMs:       &ovh,
			InferenceMs:      &inf,
			EngineIAPITTFTMs: &dis1, // in STATSIG_DISABLED_METRICS -> must be filtered!
			EngineIAPITBTMs:  &tbt,  // allowed!
		},
		Tools: &ToolsObservation{Total: 2},
	}, now.UnixNano())

	payloads, err := BuildOTLPMetricPayloads(persona, sh, now.UnixNano())
	if err != nil {
		t.Fatalf("BuildOTLPMetricPayloads: %v", err)
	}
	if len(payloads) != 2 {
		t.Fatalf("expected 2 independent OTLP POST payloads (v1 + v2 exponential), got %d", len(payloads))
	}

	p1 := gjson.ParseBytes(payloads[0])
	p2 := gjson.ParseBytes(payloads[1])

	// Verify Resource attributes on POST 1 (and Mac_OS preservation!).
	resAttrs := make(map[string]string)
	p1.Get("resourceMetrics.0.resource.attributes").ForEach(func(_, kv gjson.Result) bool {
		resAttrs[kv.Get("key").Str] = kv.Get("value.stringValue").Str
		return true
	})
	if resAttrs["service.name"] != "codex_cli_rs" || resAttrs["os"] != "Mac_OS" ||
		resAttrs["os_version"] != "15.3.0" || resAttrs["env"] != "dev" {
		t.Fatalf("unexpected OTLP Resource attributes: %+v", resAttrs)
	}
	if p1.Get("resourceMetrics.0.scopeMetrics.0.scope.name").Str != "codex" {
		t.Fatalf("unexpected scope: %s", p1.Get("resourceMetrics.0.scopeMetrics.0.scope").Raw)
	}

	// POST 1 must have sum + explicit histogram, zero exponentialHistogram, zero disabled metrics.
	hasSum, hasHist := false, false
	for _, m := range p1.Get("resourceMetrics.0.scopeMetrics.0.metrics").Array() {
		name := m.Get("name").Str
		if IsStatsigDisabledMetric(name) {
			t.Fatalf("disabled metric %q leaked into POST 1", name)
		}
		if strings.Contains(name, ".v2.") || m.Get("exponentialHistogram").Exists() {
			t.Fatalf("v2 exponential histogram leaked into POST 1: %s", m.Raw)
		}
		if m.Get("sum").Exists() {
			hasSum = true
		}
		if m.Get("histogram").Exists() {
			hasHist = true
		}
	}
	if !hasSum || !hasHist {
		t.Fatalf("POST 1 missing sum (%v) or v1 histogram (%v)", hasSum, hasHist)
	}

	// POST 2 must contain ONLY .v2. Base2 exponentialHistogram metrics!
	p2Metrics := p2.Get("resourceMetrics.0.scopeMetrics.0.metrics").Array()
	if len(p2Metrics) == 0 {
		t.Fatal("POST 2 had no v2 exponential histograms")
	}
	sawTTFTV2 := false
	for _, m := range p2Metrics {
		name := m.Get("name").Str
		if !strings.Contains(name, ".v2.") || !m.Get("exponentialHistogram").Exists() {
			t.Fatalf("POST 2 metric %q is not a .v2. exponentialHistogram: %s", name, m.Raw)
		}
		if name == "codex.turn.ttft.v2.duration_ms" {
			sawTTFTV2 = true
		}
	}
	if !sawTTFTV2 {
		t.Fatalf("expected codex.turn.ttft.v2.duration_ms in POST 2: %s", payloads[1])
	}

	// Verify Statsig bootstrap 8-field body.
	bootBody, err := BuildStatsigBootstrapBody(persona, "550e8400-e29b-41d4-a716-446655440000")
	if err != nil {
		t.Fatalf("BuildStatsigBootstrapBody: %v", err)
	}
	var bootMap map[string]any
	if err := json.Unmarshal(bootBody, &bootMap); err != nil || len(bootMap) != 8 {
		t.Fatalf("expected exact 8 fields in statsig/bootstrap body, got %d: %s", len(bootMap), bootBody)
	}
	if bootMap["system_name"] != "macos" || bootMap["window_type"] != "tui" || bootMap["brand_name"] != "codex" {
		t.Fatalf("unexpected statsig/bootstrap fields: %s", bootBody)
	}
}

func TestCodexDesktopAnalyticsStdioAndMultiAgentOTLPMetrics(t *testing.T) {
	desktop := ResolvePersona(
		"Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
		"",
		"0.179.0",
	)
	initBytes, err := BuildThreadInitializedPayload(
		desktop,
		"01970000-0000-7000-8000-000000000100",
		"01970000-0000-7000-8000-000000000100",
		"gpt-5.3-codex",
		"user",
		"",
		"",
		false,
		1767225600,
	)
	if err != nil {
		t.Fatalf("BuildThreadInitializedPayload desktop: %v", err)
	}
	ep := gjson.GetBytes(initBytes, "events.0.event_params")
	if ep.Get("app_server_client.product_client_id").Str != "Codex Desktop" ||
		ep.Get("app_server_client.client_name").Str != "Codex Desktop" ||
		ep.Get("app_server_client.client_version").Str != "26.1215.22330" ||
		ep.Get("app_server_client.rpc_transport").Str != "stdio" {
		t.Fatalf("unexpected Codex Desktop app_server_client: %s", ep.Get("app_server_client").Raw)
	}
	if ep.Get("runtime.codex_rs_version").Str != "0.179.0" ||
		ep.Get("runtime.runtime_os").Str != "macos" ||
		ep.Get("runtime.runtime_os_version").Str != "15.7.1" ||
		ep.Get("runtime.runtime_arch").Str != "aarch64" {
		t.Fatalf("unexpected Codex Desktop runtime: %s", ep.Get("runtime").Raw)
	}

	sessTags := SessionMetricTags(desktop, "gpt-5.3-codex")
	if sessTags["originator"] != "codex_desktop" {
		t.Fatalf("SessionMetricTags originator = %q, want codex_desktop", sessTags["originator"])
	}

	now := time.Date(2026, 12, 18, 17, 1, 0, 0, time.UTC)
	sh := newOtelMinuteShard(now.Unix()/60-1, "node-1", now.UnixNano())
	sh.RecordMultiAgentSpawned(desktop, now.UnixNano())
	sh.RecordMultiAgentTurnLifecycle(desktop, "initial", "started", "", "", now.UnixNano())
	sh.RecordMultiAgentTurnLifecycle(desktop, "initial", "completed", "", "", now.UnixNano())
	sh.RecordMultiAgentTurnLifecycle(desktop, "follow_up", "interrupted", "", "interrupted", now.UnixNano())

	payloads, err := BuildOTLPMetricPayloads(desktop, sh, now.UnixNano())
	if err != nil || len(payloads) != 1 {
		t.Fatalf("BuildOTLPMetricPayloads multi-agent: len=%d err=%v", len(payloads), err)
	}
	doc := gjson.ParseBytes(payloads[0])
	metricsByName := make(map[string]gjson.Result)
	for _, m := range doc.Get("resourceMetrics.0.scopeMetrics.0.metrics").Array() {
		metricsByName[m.Get("name").Str] = m
	}

	spawned, ok := metricsByName["codex.multi_agent.spawned"]
	if !ok {
		t.Fatalf("missing codex.multi_agent.spawned in %s", payloads[0])
	}
	spawnAttrs := make(map[string]string)
	spawned.Get("sum.dataPoints.0.attributes").ForEach(func(_, kv gjson.Result) bool {
		spawnAttrs[kv.Get("key").Str] = kv.Get("value.stringValue").Str
		return true
	})
	if len(spawnAttrs) != 2 || spawnAttrs["originator"] != "codex_desktop" || spawnAttrs["product_sku"] != ProductSKU {
		t.Fatalf("unexpected codex.multi_agent.spawned tags (must omit model/auth_mode/app.version): %+v", spawnAttrs)
	}

	lifecycle, ok := metricsByName["codex.multi_agent.turn.lifecycle"]
	if !ok {
		t.Fatalf("missing codex.multi_agent.turn.lifecycle in %s", payloads[0])
	}
	dps := lifecycle.Get("sum.dataPoints").Array()
	if len(dps) != 3 {
		t.Fatalf("expected 3 distinct lifecycle series, got %d: %s", len(dps), lifecycle.Raw)
	}
	for _, dp := range dps {
		attrs := make(map[string]string)
		dp.Get("attributes").ForEach(func(_, kv gjson.Result) bool {
			attrs[kv.Get("key").Str] = kv.Get("value.stringValue").Str
			return true
		})
		if attrs["originator"] != "codex_desktop" || attrs["product_sku"] != ProductSKU {
			t.Fatalf("unexpected lifecycle base tags: %+v", attrs)
		}
		for _, forbidden := range []string{"model", "auth_mode", "session_source", "app.version"} {
			if _, leaked := attrs[forbidden]; leaked {
				t.Fatalf("subagent counter leaked session tag %q: %+v", forbidden, attrs)
			}
		}
	}
}
