package codex

import (
	"runtime"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestCodexBodyStrictWireShape(t *testing.T) {
	// 1. Non-empty top-level instructions moves to input[0] developer message and instructions is removed.
	out, err := codexBody([]byte(`{"model":"gpt-6-sol","instructions":"You are Codex","input":"hi","temperature":0.5,"user":"u1","previous_response_id":"resp_old"}`))
	if err != nil {
		t.Fatal(err)
	}
	doc := gjson.ParseBytes(out)
	if doc.Get("instructions").Exists() || doc.Get("temperature").Exists() || doc.Get("user").Exists() || doc.Get("previous_response_id").Exists() {
		t.Fatalf("unexpected removed fields in HTTP body: %s", out)
	}
	if doc.Get("input.0.type").Str != "message" || doc.Get("input.0.role").Str != "developer" ||
		doc.Get("input.0.content.0.type").Str != "input_text" || doc.Get("input.0.content.0.text").Str != "You are Codex" ||
		doc.Get("input.1.role").Str != "user" || doc.Get("input.1.content.0.text").Str != "hi" {
		t.Fatalf("instructions + string input rewrite = %s", out)
	}
	if doc.Get("store").Raw != "false" || doc.Get("stream").Raw != "true" ||
		doc.Get("tool_choice").Str != "auto" || doc.Get("parallel_tool_calls").Raw != "false" ||
		doc.Get("include.0").Str != "reasoning.encrypted_content" || !doc.Get("client_metadata").IsObject() {
		t.Fatalf("missing required ResponsesApiRequest fields: %s", out)
	}

	// 2. Empty or null instructions is simply removed without adding a blank developer message.
	for _, raw := range []string{`{"model":"m","instructions":"","input":[]}`, `{"model":"m","instructions":null}`} {
		b, err := codexBody([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		g := gjson.ParseBytes(b)
		if g.Get("instructions").Exists() || g.Get("input").Raw != "[]" {
			t.Fatalf("empty/null instructions = %s", b)
		}
	}

	// 3. stream_options strips include_usage while keeping reasoning_summary_delivery; explicit tool_choice, parallel_tool_calls, and include are preserved.
	soDrop, err := codexBody([]byte(`{"model":"m","previous_response_id":"resp_2","stream_options":{"include_usage":true},"input":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	gDrop := gjson.ParseBytes(soDrop)
	if gDrop.Get("previous_response_id").Exists() || gDrop.Get("stream_options").Exists() {
		t.Fatalf("include_usage / previous_response_id body = %s", soDrop)
	}

	soKeep, err := codexBody([]byte(`{"model":"m","stream_options":{"reasoning_summary_delivery":"sequential_cutoff","include_usage":true},"include":["output.encrypted_content"],"tool_choice":"none","parallel_tool_calls":true}`))
	if err != nil {
		t.Fatal(err)
	}
	gKeep := gjson.ParseBytes(soKeep)
	if gKeep.Get("stream_options.reasoning_summary_delivery").Str != "sequential_cutoff" ||
		gKeep.Get("stream_options.include_usage").Exists() ||
		gKeep.Get("tool_choice").Str != "none" || gKeep.Get("parallel_tool_calls").Raw != "true" ||
		gKeep.Get("include.#").Int() != 2 || gKeep.Get("include.1").Str != "reasoning.encrypted_content" {
		t.Fatalf("preserved fields = %s", soKeep)
	}

	// 4. service_tier normalizes "fast" -> "priority", keeps valid tiers, and strips invalid values.
	stFast, stInfo, err := codexBodyWithIdentity([]byte(`{"model":"gpt-6-sol","service_tier":"fast","input":[]}`), deriveTurnIdentity(1, 2, []byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(stFast, "service_tier").Str != "priority" || stInfo.serviceTier != "priority" {
		t.Fatalf("service_tier fast normalization = %s, info=%+v", stFast, stInfo)
	}
	stBad, stBadInfo, err := codexBodyWithIdentity([]byte(`{"model":"gpt-6-sol","service_tier":"bogus","input":[]}`), deriveTurnIdentity(1, 2, []byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(stBad, "service_tier").Exists() || stBadInfo.serviceTier != "" {
		t.Fatalf("service_tier bogus normalization = %s, info=%+v", stBad, stBadInfo)
	}

	// 5. Every unsupported field is stripped on HTTP /responses.
	for _, f := range unsupportedFields {
		res, err := codexBody([]byte(`{"model":"m","` + f + `":1}`))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if gjson.GetBytes(res, f).Exists() {
			t.Errorf("unsupported field %q was not removed: %s", f, res)
		}
	}
}

func TestSystemItemsBecomeDeveloper(t *testing.T) {
	in := `{"instructions":"top rule","input":[{"role":"system","content":"be brief"},{"type":"function_call","call_id":"c","name":"f","arguments":"{\"role\":\"system\"}"},` +
		`{"role":"user","content":"system"},{"type":"message","role" : "system","content":[{"type":"input_text","text":"x"}]},{"role":"developer","content":"d"}]}`
	out, err := codexBody([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	g := gjson.ParseBytes(out)
	if g.Get("instructions").Exists() ||
		g.Get("input.0.role").Str != "developer" || g.Get("input.0.content.0.text").Str != "top rule" ||
		g.Get("input.1.role").Str != "developer" || g.Get("input.1.content").Str != "be brief" ||
		g.Get("input.2.arguments").Str != `{"role":"system"}` ||
		g.Get("input.3.role").Str != "user" || g.Get("input.3.content").Str != "system" ||
		g.Get("input.4.role").Str != "developer" {
		t.Fatalf("got %s", out)
	}
}

func TestCodexBodyAllocations(t *testing.T) {
	body := []byte(`{"model":"m","input":[{"role":"system","content":"s"},{"role":"user","content":"` + strings.Repeat("x", 16<<20) + `"}],"temperature":1}`)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	out, err := codexBody(body)
	runtime.ReadMemStats(&after)
	if err != nil || len(out) < len(body) {
		t.Fatalf("out %d bytes: %v", len(out), err)
	}
	if extra := after.TotalAlloc - before.TotalAlloc; extra > 4*uint64(len(body)) {
		t.Fatalf("allocated %d bytes for a %d byte body", extra, len(body))
	}
}

func TestHostOSAndTerminalDetection(t *testing.T) {
	if !strings.HasPrefix(UserAgent, OfficialOriginator+"/"+OfficialVersion+" (") || !strings.Contains(UserAgent, "; ") || strings.HasSuffix(UserAgent, " unknown") {
		t.Fatalf("unexpected default UserAgent = %q", UserAgent)
	}
	lookup := func(env map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	}
	if got := detectTerminalFrom(lookup(map[string]string{"TERM_PROGRAM": "vscode", "TERM_PROGRAM_VERSION": "1.99.0"})); got != "vscode/1.99.0" {
		t.Fatalf("vscode terminal = %q", got)
	}
	if got := detectTerminalFrom(lookup(map[string]string{"TERM_PROGRAM": "tmux", "WT_SESSION": "1"})); got != "WindowsTerminal" {
		t.Fatalf("tmux+WT_SESSION terminal = %q", got)
	}
	if got := detectTerminalFrom(lookup(nil)); got != "unknown" {
		t.Fatalf("empty env terminal = %q", got)
	}
	if got := parseMacOSProductVersion("<plist><dict><key>ProductVersion</key><string>15.3.1</string></dict></plist>"); got != "15.3.1" {
		t.Fatalf("macos plist = %q", got)
	}
}

func TestClientMetadataPreservesFieldsWhileIsolatingAccountIDs(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc1 := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	acc2 := credentials{AccessToken: "at-2", ChatGPTAccountID: "acct-2", InstallationID: "22222222-2222-4222-8222-222222222222"}

	incoming := []byte(`{
		"model": "gpt-6-sol",
		"reasoning": {"context": "all_turns"},
		"input": [{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],
		"client_metadata": {
			"x-codex-installation-id": "client-local-install-id",
			"session_id": "client-local-session",
			"thread_id": "client-local-thread",
			"turn_id": "client-local-turn-1",
			"x-codex-window-id": "client-local-thread:3",
			"x-openai-subagent": "review",
			"x-codex-parent-thread-id": "client-local-thread",
			"x-codex-turn-state": "sticky-state-body-bypass",
			"x-openai-memgen-request": "true",
			"x-openai-internal-codex-responses-lite": "true",
			"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
			"tracestate": "vendor=leak",
			"custom_client_tracking_id": "must-not-correlate-accounts",
			"x-codex-ws-stream-request-start-ms": "1777777777000",
			"ws_request_header_tracestate": "ignored-ws-only",
			"guardian_credits_requested": "true",
			"x-codex-turn-metadata": "{\"installation_id\":\"client-local-install-id\",\"session_id\":\"client-local-session\",\"thread_id\":\"client-local-thread\",\"turn_id\":\"client-local-turn-1\",\"turn_started_at_unix_ms\":1777777777123,\"request_kind\":\"compaction\",\"workspaces\":{\"/repo/目录\":{\"latest_git_commit_hash\":\"abc1234\",\"has_changes\":true}},\"custom_tm_fingerprint\":\"drop-me\",\"tool_namespaces_info\":{\"mcp\":2}}"
		}
	}`)
	incomingTurn2 := []byte(`{
		"model": "gpt-6-sol",
		"input": [{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}],
		"client_metadata": {
			"x-codex-installation-id": "client-local-install-id",
			"session_id": "client-local-session",
			"thread_id": "client-local-thread",
			"turn_id": "client-local-turn-2",
			"x-codex-window-id": "client-local-thread:3"
		}
	}`)

	h1, b1, err := p.buildResponsesPayload(acc1, 10, 5, incoming)
	if err != nil {
		t.Fatal(err)
	}
	h1Turn2, b1Turn2, err := p.buildResponsesPayload(acc1, 10, 5, incomingTurn2)
	if err != nil {
		t.Fatal(err)
	}
	h2, b2, err := p.buildResponsesPayload(acc2, 20, 5, incoming)
	if err != nil {
		t.Fatal(err)
	}

	g1 := gjson.ParseBytes(b1)
	g1T2 := gjson.ParseBytes(b1Turn2)
	g2 := gjson.ParseBytes(b2)

	// 1. `installation_id` is fixed per account (client-supplied value ignored, distinct across accounts),
	//    `session_id`, `thread_id`, `turn_id` are salt-hashed per account:
	//    - never equal to client's raw IDs,
	//    - `installation_id`, `session_id`, `thread_id` stay identical across Turn 1 and Turn 2 on acc1,
	//    - `turn_id` differs between Turn 1 and Turn 2,
	//    - every ID differs between acc1 and acc2!
	inst1 := g1.Get("client_metadata.x-codex-installation-id").Str
	inst2 := g2.Get("client_metadata.x-codex-installation-id").Str
	if inst1 != acc1.InstallationID || inst2 != acc2.InstallationID || inst1 == "client-local-install-id" || inst1 == inst2 {
		t.Fatalf("fixed installation_id mismatch: inst1=%q (want %q) inst2=%q (want %q)", inst1, acc1.InstallationID, inst2, acc2.InstallationID)
	}
	h1T2Inst := g1T2.Get("client_metadata.x-codex-installation-id").Str
	if h1T2Inst != acc1.InstallationID {
		t.Fatalf("Turn 2 installation_id = %q, want %q", h1T2Inst, acc1.InstallationID)
	}
	if g1T2.Get("client_metadata.x-codex-installation-id").Str != inst1 ||
		h1Turn2["session-id"] != h1["session-id"] ||
		h1Turn2["thread-id"] != h1["thread-id"] ||
		g1T2.Get("client_metadata.turn_id").Str == g1.Get("client_metadata.turn_id").Str {
		t.Fatalf("multi-turn continuity broken on acc1: h1=%v h1T2=%v", h1, h1Turn2)
	}
	if h1["session-id"] == h2["session-id"] || h1["thread-id"] == h2["thread-id"] {
		t.Fatalf("session/thread not isolated across accounts")
	}
	// Window suffix `:3` preserved on salted thread_id!
	if h1["x-codex-window-id"] != h1["thread-id"]+`:3` {
		t.Fatalf("window_id = %q, want %q:3", h1["x-codex-window-id"], h1["thread-id"])
	}
	// Because `x-codex-parent-thread-id` had the same raw value as `thread_id` ("client-local-thread"),
	// salt-hashing in the "thread" domain maps it to the exact same salted UUID on acc1!
	if h1["x-codex-parent-thread-id"] != h1["thread-id"] || h1["x-codex-parent-thread-id"] == h2["x-codex-parent-thread-id"] {
		t.Fatalf("parent_thread_id lineage correlation failed: parent=%q thread=%q", h1["x-codex-parent-thread-id"], h1["thread-id"])
	}

	// 2. Conditional HTTP headers & client_metadata preserved, while body `x-codex-turn-state`
	//    NEVER bypasses Core's `accountBoundHeaders` into an HTTP header, and `traceparent` /
	//    `tracestate` / `ws_request_header_*` are never forwarded!
	if g1.Get("client_metadata.guardian_credits_requested").Str != "true" ||
		h1["x-openai-subagent"] != "review" ||
		h1["x-codex-turn-state"] != "" ||
		h1["x-openai-memgen-request"] != "true" ||
		h1["x-openai-internal-codex-responses-lite"] != "true" ||
		h1["traceparent"] != "" ||
		h1["tracestate"] != "" {
		t.Fatalf("conditional headers / metadata mismatch: headers=%v body=%s", h1, b1)
	}

	// 3. Client's `turn_started_at_unix_ms` (1777777777123) is kept on Turn 1, while Turn 2 (omitted) stamps `testNow.UnixMilli()`,
	//    and `workspaces` / unknown turn_metadata keys are stripped so accounts cannot be correlated!
	bodyTM := gjson.Parse(g1.Get("client_metadata.x-codex-turn-metadata").Str)
	hdrTM := gjson.Parse(h1["x-codex-turn-metadata"])
	hdrTM2 := gjson.Parse(h1Turn2["x-codex-turn-metadata"])
	if bodyTM.Get("turn_started_at_unix_ms").Int() != 1777777777123 || hdrTM.Get("turn_started_at_unix_ms").Int() != 1777777777123 {
		t.Fatalf("client turn_started_at_unix_ms not preserved: %s", bodyTM.Raw)
	}
	if hdrTM2.Get("turn_started_at_unix_ms").Int() != testNow.UnixMilli() {
		t.Fatalf("fallback turn_started_at_unix_ms = %d, want %d", hdrTM2.Get("turn_started_at_unix_ms").Int(), testNow.UnixMilli())
	}
	if bodyTM.Get("window_number").Int() != 3 || bodyTM.Get("request_kind").Str != "compaction" ||
		bodyTM.Get("workspaces").Exists() || hdrTM.Get("workspaces").Exists() ||
		bodyTM.Get("custom_tm_fingerprint").Exists() || hdrTM.Get("custom_tm_fingerprint").Exists() ||
		bodyTM.Get("tool_namespaces_info.mcp").Int() != 2 || hdrTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("turn_metadata fields mismatch: body=%s hdr=%s", bodyTM.Raw, hdrTM.Raw)
	}
	// Header-only, unknown, and stray WS keys are stripped from HTTP `client_metadata`.
	if g1.Get("client_metadata.x-codex-turn-state").Exists() ||
		g1.Get("client_metadata.x-openai-internal-codex-responses-lite").Exists() ||
		g1.Get("client_metadata.x-openai-memgen-request").Exists() ||
		g1.Get("client_metadata.x-codex-ws-stream-request-start-ms").Exists() ||
		g1.Get("client_metadata.ws_request_header_tracestate").Exists() ||
		g1.Get("client_metadata.traceparent").Exists() ||
		g1.Get("client_metadata.tracestate").Exists() ||
		g1.Get("client_metadata.custom_client_tracking_id").Exists() {
		t.Fatalf("header-only or unknown keys leaked into HTTP client_metadata: %s", g1.Get("client_metadata").Raw)
	}

	// 4. `x-openai-internal-codex-responses-lite` in `client_metadata` (without `reasoning.context = all_turns`)
	//    and `x-openai-subagent = memory_consolidation` set their HTTP headers and strip header-only keys from `client_metadata`.
	liteMemBody := []byte(`{
		"model": "gpt-6-sol",
		"input": "consolidate",
		"client_metadata": {
			"x-openai-internal-codex-responses-lite": "true",
			"x-openai-subagent": "memory_consolidation"
		}
	}`)
	hLite, bLite, err := p.buildResponsesPayload(acc1, 10, 5, liteMemBody)
	if err != nil {
		t.Fatal(err)
	}
	if hLite["x-openai-internal-codex-responses-lite"] != "true" || hLite["x-openai-memgen-request"] != "true" {
		t.Fatalf("expected responses-lite and memgen headers from client_metadata, got %v", hLite)
	}
	if gjson.GetBytes(bLite, "client_metadata.x-openai-internal-codex-responses-lite").Exists() {
		t.Fatalf("x-openai-internal-codex-responses-lite leaked into outbound client_metadata: %s", bLite)
	}

	// 5. Varying inbound `x-codex-installation-id` across different API keys MUST keep outbound
	//    `installation_id` strictly equal to the account's fixed InstallationID.
	altInstBody := []byte(`{
		"model": "gpt-6-sol",
		"input": "hello",
		"client_metadata": {
			"x-codex-installation-id": "another-client-inst-999"
		}
	}`)
	hAlt, bAlt, err := p.buildResponsesPayload(acc1, 10, 999, altInstBody)
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(bAlt, "client_metadata.x-codex-installation-id").Str; got != acc1.InstallationID {
		t.Fatalf("alt apiKey outbound client_metadata installation_id = %q, want %q", got, acc1.InstallationID)
	}
	if got := gjson.Parse(hAlt["x-codex-turn-metadata"]).Get("installation_id").Str; got != acc1.InstallationID {
		t.Fatalf("alt apiKey turn_metadata installation_id = %q, want %q", got, acc1.InstallationID)
	}
}

func TestOfficialCorrelationInvariantsAcrossRootSubagentInternalAndFork(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc1 := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	acc2 := credentials{AccessToken: "at-2", ChatGPTAccountID: "acct-2", InstallationID: "22222222-2222-4222-8222-222222222222"}

	// Genuine UUIDv7s with real monotonic 2026 millisecond timestamps:
	// rootThreadTs = 1795940000000 -> 019ab73f-ef00-7abc-8def-0123456789ab
	// rootTurnTs   = 1795940000500 -> 019ab73f-f0f4-7111-8222-333344445555
	// childThreadTs= 1795940005000 -> 019ab740-0288-7333-8444-555566667777
	// childTurnTs  = 1795940005100 -> 019ab740-02ec-7555-8666-777788889999
	rawRootThread := "019ab73f-ef00-7abc-8def-0123456789ab"
	rawRootTurn := "019ab73f-f0f4-7111-8222-333344445555"
	rawUserMsgUUID := "019ab73f-f0f5-7999-8aaa-bbbbccccdddd"
	rawChildThread := "019ab740-0288-7333-8444-555566667777"
	rawChildTurn := "019ab740-02ec-7555-8666-777788889999"

	baseText := "Base Codex instructions"
	rawBaseMsgID := "msg_" + threadContentUUIDv5(rawRootThread, []byte(baseText))
	serverEncryptedID := "rs_019ab73f-f0fa-7bbb-8ccc-ddddeeeeffff"
	validFernetBlob := "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y"

	// 1. Root session turn (session_id == thread_id, root_turn_id == turn_id, input UUIDv5 + UUIDv7 + encrypted_content).
	rootReq := []byte(`{
		"model": "gpt-6-sol",
		"prompt_cache_key": "` + rawRootThread + `",
		"input": [
			{"id":"` + rawBaseMsgID + `","type":"message","role":"developer","content":[{"type":"input_text","text":"` + baseText + `"}]},
			{"id":"msg_` + rawUserMsgUUID + `","type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]},
			{"id":"` + serverEncryptedID + `","type":"reasoning","summary":[],"encrypted_content":"` + validFernetBlob + `"}
		],
		"client_metadata": {
			"x-codex-installation-id": "550e8400-e29b-41d4-a716-446655440000",
			"session_id": "` + rawRootThread + `",
			"thread_id": "` + rawRootThread + `",
			"turn_id": "` + rawRootTurn + `",
			"root_turn_id": "` + rawRootTurn + `",
			"x-codex-window-id": "` + rawRootThread + `:0",
			"x-codex-turn-metadata": "{\"installation_id\":\"550e8400-e29b-41d4-a716-446655440000\",\"session_id\":\"` + rawRootThread + `\",\"thread_id\":\"` + rawRootThread + `\",\"turn_id\":\"` + rawRootTurn + `\",\"root_turn_id\":\"` + rawRootTurn + `\",\"window_id\":\"` + rawRootThread + `:0\",\"window_number\":0,\"request_kind\":\"turn\"}"
		}
	}`)
	hRoot, bRoot, err := p.buildResponsesPayload(acc1, 10, 5, rootReq)
	if err != nil {
		t.Fatal(err)
	}
	gRoot := gjson.ParseBytes(bRoot)
	rootTM := gjson.Parse(gRoot.Get("client_metadata.x-codex-turn-metadata").Str)
	saltedRootThread := hRoot["thread-id"]
	saltedRootTurn := gRoot.Get("client_metadata.turn_id").Str

	// Root invariants: session_id == thread_id == prompt_cache_key == x-client-request-id, root_turn_id == turn_id.
	if hRoot["session-id"] != saltedRootThread ||
		hRoot["x-client-request-id"] != saltedRootThread ||
		hRoot["x-codex-window-id"] != saltedRootThread+":0" ||
		gRoot.Get("prompt_cache_key").Str != saltedRootThread ||
		gRoot.Get("client_metadata.session_id").Str != saltedRootThread ||
		gRoot.Get("client_metadata.thread_id").Str != saltedRootThread ||
		rootTM.Get("session_id").Str != saltedRootThread ||
		rootTM.Get("thread_id").Str != saltedRootThread {
		t.Fatalf("root session/thread correlation broken: headers=%v body=%s", hRoot, bRoot)
	}
	if gRoot.Get("client_metadata.root_turn_id").Str != saltedRootTurn ||
		rootTM.Get("root_turn_id").Str != saltedRootTurn {
		t.Fatalf("root_turn_id != turn_id on root turn: cm=%s tm=%s", gRoot.Get("client_metadata").Raw, rootTM.Raw)
	}
	// Same-account canonical UUIDv7 pass-through: valid client UUIDv7s are preserved verbatim while installation_id is replaced!
	if saltedRootThread != rawRootThread || saltedRootTurn != rawRootTurn {
		t.Fatalf("valid canonical UUIDv7 must be preserved on same account: thread=%q (want %q) turn=%q (want %q)",
			saltedRootThread, rawRootThread, saltedRootTurn, rawRootTurn)
	}
	if hRoot["x-codex-installation-id"] != acc1.InstallationID || gRoot.Get("client_metadata.originator").Str != Originator {
		t.Fatalf("installation_id / originator not enforced: headers=%v cm=%s", hRoot, gRoot.Get("client_metadata").Raw)
	}
	// Developer `input[0].id` computed with `Uuid::new_v5(Uuid::new_v5(OID, saltedRootThread), baseText)`!
	wantBaseMsgID := "msg_" + threadContentUUIDv5(saltedRootThread, []byte(baseText))
	if got := gRoot.Get("input.0.id").Str; got != wantBaseMsgID {
		t.Fatalf("input[0].id = %q, want recomputed UUIDv5 %q", got, wantBaseMsgID)
	}
	// User `input[1].id` preserved as canonical UUIDv7 on same account; `input[2]` (`reasoning` with `encrypted_content`)
	// strips outer `id` (avoiding `400 invalid_encrypted_content` when downstream relays rewrite `rs_*`) while preserving `encrypted_content`!
	if got := gRoot.Get("input.1.id").Str; got != "msg_"+rawUserMsgUUID {
		t.Fatalf("input[1].id = %q, want preserved UUIDv7 %q", got, "msg_"+rawUserMsgUUID)
	}
	if gRoot.Get("input.2.id").Exists() || gRoot.Get("input.2.encrypted_content").Str != validFernetBlob {
		t.Fatalf("reasoning replay item sanitization failed: %s", gRoot.Get("input.2").Raw)
	}

	// Cross-account failover (`forceSalted == true`) salts UUIDv7 while preserving 48-bit timestamp prefix and recomputing UUIDv5!
	hRootFailover, bRootFailover, err := p.buildPayloadWithForceSalted(acc2, 20, 5, "", nil, rootReq, true, false, true)
	if err != nil {
		t.Fatal(err)
	}
	gRootFailover := gjson.ParseBytes(bRootFailover)
	failoverThread := hRootFailover["thread-id"]
	if !strings.HasPrefix(failoverThread, "019ab73f-ef00-7") || failoverThread == rawRootThread {
		t.Fatalf("UUIDv7 timestamp prefix not preserved on failover salted thread = %q", failoverThread)
	}
	if got := gRootFailover.Get("input.0.id").Str; got != "msg_"+threadContentUUIDv5(failoverThread, []byte(baseText)) {
		t.Fatalf("failover input[0].id = %q, want recomputed UUIDv5 for failoverThread", got)
	}
	if got := gRootFailover.Get("input.1.id").Str; !strings.HasPrefix(got, "msg_019ab73f-f0f5-7") || got == "msg_"+rawUserMsgUUID {
		t.Fatalf("failover input[1].id = %q, want salted UUIDv7", got)
	}

	// 2. Child SubAgent spawned from Root:
	//    `session_id` == `parent_thread_id` == `saltedRootThread`,
	//    `parent_turn_id` == `root_turn_id` == `saltedRootTurn`,
	//    `forked_from_thread_id` cleared because `parent_thread_id` is set.
	childReq := []byte(`{
		"model": "gpt-6-sol",
		"prompt_cache_key": "` + rawRootThread + `",
		"input": [{"type":"message","role":"user","content":[{"type":"input_text","text":"subtask"}]}],
		"client_metadata": {
			"x-codex-installation-id": "550e8400-e29b-41d4-a716-446655440000",
			"session_id": "` + rawRootThread + `",
			"thread_id": "` + rawChildThread + `",
			"turn_id": "` + rawChildTurn + `",
			"parent_turn_id": "` + rawRootTurn + `",
			"root_turn_id": "` + rawRootTurn + `",
			"x-openai-subagent": "collab_spawn",
			"x-codex-window-id": "` + rawChildThread + `:0",
			"x-codex-turn-metadata": "{\"session_id\":\"` + rawRootThread + `\",\"thread_id\":\"` + rawChildThread + `\",\"parent_thread_id\":\"` + rawRootThread + `\",\"forked_from_thread_id\":\"` + rawRootThread + `\",\"turn_id\":\"` + rawChildTurn + `\",\"request_kind\":\"turn\"}"
		}
	}`)
	hChild, bChild, err := p.buildResponsesPayload(acc1, 10, 5, childReq)
	if err != nil {
		t.Fatal(err)
	}
	gChild := gjson.ParseBytes(bChild)
	childBodyTM := gjson.Parse(gChild.Get("client_metadata.x-codex-turn-metadata").Str)
	childHdrTM := gjson.Parse(hChild["x-codex-turn-metadata"])
	saltedChildThread := hChild["thread-id"]

	if saltedChildThread == saltedRootThread || !strings.HasPrefix(saltedChildThread, "019ab740-0288-7") {
		t.Fatalf("saltedChildThread = %q invalid", saltedChildThread)
	}
	// All 4 parent_thread_id projections + inherited session_id + prompt_cache_key MUST equal `saltedRootThread`!
	if hChild["session-id"] != saltedRootThread ||
		gChild.Get("prompt_cache_key").Str != saltedRootThread ||
		gChild.Get("client_metadata.session_id").Str != saltedRootThread ||
		childBodyTM.Get("session_id").Str != saltedRootThread ||
		hChild["x-codex-parent-thread-id"] != saltedRootThread ||
		gChild.Get("client_metadata.x-codex-parent-thread-id").Str != saltedRootThread ||
		childBodyTM.Get("parent_thread_id").Str != saltedRootThread ||
		childHdrTM.Get("parent_thread_id").Str != saltedRootThread {
		t.Fatalf("subagent parent_thread_id / session_id 4-way correlation broken: headers=%v body=%s", hChild, bChild)
	}
	if childBodyTM.Get("forked_from_thread_id").Exists() {
		t.Fatalf("forked_from_thread_id must be cleared when parent_thread_id is present: %s", childBodyTM.Raw)
	}
	// Both `parent_turn_id` and `root_turn_id` in BOTH `client_metadata` and `turn_metadata` MUST equal `saltedRootTurn`!
	if gChild.Get("client_metadata.parent_turn_id").Str != saltedRootTurn ||
		gChild.Get("client_metadata.root_turn_id").Str != saltedRootTurn ||
		childBodyTM.Get("parent_turn_id").Str != saltedRootTurn ||
		childBodyTM.Get("root_turn_id").Str != saltedRootTurn {
		t.Fatalf("subagent parent_turn_id / root_turn_id correlation broken: cm=%s tm=%s", gChild.Get("client_metadata").Raw, childBodyTM.Raw)
	}

	// 3. Internal derived compaction session (`prompt_cache_key = "compact:<rawRootThread>"`):
	compactReq := []byte(`{
		"model": "gpt-6-sol",
		"prompt_cache_key": "compact:` + rawRootThread + `",
		"input": [{"type":"compaction_trigger"}],
		"client_metadata": {
			"session_id": "` + rawChildThread + `",
			"thread_id": "` + rawChildThread + `",
			"x-codex-parent-thread-id": "` + rawRootThread + `"
		}
	}`)
	hCompact, bCompact, err := p.buildResponsesPayload(acc1, 10, 5, compactReq)
	if err != nil {
		t.Fatal(err)
	}
	gCompact := gjson.ParseBytes(bCompact)
	wantCompactKey := "compact:" + saltedRootThread
	if gCompact.Get("prompt_cache_key").Str != wantCompactKey ||
		hCompact["session-id"] != wantCompactKey ||
		hCompact["x-codex-parent-thread-id"] != saltedRootThread ||
		gCompact.Get("client_metadata.session_id").Str != saltedChildThread {
		t.Fatalf("internal compact session correlation broken: headers=%v body=%s", hCompact, bCompact)
	}

	// 4. Forked thread (`forked_from_thread_id = rawRootThread`, no `parent_thread_id`) + cross-account isolation:
	forkReq := []byte(`{
		"model": "gpt-6-sol",
		"input": "forked turn",
		"client_metadata": {
			"session_id": "` + rawChildThread + `",
			"thread_id": "` + rawChildThread + `",
			"x-codex-turn-metadata": "{\"forked_from_thread_id\":\"` + rawRootThread + `\",\"request_kind\":\"turn\"}"
		}
	}`)
	_, bFork1, err := p.buildResponsesPayload(acc1, 10, 5, forkReq)
	if err != nil {
		t.Fatal(err)
	}
	_, bFork2, err := p.buildPayloadWithForceSalted(acc2, 20, 5, "", nil, forkReq, true, false, true)
	if err != nil {
		t.Fatal(err)
	}
	forkTM1 := gjson.Parse(gjson.GetBytes(bFork1, "client_metadata.x-codex-turn-metadata").Str)
	forkTM2 := gjson.Parse(gjson.GetBytes(bFork2, "client_metadata.x-codex-turn-metadata").Str)
	if forkTM1.Get("forked_from_thread_id").Str != saltedRootThread ||
		forkTM2.Get("forked_from_thread_id").Str == saltedRootThread {
		t.Fatalf("forked_from_thread_id correlation/isolation broken: tm1=%s tm2=%s", forkTM1.Raw, forkTM2.Raw)
	}
}

func TestUserAgentOSAlignsTurnMetadataSandbox(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cases := []struct {
		ua          string
		clientSB    string
		wantSandbox string
	}{
		{
			ua:          "codex_cli_rs/0.179.0 (Mac OS 15.5.0; arm64) Apple_Terminal/455",
			wantSandbox: "seatbelt",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
			wantSandbox: "windows_sandbox",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color",
			wantSandbox: "seccomp",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Arch Linux rolling; x86_64) kitty",
			clientSB:    "windows",
			wantSandbox: "seccomp",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color",
			clientSB:    "windows_elevated",
			wantSandbox: "seccomp",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color",
			clientSB:    "seccomp",
			wantSandbox: "seccomp",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color",
			clientSB:    "landlock",
			wantSandbox: "seccomp",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color",
			clientSB:    "linux_bubblewrap",
			wantSandbox: "seccomp",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color",
			clientSB:    "docker",
			wantSandbox: "seccomp",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Mac OS 15.5; arm64) Apple_Terminal/455",
			clientSB:    "bwrap",
			wantSandbox: "seatbelt",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Mac OS 15.5; arm64) Apple_Terminal/455",
			clientSB:    "bad",
			wantSandbox: "seatbelt",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Mac OS 15.5; arm64) Apple_Terminal/455",
			clientSB:    "external",
			wantSandbox: "external",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) powershell",
			clientSB:    "windows_restricted_token",
			wantSandbox: "windows_sandbox",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) powershell",
			clientSB:    "windows_elevated",
			wantSandbox: "windows_elevated",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) powershell",
			clientSB:    "windows_mxc",
			wantSandbox: "windows_mxc",
		},
		{
			ua:          "codex_cli_rs/0.179.0 (Mac OS 15.4.1; arm64) iTerm.app/3.5.11",
			clientSB:    "none",
			wantSandbox: "none",
		},
	}

	for _, tc := range cases {
		cred := credentials{
			AccessToken:    "at-test",
			InstallationID: "550e8400-e29b-41d4-a716-446655440000",
			UserAgent:      tc.ua,
		}
		raw := []byte(`{"model":"gpt-6-sol","input":"hi"}`)
		if tc.clientSB != "" {
			raw = []byte(`{"model":"gpt-6-sol","input":"hi","client_metadata":{"x-codex-turn-metadata":"{\"sandbox\":\"` + tc.clientSB + `\"}"}}`)
		}
		h, body, err := p.buildResponsesPayload(cred, 1, 1, raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.ua, err)
		}
		headerTM := gjson.Parse(h["x-codex-turn-metadata"])
		bodyTM := gjson.Parse(gjson.GetBytes(body, "client_metadata.x-codex-turn-metadata").Str)
		if headerTM.Get("sandbox").Str != tc.wantSandbox || bodyTM.Get("sandbox").Str != tc.wantSandbox {
			t.Fatalf("ua=%q clientSB=%q: header sandbox=%q body sandbox=%q, want %q",
				tc.ua, tc.clientSB, headerTM.Get("sandbox").Str, bodyTM.Get("sandbox").Str, tc.wantSandbox)
		}
	}
}

func TestInboundCodexHeadersMsgInputAndContextWindowMonotonicity(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc1 := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	acc2 := credentials{AccessToken: "at-2", ChatGPTAccountID: "acct-2", InstallationID: "22222222-2222-4222-8222-222222222222"}

	// Late-2026 UUIDv7 thread & msg_input IDs:
	rawThr := "019ab740-0288-7333-8444-555566667777"
	rawMsgInput := "msg_input_019ab740-02ec-7555-8666-777788889999"
	inbound := map[string]string{
		"session-id":                             "memory_consolidation:" + rawThr,
		"thread-id":                              rawThr,
		"x-codex-window-id":                      rawThr + ":2",
		"x-codex-turn-state":                     "http-sticky-ts-99",
		"x-openai-internal-codex-responses-lite": "true",
		"traceparent":                            "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"tracestate":                             "vendor=ok",
	}
	reqBody := []byte(`{"model":"gpt-6-sol","input":[{"id":"` + rawMsgInput + `","type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"stateless"}]}]}`)

	h1, b1, err := p.buildResponsesPayloadWithHeaders(acc1, 10, 5, inbound, reqBody)
	if err != nil {
		t.Fatal(err)
	}
	// Cross-account failover (`forceSalted == true`) isolates valid UUIDv7s onto acc2:
	h2, b2, err := p.buildPayloadWithForceSalted(acc2, 20, 5, "", inbound, reqBody, true, false, true)
	if err != nil {
		t.Fatal(err)
	}

	if h1["thread-id"] != rawThr || h1["session-id"] != "memory_consolidation:"+rawThr {
		t.Fatalf("same-account canonical UUIDv7 thread/session must be preserved: h1=%v", h1)
	}
	if h1["thread-id"] == h2["thread-id"] || h1["session-id"] == h2["session-id"] {
		t.Fatalf("failover thread-id/session-id not isolated across accounts: h1=%v h2=%v", h1, h2)
	}
	if h1["x-codex-turn-state"] != "http-sticky-ts-99" ||
		h1["x-openai-internal-codex-responses-lite"] != "true" ||
		h1["x-openai-memgen-request"] != "true" ||
		h1["traceparent"] != "" ||
		h1["tracestate"] != "" {
		t.Fatalf("inbound HTTP Codex headers mismatch (traceparent/tracestate must be dropped): %v", h1)
	}

	g1 := gjson.ParseBytes(b1)
	g2 := gjson.ParseBytes(b2)
	id0Acc1 := g1.Get("input.0.id").Str
	id0Acc2 := g2.Get("input.0.id").Str
	id1Acc1 := g1.Get("input.1.id").Str
	if id0Acc1 != rawMsgInput || !strings.HasPrefix(id0Acc2, "msg_input_019ab740-02ec-7") || id0Acc1 == id0Acc2 {
		t.Fatalf("msg_input_<uuidv7> preservation / failover salting mismatch: raw=%q acc1=%q acc2=%q", rawMsgInput, id0Acc1, id0Acc2)
	}
	if !strings.HasPrefix(id1Acc1, "msg_input_") {
		t.Fatalf("stateless user message did not receive msg_input_<uuidv7>: %q", id1Acc1)
	}

	// Verify context_window_id timestamp >= thread_id timestamp even for late-2026 UUIDv7 threads!
	tm1 := gjson.Parse(h1["x-codex-turn-metadata"])
	thrBytes, _, ok1 := parseUUIDBytes(h1["thread-id"])
	ctxBytes, _, ok2 := parseUUIDBytes(tm1.Get("context_window_id").Str)
	if !ok1 || !ok2 || extractUUIDv7TimestampMs(ctxBytes) < extractUUIDv7TimestampMs(thrBytes) {
		t.Fatalf("context_window_id timestamp (%d) < thread_id timestamp (%d)",
			extractUUIDv7TimestampMs(ctxBytes), extractUUIDv7TimestampMs(thrBytes))
	}
}

func TestSyntheticUserContextMarkersAnd0175Headers(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{
		AccessToken:      "at-test",
		ChatGPTAccountID: "acct-test",
		InstallationID:   "550e8400-e29b-41d4-a716-446655440077",
	}
	step1 := []byte(`{"model":"gpt-6-sol","client_metadata":{"x-codex-turn-metadata":"{\"codex_version\":\"0.172.0\"}"},"input":[{"role":"user","content":"<environment_context>cwd</environment_context>"},{"role":"user","content":"check tests"}]}`)
	step2 := []byte(`{"model":"gpt-6-sol","input":[{"role":"user","content":"<environment_context>cwd</environment_context>"},{"role":"user","content":"check tests"},{"type":"function_call","call_id":"c1","name":"sh","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"ok"},{"role":"user","content":"<time_reminder>2026-12-10</time_reminder>"},{"role":"user","content":"<system-reminder>keep short</system-reminder>"}]}`)
	turn2 := []byte(`{"model":"gpt-6-sol","input":[{"role":"user","content":"<environment_context>cwd</environment_context>"},{"role":"user","content":"check tests"},{"type":"function_call","call_id":"c1","name":"sh","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"ok"},{"role":"user","content":"now commit"}]}`)

	h1, b1, err := p.buildResponsesPayload(cred, 1, 1, step1)
	if err != nil {
		t.Fatal(err)
	}
	h2, b2, err := p.buildResponsesPayload(cred, 1, 1, step2)
	if err != nil {
		t.Fatal(err)
	}
	h3, b3, err := p.buildResponsesPayload(cred, 1, 1, turn2)
	if err != nil {
		t.Fatal(err)
	}

	if h1["x-codex-installation-id"] != cred.InstallationID || h1["version"] != "0.179.0" {
		t.Fatalf("unexpected 0.179.0 headers: %v", h1)
	}
	if h1["thread-id"] != h2["thread-id"] || h1["thread-id"] != h3["thread-id"] {
		t.Fatalf("thread-id drifted across turns: %q / %q / %q", h1["thread-id"], h2["thread-id"], h3["thread-id"])
	}
	t1 := gjson.GetBytes(b1, "client_metadata.turn_id").Str
	t2 := gjson.GetBytes(b2, "client_metadata.turn_id").Str
	t3 := gjson.GetBytes(b3, "client_metadata.turn_id").Str
	if t1 == "" || t1 != t2 {
		t.Fatalf("synthetic <time_reminder>/<system-reminder> broke same-turn turn_id: step1=%q step2=%q", t1, t2)
	}
	if t3 == t1 {
		t.Fatalf("real user turn 2 must advance turn_id: turn1=%q turn2=%q", t1, t3)
	}
	tm1 := gjson.Parse(gjson.GetBytes(b1, "client_metadata.x-codex-turn-metadata").Str)
	if tm1.Get("codex_version").Exists() {
		t.Fatalf("MCP-only codex_version must not be emitted on /responses: %s", tm1.Raw)
	}
	if tm1.Get("workspace_kind").Str != "projectless" {
		t.Fatalf("expected workspace_kind=projectless on root user turn: %s", tm1.Raw)
	}
}
