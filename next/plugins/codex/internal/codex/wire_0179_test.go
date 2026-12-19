package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// findDuplicateJSONKey scans raw JSON tokens to assert that no object at any
// nesting depth contains duplicate member keys.
func findDuplicateJSONKey(t *testing.T, raw []byte) string {
	t.Helper()
	if !json.Valid(raw) {
		t.Fatalf("invalid JSON output: %s", raw)
	}
	type frame struct {
		keys    map[string]bool
		path    string
		wantKey bool
	}
	var stack []*frame
	curPath := ""
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return ""
		}
		if err != nil {
			t.Fatalf("decode JSON token: %v", err)
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if key, ok := tok.(string); ok && top != nil && top.wantKey {
			if top.keys[key] {
				return strings.TrimPrefix(top.path+"."+key, ".")
			}
			top.keys[key] = true
			top.wantKey = false
			curPath = top.path + "." + key
			continue
		}
		switch tok {
		case json.Delim('{'):
			stack = append(stack, &frame{keys: map[string]bool{}, path: curPath, wantKey: true})
			continue
		case json.Delim('['):
			stack = append(stack, nil)
			continue
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
		}
		if len(stack) > 0 && stack[len(stack)-1] != nil {
			stack[len(stack)-1].wantKey = true
			curPath = stack[len(stack)-1].path
		}
	}
}

func assertNoDuplicateKeys(t *testing.T, label string, raw []byte) {
	t.Helper()
	if dup := findDuplicateJSONKey(t, raw); dup != "" {
		t.Fatalf("%s emitted duplicate JSON key at %q: %s", label, dup, raw)
	}
}

func TestWire0179FullOfficialCodexTUIRequestAndCaseAPassthrough(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{
		AccessToken:      "at-acct-1",
		ChatGPTAccountID: "acct-1",
		InstallationID:   "44444444-4444-4444-8444-444444444444",
	}

	const (
		thrID     = "019ab740-0000-7111-8222-333344445555"
		histTurn1 = "019ab740-0100-7111-8222-333344445555"
		curTurn2  = "019ab740-0500-7111-8222-333344445555"
		msgIn1    = "msg_input_019ab740-0101-7111-8222-333344445555"
		fcoID1    = "fco_019ab740-0150-7111-8222-333344445555"
		msgIn2    = "msg_input_019ab740-0501-7111-8222-333344445555"
		baseInstr = "You are Codex, a coding agent based on GPT-5."
	)
	baseMsgID := "msg_" + threadContentUUIDv5(thrID, []byte(baseInstr))

	inbound := map[string]string{
		"user-agent":                             "codex-tui/0.177.3 (Linux; x86_64) kitty",
		"originator":                             "custom-client",
		"session-id":                             thrID,
		"thread-id":                              thrID,
		"x-codex-window-id":                      thrID + ":1",
		"x-codex-installation-id":                "99999999-9999-4999-8999-999999999999",
		"x-openai-internal-codex-responses-lite": "true",
		"traceparent":                            "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"tracestate":                             "vendor=trace",
	}

	reqBody := []byte(`{
		"model": "gpt-6-sol",
		"stream": true,
		"reasoning": {"effort": "medium", "summary": "auto", "context": "all_turns"},
		"prompt_cache_key": "` + thrID + `",
		"request_country": "US",
		"input": [
			{
				"id": "` + baseMsgID + `",
				"type": "message",
				"role": "developer",
				"content": [{"type": "input_text", "text": "` + baseInstr + `"}],
				"internal_chat_message_metadata_passthrough": {
					"content_item_kinds": ["model.base_instructions"],
					"content_item_metadata": [{"provenance": {"type": "harness", "hook": false}}]
				}
			},
			{
				"id": "` + msgIn1 + `",
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "inspect repo"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "` + histTurn1 + `",
					"create_time": 1764011100.257,
					"content_item_kinds": ["user.text"],
					"content_item_metadata": [{"provenance": {"type": "user"}}]
				}
			},
			{
				"id": "fc_srv_01",
				"type": "function_call",
				"call_id": "call_1",
				"name": "shell",
				"arguments": "{}"
			},
			{
				"id": "` + fcoID1 + `",
				"type": "function_call_output",
				"call_id": "call_1",
				"output": "clean",
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "` + histTurn1 + `",
					"create_time": 1764011100.336
				}
			},
			{
				"id": "` + msgIn2 + `",
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "ship it"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "` + curTurn2 + `",
					"create_time": 1764011101.281,
					"content_item_kinds": ["user.text"],
					"content_item_metadata": [{"provenance": {"type": "user"}}]
				}
			}
		],
		"client_metadata": {
			"x-codex-installation-id": "99999999-9999-4999-8999-999999999999",
			"originator": "custom-client",
			"session_id": "` + thrID + `",
			"thread_id": "` + thrID + `",
			"turn_id": "` + curTurn2 + `",
			"root_turn_id": "` + curTurn2 + `",
			"x-codex-window-id": "` + thrID + `:1",
			"traceparent": "00-1111",
			"tracestate": "ts=1",
			"ws_request_header_traceparent": "00-2222",
			"ws_request_header_tracestate": "ts=2",
			"ws_request_header_oai_client_session": "sess-secret",
			"x-codex-turn-metadata": "{\"installation_id\":\"99999999-9999-4999-8999-999999999999\",\"session_id\":\"` + thrID + `\",\"thread_id\":\"` + thrID + `\",\"turn_id\":\"` + curTurn2 + `\",\"root_turn_id\":\"` + curTurn2 + `\",\"window_id\":\"` + thrID + `:1\",\"window_number\":1,\"request_kind\":\"turn\",\"codex_version\":\"0.177.3\",\"workspaces\":{\"/Users/alice/secret\":{}},\"tool_namespaces_info\":{\"functions\":{\"tools\":{}}},\"sampling_request_id\":\"sr_0180\",\"predecessor_response_ids\":[\"resp_1\"]}"
		}
	}`)

	hdrs, out, err := p.buildResponsesPayloadForClient(cred, 10, 5, ProtocolResponses, inbound, reqBody, true)
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "official TUI 0.179.0 request", out)

	// Mandatory client identity fields replaced; valid canonical UUIDv7s preserved verbatim on same account.
	if hdrs["x-codex-installation-id"] != cred.InstallationID ||
		hdrs["user-agent"] != UserAgent ||
		hdrs["originator"] != Originator ||
		hdrs["version"] != "0.179.0" ||
		hdrs["thread-id"] != thrID ||
		hdrs["session-id"] != thrID ||
		hdrs["x-codex-window-id"] != thrID+":1" {
		t.Fatalf("unexpected headers: %v", hdrs)
	}

	g := gjson.ParseBytes(out)
	cm := g.Get("client_metadata")
	if cm.Get("x-codex-installation-id").Str != cred.InstallationID ||
		cm.Get("originator").Str != Originator ||
		cm.Get("thread_id").Str != thrID ||
		cm.Get("session_id").Str != thrID ||
		cm.Get("turn_id").Str != curTurn2 ||
		cm.Get("root_turn_id").Str != curTurn2 {
		t.Fatalf("client_metadata mismatch: %s", cm.Raw)
	}
	for _, stripped := range []string{
		"traceparent", "tracestate",
		"ws_request_header_traceparent", "ws_request_header_tracestate",
		"ws_request_header_oai_client_session",
	} {
		if cm.Get(stripped).Exists() {
			t.Fatalf("client_metadata leaked %s: %s", stripped, cm.Raw)
		}
	}

	bodyTM := gjson.Parse(cm.Get("x-codex-turn-metadata").Str)
	hdrTM := gjson.Parse(hdrs["x-codex-turn-metadata"])
	assertNoDuplicateKeys(t, "body turn_metadata", []byte(bodyTM.Raw))
	assertNoDuplicateKeys(t, "header turn_metadata", []byte(hdrTM.Raw))
	for _, forbidden := range []string{"workspaces", "codex_version", "sampling_request_id", "predecessor_response_ids"} {
		if bodyTM.Get(forbidden).Exists() || hdrTM.Get(forbidden).Exists() {
			t.Fatalf("turn_metadata leaked forbidden field %q: body=%s hdr=%s", forbidden, bodyTM.Raw, hdrTM.Raw)
		}
	}
	// tool_namespaces_info kept in Body TM on responsesLite==true, stripped from Header TM.
	if !bodyTM.Get("tool_namespaces_info").IsObject() || hdrTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("tool_namespaces_info body/header split broken: body=%s hdr=%s", bodyTM.Raw, hdrTM.Raw)
	}

	// request_country "US" preserved as the final top-level field.
	topKeys := topLevelKeys(t, out)
	if topKeys[len(topKeys)-1] != "request_country" || g.Get("request_country").Str != "US" {
		t.Fatalf("request_country position/value wrong: keys=%v val=%s", topKeys, g.Get("request_country").Raw)
	}

	// Case A: historical turn_id on input[1] and input[3] MUST stay histTurn1 (never overwritten with curTurn2!),
	// and server function_call input[2] MUST NOT gain a passthrough key.
	if g.Get("input.0.id").Str != baseMsgID ||
		g.Get("input.1.id").Str != msgIn1 ||
		g.Get("input.3.id").Str != fcoID1 ||
		g.Get("input.4.id").Str != msgIn2 {
		t.Fatalf("canonical item IDs altered on same account: %s", g.Get("input").Raw)
	}
	if g.Get("input.1.internal_chat_message_metadata_passthrough.turn_id").Str != histTurn1 ||
		g.Get("input.3.internal_chat_message_metadata_passthrough.turn_id").Str != histTurn1 ||
		g.Get("input.4.internal_chat_message_metadata_passthrough.turn_id").Str != curTurn2 {
		t.Fatalf("historical passthrough.turn_id overwritten: in1=%q in3=%q in4=%q",
			g.Get("input.1.internal_chat_message_metadata_passthrough.turn_id").Str,
			g.Get("input.3.internal_chat_message_metadata_passthrough.turn_id").Str,
			g.Get("input.4.internal_chat_message_metadata_passthrough.turn_id").Str)
	}
	if g.Get("input.2.internal_chat_message_metadata_passthrough").Exists() {
		t.Fatalf("server function_call must not receive passthrough: %s", g.Get("input.2").Raw)
	}
}

func TestWire0179RelayNonStandardAndChatNonRLitePassthrough(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{
		AccessToken:      "at-acct-1",
		ChatGPTAccountID: "acct-1",
		InstallationID:   "55555555-5555-4555-8555-555555555555",
	}

	// 1. Bare /v1/chat/completions converted request with non-RLite model `gpt-5.5`,
	//    base instructions ("You are Codex..."), developer instructions, `<environment_context>`,
	//    multi-part user message (text + image), server replay items, and all 5 tool output types.
	chatNonRLite := []byte(`{
		"model": "gpt-5.5",
		"instructions": "Follow repository style strictly.",
		"prompt_cache_key": "chatcmpl-non-uuid-key",
		"request_country": "usa-invalid",
		"input": [
			{
				"id": "msg_fake_dev",
				"type": "message",
				"role": "system",
				"content": "You are Codex, an assistant."
			},
			{
				"id": "msg_01XYZ",
				"type": "message",
				"role": "user",
				"content": [
					{"type": "input_text", "text": "<environment_context>\n<cwd>/app</cwd>\n</environment_context>"},
					{"type": "input_text", "text": "Look at this screenshot"},
					{"type": "input_image", "image_url": "https://example.com/a.png"}
				]
			},
			{
				"id": "rs_fake",
				"type": "reasoning",
				"summary": [{"type": "summary_text", "text": "thinking"}]
			},
			{
				"id": "msg_asst_1",
				"type": "message",
				"role": "assistant",
				"content": [{"type": "output_text", "text": "Running tools"}]
			},
			{
				"id": "ws_01",
				"type": "web_search_call",
				"status": "completed"
			},
			{
				"id": "fc_01",
				"type": "function_call",
				"call_id": "c_fn",
				"name": "fn1",
				"arguments": "{}"
			},
			{
				"id": "item_fake_fco",
				"type": "function_call_output",
				"call_id": "c_fn",
				"output": "out1"
			},
			{
				"type": "custom_tool_call_output",
				"call_id": "c_ct",
				"output": "out2"
			},
			{
				"type": "mcp_tool_call_output",
				"call_id": "c_mcp",
				"output": "out3"
			},
			{
				"type": "local_shell_call_output",
				"call_id": "c_sh",
				"output": "out4"
			},
			{
				"type": "tool_search_output",
				"call_id": "c_ts",
				"output": "out5"
			},
			{
				"id": "msg_existing_rlite",
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "Follow up with stale RLite metadata"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "non-uuid-turn",
					"create_time": 1800000000.5,
					"content_item_kinds": ["user.text"],
					"content_item_metadata": [{"provenance": {"type": "user"}}]
				}
			}
		],
		"client_metadata": {
			"thread_id": "chatcmpl-123",
			"x-codex-turn-metadata": "{\"tool_namespaces_info\":{\"functions\":{\"tools\":{}}}}"
		}
	}`)

	hdrs, out1, err := p.buildResponsesPayloadForClient(cred, 10, 5, ProtocolChat, nil, chatNonRLite, true)
	if err != nil {
		t.Fatal(err)
	}
	_, out2, err := p.buildResponsesPayloadForClient(cred, 10, 5, ProtocolChat, nil, chatNonRLite, true)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out1, out2) {
		t.Fatalf("non-deterministic output across identical runs:\n1=%s\n2=%s", out1, out2)
	}
	assertNoDuplicateKeys(t, "chat non-RLite gpt-5.5", out1)

	if hdrs["x-openai-internal-codex-responses-lite"] != "" {
		t.Fatalf("gpt-5.5 must not enable responses-lite: %v", hdrs)
	}
	if _, ok := canonicalUUIDv7(hdrs["thread-id"]); !ok {
		t.Fatalf("non-standard thread_id chatcmpl-123 was not mapped to canonical UUIDv7: %q", hdrs["thread-id"])
	}

	g := gjson.ParseBytes(out1)
	if g.Get("request_country").Exists() {
		t.Fatalf("invalid request_country must be omitted: %s", g.Get("request_country").Raw)
	}
	if _, ok := canonicalUUIDv7(g.Get("prompt_cache_key").Str); !ok {
		t.Fatalf("non-UUID prompt_cache_key must be mapped to UUIDv7: %q", g.Get("prompt_cache_key").Str)
	}
	// tool_namespaces_info MUST be stripped from Body TM as well when !responsesLite!
	bodyTM := gjson.Parse(g.Get("client_metadata.x-codex-turn-metadata").Str)
	if bodyTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("tool_namespaces_info must not exist when !responsesLite: %s", bodyTM.Raw)
	}

	// input[0] is promoted top-level `instructions` -> ordinary developer message (`generic.developer_instructions`, NO content_item_metadata on !RLite).
	pt0 := g.Get("input.0.internal_chat_message_metadata_passthrough")
	if pt0.Get("turn_id").Str == "" || pt0.Get("create_time").Type != gjson.Number ||
		pt0.Get("content_item_kinds").Raw != `["generic.developer_instructions"]` ||
		pt0.Get("content_item_metadata").Exists() {
		t.Fatalf("input[0] promoted developer passthrough wrong on !RLite: %s", pt0.Raw)
	}

	// input[1] is "You are Codex..." base instructions -> ONLY content_item_kinds: ["model.base_instructions"], NO turn_id, NO create_time, NO content_item_metadata!
	pt1 := g.Get("input.1.internal_chat_message_metadata_passthrough")
	if pt1.Get("turn_id").Exists() || pt1.Get("create_time").Exists() ||
		pt1.Get("content_item_kinds").Raw != `["model.base_instructions"]` ||
		pt1.Get("content_item_metadata").Exists() {
		t.Fatalf("input[1] base instructions passthrough wrong: %s", pt1.Raw)
	}

	// input[2] is 3-part user message -> kinds ["environments.environment_context","user.text","user.image"], NO content_item_metadata on !RLite.
	pt2 := g.Get("input.2.internal_chat_message_metadata_passthrough")
	if pt2.Get("turn_id").Str == "" || pt2.Get("create_time").Type != gjson.Number ||
		pt2.Get("content_item_kinds").Raw != `["environments.environment_context","user.text","user.image"]` ||
		pt2.Get("content_item_metadata").Exists() {
		t.Fatalf("input[2] user message passthrough wrong on !RLite: %s", pt2.Raw)
	}

	// input[3..6] are server replay items (reasoning, assistant, web_search_call, function_call): NONE may have passthrough!
	for _, srvIdx := range []string{"3", "4", "5", "6"} {
		if g.Get("input." + srvIdx + ".internal_chat_message_metadata_passthrough").Exists() {
			t.Fatalf("server replay item input[%s] must not have passthrough: %s", srvIdx, g.Get("input."+srvIdx).Raw)
		}
	}

	// input[7..11] are the 5 tool output types: ONLY {"turn_id", "create_time"}, NO content_item_kinds or content_item_metadata!
	wantPrefixes := []string{"fco_", "ctco_", "mtco_", "lsco_", "tso_"}
	for off, pfx := range wantPrefixes {
		path := "input." + itoa(7+off)
		id := g.Get(path + ".id").Str
		if !strings.HasPrefix(id, pfx) {
			t.Fatalf("%s.id = %q, want prefix %s", path, id, pfx)
		}
		if _, ok := canonicalUUIDv7(strings.TrimPrefix(id, pfx)); !ok {
			t.Fatalf("%s.id = %q does not carry canonical UUIDv7", path, id)
		}
		pt := g.Get(path + ".internal_chat_message_metadata_passthrough")
		if pt.Get("turn_id").Str == "" || pt.Get("create_time").Type != gjson.Number ||
			pt.Get("content_item_kinds").Exists() || pt.Get("content_item_metadata").Exists() {
			t.Fatalf("%s tool output passthrough must only have turn_id & create_time: %s", path, pt.Raw)
		}
	}

	// input[12] Case A on !responsesLite: strips `content_item_metadata` and salts non-UUID `turn_id` into UUIDv7!
	pt12 := g.Get("input.12.internal_chat_message_metadata_passthrough")
	if pt12.Get("content_item_metadata").Exists() {
		t.Fatalf("Case A must strip content_item_metadata when !responsesLite: %s", pt12.Raw)
	}
	if _, ok := canonicalUUIDv7(pt12.Get("turn_id").Str); !ok {
		t.Fatalf("Case A non-UUID turn_id not mapped to UUIDv7: %s", pt12.Raw)
	}

	// 2. Verify explicit `"request_country": null` is preserved at the end, whereas missing `request_country` is omitted.
	_, outNullRC, err := p.buildResponsesPayload(cred, 10, 5, []byte(`{"model":"gpt-6-sol","input":"hi","request_country":null}`))
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "explicit null request_country", outNullRC)
	if rc := gjson.GetBytes(outNullRC, "request_country"); !rc.Exists() || rc.Type != gjson.Null {
		t.Fatalf("explicit request_country:null must be preserved, got %v in %s", rc, outNullRC)
	}
	_, outOmittedRC, err := p.buildResponsesPayload(cred, 10, 5, []byte(`{"model":"gpt-6-sol","input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(outOmittedRC, "request_country").Exists() {
		t.Fatalf("default request_country must be omitted: %s", outOmittedRC)
	}

	// Verify RLite user message DOES synthesize content_item_metadata 1:1 with content_item_kinds.
	gRLite := gjson.ParseBytes(outOmittedRC)
	ptRLite := gRLite.Get("input.0.internal_chat_message_metadata_passthrough")
	if ptRLite.Get("content_item_kinds").Raw != `["user.text"]` ||
		ptRLite.Get("content_item_metadata").Raw != `[{"provenance":{"type":"user"}}]` {
		t.Fatalf("RLite user passthrough mismatch: %s", ptRLite.Raw)
	}
}

func TestWire0179TelemetrySettingAndCompactionMetadata(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}

	reqWithAnalyticsTrue := []byte(`{
		"model": "gpt-6-sol",
		"input": "hello",
		"client_metadata": {
			"x-codex-turn-metadata": "{\"analytics_enabled\":true,\"request_kind\":\"turn\"}"
		}
	}`)

	// Default (`{}` without telemetry_enabled): analytics_enabled stays true.
	if err := p.Configure(context.Background(), pluginsdk.Config{JSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	hOn, _, err := p.buildResponsesPayload(cred, 1, 1, reqWithAnalyticsTrue)
	if err != nil {
		t.Fatal(err)
	}
	if !gjson.Get(hOn["x-codex-turn-metadata"], "analytics_enabled").Bool() {
		t.Fatalf("default telemetry_enabled must emit analytics_enabled:true, got %s", hOn["x-codex-turn-metadata"])
	}

	// Explicit `telemetry_enabled: false`: forces analytics_enabled: false even if client sent true!
	if err := p.Configure(context.Background(), pluginsdk.Config{JSON: []byte(`{"telemetry_enabled":false}`)}); err != nil {
		t.Fatal(err)
	}
	hOff, bOff, err := p.buildResponsesPayload(cred, 1, 1, reqWithAnalyticsTrue)
	if err != nil {
		t.Fatal(err)
	}
	hdrAnalytics := gjson.Get(hOff["x-codex-turn-metadata"], "analytics_enabled")
	bodyAnalytics := gjson.Get(gjson.GetBytes(bOff, "client_metadata.x-codex-turn-metadata").Str, "analytics_enabled")
	if !hdrAnalytics.Exists() || hdrAnalytics.Bool() || !bodyAnalytics.Exists() || bodyAnalytics.Bool() {
		t.Fatalf("telemetry_enabled:false must force analytics_enabled:false, hdr=%s body=%s",
			hOff["x-codex-turn-metadata"], gjson.GetBytes(bOff, "client_metadata.x-codex-turn-metadata").Str)
	}

	// Compaction request omits synthesized model/reasoning_effort in x-codex-turn-metadata.
	compactReq := []byte(`{
		"model": "gpt-6-sol",
		"input": [{"type": "compaction_trigger"}],
		"client_metadata": {
			"x-codex-turn-metadata": "{\"request_kind\":\"compaction\"}"
		}
	}`)
	hCmp, bCmp, err := p.buildResponsesPayload(cred, 1, 1, compactReq)
	if err != nil {
		t.Fatal(err)
	}
	cmpTM := gjson.Parse(hCmp["x-codex-turn-metadata"])
	if cmpTM.Get("model").Exists() || cmpTM.Get("reasoning_effort").Exists() {
		t.Fatalf("compaction turn_metadata must not synthesize model/reasoning_effort: %s", cmpTM.Raw)
	}
	if gjson.GetBytes(bCmp, "input.0.internal_chat_message_metadata_passthrough").Exists() {
		t.Fatalf("compaction_trigger must not receive passthrough: %s", bCmp)
	}
}

func TestTelemetryHooksLifecycleAndInjection(t *testing.T) {
	const restoredFernet = "gAAAAABn9x0y1z2a3b4c5d6e7f8g9h0i1j2k3l4m5n6o7p8q9r0s1t2u3v4w5x6y7z8A9B0C1D2E3F4G=="
	const (
		wsRestoredThread = "019ab750-0001-7000-8000-111111111111"
		wsRestoredTurn   = "019ab750-0009-7000-8000-222222222222"
		overrideSession  = "019ab750-0099-7000-8000-333333333333"
		overrideRootTurn = "019ab750-0088-7000-8000-444444444444"
	)

	var (
		configuredCount atomic.Int32
		broadcastTopic  atomic.Value
		afterModel      atomic.Value
		shutdownCalled  atomic.Bool
		auxKinds        []AuxRequestKind
	)

	hooks := &TelemetryHooks{
		OnConfigure: func(_ context.Context, s Settings) {
			if s.telemetryEnabled() {
				configuredCount.Add(1)
			}
		},
		OnBroadcast: func(_ context.Context, topic string, payload []byte, sourceNodeID string) error {
			broadcastTopic.Store(topic + ":" + sourceNodeID + ":" + string(payload))
			return nil
		},
		OnShutdown: func(_ context.Context) error {
			shutdownCalled.Store(true)
			return nil
		},
		BeforeUpstream: func(_ context.Context, in UpstreamHookInput) (UpstreamPrePlan, error) {
			if in.WebSocket && in.PreviousResponseID == "resp_prev_99" && !in.HasActiveUserMessage {
				return UpstreamPrePlan{
					Restored: &TurnLineage{
						ThreadID:   wsRestoredThread,
						SessionID:  wsRestoredThread,
						TurnID:     wsRestoredTurn,
						RootTurnID: wsRestoredTurn,
					},
				}, nil
			}
			return UpstreamPrePlan{ForceSalted: in.RawThreadID == "019ab740-0000-7111-8222-333344445555"}, nil
		},
		DecorateUpstream: func(_ context.Context, in UpstreamHookInput, lin TurnLineage) UpstreamDecoration {
			var ov *TurnLineage
			if !in.WebSocket {
				ov = &TurnLineage{
					SessionID:       overrideSession,
					HeaderSessionID: overrideSession,
					PromptCacheKey:  overrideSession,
					RootTurnID:      overrideRootTurn,
				}
			}
			return UpstreamDecoration{
				OverrideLineage: ov,
				CookieHeader:    "__Secure-next-auth.session-token=tok1; cf_clearance=cf1",
				ObsCtxHeader:    `{"account_id":7,"thread_id":"` + lin.ThreadID + `"}`,
				WSObsCtxMeta:    `{"ws":true,"account_id":7}`,
				ReplayTurnState: "replayed-ts-42",
				BackfillReasoning: func(_ gjson.Result, _ int) string {
					return restoredFernet
				},
			}
		},
		AfterUpstream: func(_ context.Context, _ UpstreamHookInput, final FinalUpstreamSummary) {
			afterModel.Store(final.Model + ":" + final.TurnState)
		},
		DecorateAux: func(_ context.Context, in AuxRequestContext) AuxRequestDecoration {
			auxKinds = append(auxKinds, in.Kind)
			return AuxRequestDecoration{
				CookieHeader: "oai-did=" + in.Identity.InstallationID,
				ObsCtxHeader: `{"aux":"` + string(in.Kind) + `"}`,
			}
		},
	}

	// 1. HTTP BuildUpstream + WS previous_response_id continuation without user message + Quota + TestRequest:
	p := newTestPlugin(DefaultEndpoints)
	p.SetTelemetryHooks(hooks)
	h := startPlugin(t, p)
	h.Configure(map[string]any{"telemetry_enabled": true}, nil)
	if configuredCount.Load() == 0 {
		t.Fatal("OnConfigure hook was not invoked")
	}

	acc := account(TypeOAuth, `{"access_token":"at-hook","chatgpt_account_id":"acct-hook","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e"}`)
	httpExec := &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 9},
		Account: acc,
		Body: []byte(`{
			"model": "gpt-6-sol",
			"input": [
				{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello"}]},
				{"type": "reasoning", "summary": [], "encrypted_content": "EqgfAnthropicInvalidSignature"}
			],
			"client_metadata": {"thread_id": "019ab740-0000-7111-8222-333344445555"}
		}`),
	}
	upHTTP, err := p.BuildUpstream(context.Background(), httpExec)
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "hooked HTTP BuildUpstream", upHTTP.GetBody())
	if upHTTP.GetHeaders()["thread-id"] == "019ab740-0000-7111-8222-333344445555" {
		t.Fatalf("BeforeUpstream ForceSalted did not salt thread-id: %v", upHTTP.GetHeaders())
	}
	if upHTTP.GetHeaders()["session-id"] != overrideSession ||
		upHTTP.GetHeaders()["x-codex-turn-state"] != "replayed-ts-42" ||
		upHTTP.GetHeaders()[CookieHeader] != "__Secure-next-auth.session-token=tok1; cf_clearance=cf1" ||
		!strings.Contains(upHTTP.GetHeaders()[ObsCtxHeader], `"account_id":7`) {
		t.Fatalf("DecorateUpstream headers not applied: %v", upHTTP.GetHeaders())
	}
	for _, retired := range []string{"x-sub2api-codex-pool-size", "x-sub2api-codex-wham-ua"} {
		if _, has := upHTTP.GetHeaders()[retired]; has {
			t.Fatalf("retired helper header %s must not be emitted: %v", retired, upHTTP.GetHeaders())
		}
	}
	gHTTP := gjson.ParseBytes(upHTTP.GetBody())
	if gHTTP.Get("prompt_cache_key").Str != overrideSession ||
		gHTTP.Get("client_metadata.root_turn_id").Str != overrideRootTurn ||
		gHTTP.Get("input.1.encrypted_content").Str != restoredFernet {
		t.Fatalf("DecorateUpstream body overrides / BackfillReasoning failed: %s", upHTTP.GetBody())
	}
	if afterModel.Load() != "gpt-6-sol:replayed-ts-42" {
		t.Fatalf("AfterUpstream summary = %v", afterModel.Load())
	}

	// 2. WebSocket tool-output continuation with `previous_response_id` and NO `user` message:
	wsExec := &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-sol", ApiKeyId: 9},
		Account: acc,
		Body: []byte(`{
			"type": "response.create",
			"model": "gpt-6-sol",
			"previous_response_id": "resp_prev_99",
			"input": [{"type": "function_call_output", "call_id": "call_99", "output": "ok"}]
		}`),
	}
	upWS, err := p.BuildUpstream(context.Background(), wsExec)
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "hooked WS continuation", upWS.GetBody())
	gWS := gjson.ParseBytes(upWS.GetBody())
	if upWS.GetHeaders()["thread-id"] != wsRestoredThread ||
		gWS.Get("client_metadata.thread_id").Str != wsRestoredThread ||
		gWS.Get("client_metadata.turn_id").Str != wsRestoredTurn ||
		gWS.Get("client_metadata."+WSObsCtxMetadataKey).Str != `{"ws":true,"account_id":7}` ||
		gWS.Get("input.0.internal_chat_message_metadata_passthrough.turn_id").Str != wsRestoredTurn {
		t.Fatalf("WS previous_response_id lineage restoration / __sub2api_obs_ctx failed: hdr=%v body=%s", upWS.GetHeaders(), upWS.GetBody())
	}

	// 3. Aux hooks on BuildTestRequest & BuildQuotaRequest:
	testResp, err := p.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{Account: acc})
	if err != nil {
		t.Fatal(err)
	}
	if testResp.GetHeaders()[CookieHeader] == "" || testResp.GetHeaders()[ObsCtxHeader] != `{"aux":"test"}` {
		t.Fatalf("BuildTestRequest missing aux Cookie/ObsCtx headers: %v", testResp.GetHeaders())
	}
	quotaResp, err := p.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: acc})
	if err != nil {
		t.Fatal(err)
	}
	if quotaResp.GetHeaders()[CookieHeader] == "" || quotaResp.GetHeaders()[ObsCtxHeader] != `{"aux":"quota"}` {
		t.Fatalf("BuildQuotaRequest missing aux Cookie/ObsCtx headers: %v", quotaResp.GetHeaders())
	}

	// 4. Aux hook on resetcredits sendBackend + Background == false verification:
	e := newResetEnv(t)
	e.p.SetTelemetryHooks(hooks)
	e.backend = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"available_count":0,"credits":[]}`)
	}
	e.host.accounts[resetDeviceID] = resetAccountRow(resetDeviceID, TypeDevice, `{"access_token":"`+resetToken+`","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e"}`)
	if r := e.h.Do("POST", "/reset-credits/list", nil, map[string]int64{"account_id": resetDeviceID}); r.GetStatus() != 200 {
		t.Fatalf("reset-credits/list = %d %s", r.GetStatus(), r.GetBody())
	}
	reqs := e.client.requests()
	lastResetReq := reqs[len(reqs)-1]
	if lastResetReq.background {
		t.Fatal("sendBackend must keep Background: false for audit logging")
	}
	if lastResetReq.headers[CookieHeader] == "" || lastResetReq.headers[ObsCtxHeader] != `{"aux":"reset_list"}` {
		t.Fatalf("sendBackend missing aux Cookie/ObsCtx headers: %v", lastResetReq.headers)
	}
	if !slices.Equal(auxKinds, []AuxRequestKind{AuxRequestTest, AuxRequestQuota, AuxRequestResetList}) {
		t.Fatalf("auxKinds = %v", auxKinds)
	}

	// 5. BroadcastHandler & Shutdown hooks:
	if _, err := p.OnBroadcast(context.Background(), &pluginv1.OnBroadcastRequest{
		Topic:        "cookie.up",
		Payload:      []byte(`{"id":7}`),
		SourceNodeId: "node-a",
	}); err != nil {
		t.Fatal(err)
	}
	if broadcastTopic.Load() != `cookie.up:node-a:{"id":7}` {
		t.Fatalf("OnBroadcast = %v", broadcastTopic.Load())
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !shutdownCalled.Load() {
		t.Fatal("OnShutdown hook was not invoked")
	}
}

func TestWire0179SanitizationSubagentFutureTimestampAndTurnHistory(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{
		AccessToken:      "at-acct-1",
		ChatGPTAccountID: "acct-1",
		InstallationID:   "550e8400-e29b-41d4-a716-446655440000",
	}

	nowMs := p.currentTime().UnixMilli() // testNow = 1_800_000_000_000
	farFutureMs := nowMs + 30*60_000
	var futureBytes [16]byte
	putUUIDv7TimestampMs(&futureBytes, farFutureMs)
	futureBytes[6] = (futureBytes[6] & 0x0f) | 0x70
	futureBytes[8] = (futureBytes[8] & 0x3f) | 0x80
	farFutureUUID := formatUUIDBytes(futureBytes)

	// 1. Unknown top-level keys, invalid reasoning/text/include/stream_options/parallel_tool_calls/tools,
	//    future UUIDv7 & future turn_started_at_unix_ms, Case A passthrough 4-key whitelist + bad create_time repair,
	//    and collab_spawn subagent enrichment.
	rawSubagent := []byte(`{
		"model": "gpt-6-sol",
		"custom_sdk_private_key": {"leak": true},
		"metadata": {"sdk": "third-party"},
		"top_p": 0.9,
		"max_output_tokens": 4096,
		"tools": "not-an-array",
		"parallel_tool_calls": "yes",
		"reasoning": {
			"effort": "super_ultra",
			"summary": "invalid_summary_mode",
			"extra_reasoning_key": true
		},
		"text": {
			"verbosity": "extreme",
			"extra_text_key": 1
		},
		"include": ["invalid.item", 99, "reasoning.encrypted_content", "message.encrypted_content"],
		"stream_options": {"reasoning_summary_delivery": "auto", "include_usage": true},
		"input": [
			{
				"id": "msg_input_019ab740-0101-7111-8222-333344445555",
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "hello subagent"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "019ab740-0100-7111-8222-333344445555",
					"create_time": -12.5,
					"content_item_kinds": ["user.text"],
					"content_item_metadata": [{"provenance": {"type": "user"}}],
					"rogue_passthrough_key": "must_drop"
				}
			}
		],
		"client_metadata": {
			"thread_id": "` + farFutureUUID + `",
			"x-openai-subagent": "collab_spawn",
			"x-codex-turn-metadata": "{\"request_kind\":\"bogus_kind\",\"sandbox_mode\":\"bogus_mode\",\"history_initialization\":\"bogus_init\",\"analytics_enabled\":\"not_bool\",\"agent_name\":\"/root/worker\",\"subagent_kind\":\"bogus_subagent_kind\",\"turn_started_at_unix_ms\":1800099999999,\"forked_from_ordinal_exclusive\":5,\"guardian_recorded_items\":true,\"history_ingest_requested\":true,\"subagent_source\":\"must_strip_0180\"}"
		}
	}`)

	hdrSub, outSub, err := p.buildResponsesPayload(cred, 1, 1, rawSubagent)
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "0.179.0 sanitized subagent request", outSub)
	gSub := gjson.ParseBytes(outSub)

	for _, dropped := range []string{"custom_sdk_private_key", "metadata", "top_p", "max_output_tokens", "tools", "stream_options"} {
		if gSub.Get(dropped).Exists() {
			t.Fatalf("expected invalid/unknown top-level key %q dropped, got %s", dropped, outSub)
		}
	}
	// gpt-6-sol has DefaultVerbosity=="low": invalid verbosity "extreme" + unknown subkey are stripped and replaced by clean {"verbosity":"low"}.
	if gSub.Get("text").Raw != `{"verbosity":"low"}` {
		t.Fatalf("expected gpt-6-sol invalid text rewritten to clean default verbosity low, got %s", gSub.Get("text").Raw)
	}
	// A model without verbosity support (gpt-4.1) omits empty sanitized `text` completely.
	_, outNoDefVerb, err := p.buildResponsesPayload(cred, 1, 1, []byte(`{"model":"gpt-4.1","input":"hi","text":{"verbosity":"extreme","extra_text_key":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(outNoDefVerb, "text").Exists() {
		t.Fatalf("expected empty sanitized text omitted on gpt-4.1, got %s", gjson.GetBytes(outNoDefVerb, "text").Raw)
	}
	if ptc := gSub.Get("parallel_tool_calls"); ptc.Type != gjson.False {
		t.Fatalf("non-bool parallel_tool_calls must rewrite to false, got %s", ptc.Raw)
	}
	if gSub.Get("reasoning").Raw != `{"effort":"medium","summary":"auto"}` {
		t.Fatalf("reasoning sanitization mismatch: %s", gSub.Get("reasoning").Raw)
	}
	if gSub.Get("include").Raw != `["reasoning.encrypted_content","message.encrypted_content"]` {
		t.Fatalf("include sanitization mismatch: %s", gSub.Get("include").Raw)
	}

	// Non-root subagent without explicit prefixed session-id header keeps bare UUID session-id header!
	if strings.Contains(hdrSub["session-id"], ":") {
		t.Fatalf("non-root subagent session-id header must remain bare UUID, got %q", hdrSub["session-id"])
	}
	outThrBytes, ver, ok := parseUUIDBytes(hdrSub["thread-id"])
	if !ok || ver != 7 || extractUUIDv7TimestampMs(outThrBytes) > nowMs+maxFutureUUIDv7SkewMs {
		t.Fatalf("future thread_id was not bounded: %q", hdrSub["thread-id"])
	}

	// Case A passthrough: rogue key stripped and negative create_time repaired to positive float seconds.
	pt0 := gSub.Get("input.0.internal_chat_message_metadata_passthrough")
	if pt0.Get("rogue_passthrough_key").Exists() || pt0.Get("create_time").Float() <= 0 {
		t.Fatalf("Case A passthrough sanitization failed: %s", pt0.Raw)
	}

	tmSub := gjson.Parse(gSub.Get("client_metadata.x-codex-turn-metadata").Str)
	if tmSub.Get("request_kind").Str != "turn" ||
		tmSub.Get("sandbox_mode").Str != "workspace-write" ||
		tmSub.Get("history_initialization").Str != "new" ||
		!tmSub.Get("analytics_enabled").Bool() ||
		tmSub.Get("agent_name").Str != "/root/worker" ||
		tmSub.Get("subagent_kind").Str != "thread_spawn" ||
		tmSub.Get("forked_from_ordinal_exclusive").Int() != 5 ||
		!tmSub.Get("guardian_recorded_items").Bool() ||
		!tmSub.Get("history_ingest_requested").Bool() ||
		tmSub.Get("subagent_source").Exists() ||
		tmSub.Get("turn_started_at_unix_ms").Int() > nowMs+maxFutureUUIDv7SkewMs {
		t.Fatalf("subagent turn_metadata validation/enrichment failed: %s", tmSub.Raw)
	}

	// 2. stream_options with sequential_cutoff, non-object reasoning, valid text.verbosity,
	//    root user turn invalid workspace_kind -> projectless & stray subagent_kind removal.
	rawRoot := []byte(`{
		"model": "gpt-6.3-astra",
		"input": "root turn",
		"reasoning": 123,
		"text": {"verbosity": "low", "rogue_text": true},
		"stream_options": {"reasoning_summary_delivery": "sequential_cutoff", "include_usage": true},
		"client_metadata": {
			"x-openai-subagent": "bogus_subagent_header",
			"x-codex-turn-metadata": "{\"workspace_kind\":\"bogus_ws\",\"agent_name\":\"not_a_root_path\",\"subagent_kind\":\"thread_spawn\",\"turn_started_at_unix_ms\":1799999999123.75}"
		}
	}`)
	hdrRoot, outRoot, err := p.buildResponsesPayload(cred, 1, 1, rawRoot)
	if err != nil {
		t.Fatal(err)
	}
	gRoot := gjson.ParseBytes(outRoot)
	if hdrRoot["x-openai-subagent"] != "" {
		t.Fatalf("invalid x-openai-subagent must be stripped, got %q", hdrRoot["x-openai-subagent"])
	}
	if gRoot.Get("reasoning").Raw != `{"effort":"low","summary":"auto","context":"all_turns"}` {
		t.Fatalf("non-object reasoning rebuild on gpt-6.3-astra failed: %s", gRoot.Get("reasoning").Raw)
	}
	if gRoot.Get("text").Raw != `{"verbosity":"low"}` {
		t.Fatalf("text.verbosity sanitization failed: %s", gRoot.Get("text").Raw)
	}
	if gRoot.Get("stream_options").Raw != `{"reasoning_summary_delivery":"sequential_cutoff"}` {
		t.Fatalf("sequential_cutoff stream_options must be kept clean: %s", gRoot.Get("stream_options").Raw)
	}
	tmRoot := gjson.Parse(hdrRoot["x-codex-turn-metadata"])
	if tmRoot.Get("workspace_kind").Str != "projectless" ||
		tmRoot.Get("agent_name").Str != "/root" ||
		tmRoot.Get("subagent_kind").Exists() ||
		tmRoot.Get("turn_started_at_unix_ms").Raw != "1799999999123" {
		t.Fatalf("root turn_metadata sanitization failed: %s", tmRoot.Raw)
	}

	// 3. Guardian turn: thread_source="guardian_review", subagent_kind="guardian", agent_name="/root",
	//    and strips turn_trigger, top-level service_tier, x-codex-routing-hint, guardian_credits_requested.
	rawGuardian := []byte(`{
		"model": "gpt-6-sol",
		"service_tier": "fast",
		"input": "guardian check",
		"client_metadata": {
			"x-openai-subagent": "guardian",
			"x-codex-turn-metadata": "{\"turn_trigger\":\"user\"}"
		}
	}`)
	hdrGuard, outGuard, err := p.buildResponsesPayload(cred, 1, 1, rawGuardian)
	if err != nil {
		t.Fatal(err)
	}
	gGuard := gjson.ParseBytes(outGuard)
	if gGuard.Get("service_tier").Exists() || hdrGuard["x-codex-routing-hint"] != "" ||
		gGuard.Get("client_metadata.guardian_credits_requested").Exists() {
		t.Fatalf("guardian turn leaked service_tier / routing-hint / guardian_credits_requested: hdr=%v body=%s", hdrGuard, outGuard)
	}
	tmGuard := gjson.Parse(hdrGuard["x-codex-turn-metadata"])
	if tmGuard.Get("thread_source").Str != "guardian_review" ||
		tmGuard.Get("subagent_kind").Str != "guardian" ||
		tmGuard.Get("agent_name").Str != "/root" ||
		tmGuard.Get("turn_trigger").Exists() {
		t.Fatalf("guardian turn_metadata mismatch: %s", tmGuard.Raw)
	}

	// 4. Memory turn: sandbox_mode="read-only", thread_source="memory_consolidation",
	//    turn_trigger="memory_consolidation", omits agent_name & subagent_kind,
	//    and keeps bare UUID session-id header while prompt_cache_key carries memory_consolidation:<uuid>!
	rawMem := []byte(`{
		"model": "gpt-6-sol",
		"input": "consolidate memories",
		"client_metadata": {
			"x-openai-subagent": "memory_consolidation",
			"x-codex-turn-metadata": "{\"request_kind\":\"memory\",\"agent_name\":\"/root\",\"subagent_kind\":\"memory_consolidation\"}"
		}
	}`)
	hdrMem, outMem, err := p.buildResponsesPayload(cred, 1, 1, rawMem)
	if err != nil {
		t.Fatal(err)
	}
	gMem := gjson.ParseBytes(outMem)
	if strings.Contains(hdrMem["session-id"], ":") ||
		!strings.HasPrefix(gMem.Get("prompt_cache_key").Str, "memory_consolidation:") {
		t.Fatalf("memory session-id header (%q) vs prompt_cache_key (%q) mismatch", hdrMem["session-id"], gMem.Get("prompt_cache_key").Str)
	}
	tmMem := gjson.Parse(hdrMem["x-codex-turn-metadata"])
	if tmMem.Get("sandbox_mode").Str != "read-only" ||
		tmMem.Get("thread_source").Str != "memory_consolidation" ||
		tmMem.Get("turn_trigger").Str != "memory_consolidation" ||
		tmMem.Get("agent_name").Exists() ||
		tmMem.Get("subagent_kind").Exists() {
		t.Fatalf("memory turn_metadata mismatch: %s", tmMem.Raw)
	}

	// 5. WebSocket first frame (`ws && previous_response_id == ""`) strips forged x-codex-turn-state
	//    and strips unknown top-level WS keys while keeping `type` & `generate`.
	wsFirstFrame := []byte(`{
		"type": "response.create",
		"model": "gpt-6-sol",
		"generate": true,
		"rogue_ws_field": "drop_me",
		"input": "ws hello",
		"client_metadata": {
			"x-codex-turn-state": "forged-first-frame-ts"
		}
	}`)
	wsHdrs, wsOut, err := p.buildPayloadWithForceSalted(
		cred, 1, 1, ProtocolResponses,
		map[string]string{"x-codex-turn-state": "forged-header-ts"},
		wsFirstFrame, true, true, false,
	)
	if err != nil {
		t.Fatal(err)
	}
	gWSFirst := gjson.ParseBytes(wsOut)
	if wsHdrs["x-codex-turn-state"] != "" || gWSFirst.Get("client_metadata.x-codex-turn-state").Exists() {
		t.Fatalf("WS first frame failed to strip forged x-codex-turn-state: hdr=%v body=%s", wsHdrs, wsOut)
	}
	if gWSFirst.Get("rogue_ws_field").Exists() || gWSFirst.Get("type").Str != "response.create" || !gWSFirst.Get("generate").Bool() {
		t.Fatalf("WS top-level field filtering broken: %s", wsOut)
	}

	// 6. TurnHistory (`TurnEpochs`) priority in `planInputTurnIDs` + `LogicalThreadID` preservation in `TelemetryHooks`.
	const (
		epochTurn0 = "019ab740-0010-7111-8222-333344445555"
		epochTurn1 = "019ab740-0020-7111-8222-333344445555"
		activeTurn = "019ab740-0030-7111-8222-333344445555"
		logicalThr = "019ab740-9999-7111-8222-333344445555"
	)
	var observedFinalLogical atomic.Value
	pHook := newTestPlugin(DefaultEndpoints)
	pHook.SetTelemetryHooks(&TelemetryHooks{
		BeforeUpstream: func(_ context.Context, _ UpstreamHookInput) (UpstreamPrePlan, error) {
			return UpstreamPrePlan{
				Restored: &TurnLineage{
					LogicalThreadID: logicalThr,
				},
			}, nil
		},
		DecorateUpstream: func(_ context.Context, _ UpstreamHookInput, lin TurnLineage) UpstreamDecoration {
			if lin.LogicalThreadID != logicalThr {
				t.Errorf("DecorateUpstream lost restored LogicalThreadID: got %q, want %q", lin.LogicalThreadID, logicalThr)
			}
			return UpstreamDecoration{
				OverrideLineage: &TurnLineage{
					TurnID:      activeTurn,
					RootTurnID:  epochTurn0,
					TurnHistory: []string{epochTurn0, epochTurn1, activeTurn},
				},
			}
		},
		AfterUpstream: func(_ context.Context, _ UpstreamHookInput, final FinalUpstreamSummary) {
			observedFinalLogical.Store(final.Lineage.LogicalThreadID)
		},
	})
	acc := account(TypeOAuth, `{"access_token":"at-th","chatgpt_account_id":"acct-th","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e"}`)
	multiTurnExec := &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: ProtocolChat, Model: "gpt-6-sol", Stream: true, ApiKeyId: 1},
		Account: acc,
		Body: []byte(`{
			"model": "gpt-6-sol",
			"instructions": "Follow rules.",
			"input": [
				{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "turn zero"}]},
				{"type": "message", "role": "assistant", "id": "msg_a0", "content": [{"type": "output_text", "text": "reply zero"}]},
				{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "turn one"}]},
				{"type": "message", "role": "assistant", "id": "msg_a1", "content": [{"type": "output_text", "text": "reply one"}]},
				{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "turn two"}]}
			]
		}`),
	}
	upMT, err := pHook.BuildUpstream(context.Background(), multiTurnExec)
	if err != nil {
		t.Fatal(err)
	}
	gMT := gjson.ParseBytes(upMT.GetBody())
	// input.0 is promoted instructions -> gets Turn 0 (`epochTurn0`)
	// input.1 is user turn 0 -> `epochTurn0`
	// input.3 is user turn 1 -> `epochTurn1`
	// input.5 is user turn 2 (current) -> `activeTurn`
	if gMT.Get("input.0.internal_chat_message_metadata_passthrough.turn_id").Str != epochTurn0 ||
		gMT.Get("input.1.internal_chat_message_metadata_passthrough.turn_id").Str != epochTurn0 ||
		gMT.Get("input.3.internal_chat_message_metadata_passthrough.turn_id").Str != epochTurn1 ||
		gMT.Get("input.5.internal_chat_message_metadata_passthrough.turn_id").Str != activeTurn {
		t.Fatalf("planInputTurnIDs failed to apply TurnHistory epochs: %s", gMT.Get("input").Raw)
	}
	if observedFinalLogical.Load() != logicalThr {
		t.Fatalf("AfterUpstream LogicalThreadID = %v, want %q", observedFinalLogical.Load(), logicalThr)
	}

	// Subagent omitting `thread-id` while sending `session-id == x-codex-parent-thread-id` must NEVER derive thread-id == parent-thread-id.
	parentUUID := "019ab740-0000-7000-8000-000000000900"
	subCred := credentials{AccessToken: "at-sub", ChatGPTAccountID: "acct-sub", InstallationID: "489dac31-1e60-4600-a1fa-60a6bfea118e"}
	subHdrs, _, err := p.buildPayloadWithForceSalted(
		subCred, 1, 1, ProtocolResponses,
		map[string]string{
			"session-id":               parentUUID,
			"x-codex-parent-thread-id": parentUUID,
			"x-codex-subagent":         "review",
		},
		[]byte(`{"model":"gpt-6-sol","input":"review diff"}`),
		false, true, false,
	)
	if err != nil {
		t.Fatal(err)
	}
	if subHdrs["thread-id"] == "" || strings.EqualFold(subHdrs["thread-id"], subHdrs["x-codex-parent-thread-id"]) {
		t.Fatalf("subagent without thread-id derived thread-id == parent-thread-id: thread=%q parent=%q",
			subHdrs["thread-id"], subHdrs["x-codex-parent-thread-id"])
	}
	if !strings.EqualFold(subHdrs["session-id"], subHdrs["x-codex-parent-thread-id"]) {
		t.Fatalf("subagent session-id should preserve parent session UUID: got %q, parent=%q",
			subHdrs["session-id"], subHdrs["x-codex-parent-thread-id"])
	}
}

func TestWire0179ModelProfilePersistentUltraRequestCountryAndDistroSandbox(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{
		AccessToken:      "at-acct-082",
		ChatGPTAccountID: "acct-082",
		InstallationID:   "66666666-6666-4666-8666-666666666666",
	}

	// 1. Raspberry Pi OS User-Agent -> explicit sandbox "seccomp", request_country "XX" -> JSON null,
	//    gpt-6.3-astra reasoning.effort "persistent" -> "disabled" with NO summary:"auto" and NO stream_options,
	//    and RLite model forces parallel_tool_calls:true -> false.
	credRpi := cred
	credRpi.UserAgent = "codex-tui/0.179.0 (Raspberry Pi OS 12.0.0; aarch64) xterm-256color (codex-tui; 0.179.0)"
	rpiBody := []byte(`{
		"model": "gpt-6.3-astra",
		"input": "check persistent effort",
		"parallel_tool_calls": true,
		"request_country": "xx",
		"reasoning": {"effort": "persistent"},
		"stream_options": {"include_usage": true}
	}`)
	hdrRpi, outRpi, err := p.buildResponsesPayloadForClient(credRpi, 1, 1, ProtocolResponses, nil, rpiBody, true)
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "0.8.2 rpi persistent request", outRpi)
	gRpi := gjson.ParseBytes(outRpi)
	tmRpi := gjson.Parse(hdrRpi["x-codex-turn-metadata"])
	if tmRpi.Get("sandbox").Str != "seccomp" {
		t.Fatalf("expected Raspberry Pi OS sandbox=seccomp, got %q (tm=%s)", tmRpi.Get("sandbox").Str, tmRpi.Raw)
	}
	if gRpi.Get("reasoning.effort").Str != "disabled" || gRpi.Get("reasoning.summary").Exists() {
		t.Fatalf("expected persistent->disabled without summary:auto on gpt-6.3-astra, got %s", gRpi.Get("reasoning").Raw)
	}
	if gRpi.Get("stream_options").Exists() {
		t.Fatalf("expected stream_options omitted when reasoning summary is empty, got %s", gRpi.Get("stream_options").Raw)
	}
	if ptc := gRpi.Get("parallel_tool_calls"); ptc.Type != gjson.False {
		t.Fatalf("expected RLite gpt-6.3-astra parallel_tool_calls forced to false, got %s", ptc.Raw)
	}
	if rc := gRpi.Get("request_country"); !rc.Exists() || rc.Type != gjson.Null {
		t.Fatalf("expected request_country 'xx' rewritten to JSON null, got exists=%v type=%v raw=%s", rc.Exists(), rc.Type, rc.Raw)
	}

	// 2. Effort aliases: ultra -> xhigh on gpt-6.3, ultra -> max on gpt-6-sol, max -> xhigh on gpt-5.5;
	//    lowercase request_country "us" -> "US"; non-RLite gpt-5.5 preserves parallel_tool_calls:true.
	cases := []struct {
		model      string
		inEffort   string
		wantEffort string
		wantPTC    bool
	}{
		{model: "gpt-6.3", inEffort: "ultra", wantEffort: "xhigh", wantPTC: false},
		{model: "gpt-6-sol", inEffort: "ultra", wantEffort: "max", wantPTC: false},
		{model: "gpt-5.5", inEffort: "max", wantEffort: "xhigh", wantPTC: true},
	}
	for _, tc := range cases {
		raw := []byte(`{
			"model": "` + tc.model + `",
			"input": "effort check",
			"parallel_tool_calls": true,
			"request_country": "us",
			"reasoning": {"effort": "` + tc.inEffort + `"}
		}`)
		_, out, err := p.buildResponsesPayload(cred, 1, 1, raw)
		if err != nil {
			t.Fatalf("%s(%s): %v", tc.model, tc.inEffort, err)
		}
		g := gjson.ParseBytes(out)
		if got := g.Get("reasoning.effort").Str; got != tc.wantEffort {
			t.Fatalf("%s effort(%s) = %q, want %q (reasoning=%s)", tc.model, tc.inEffort, got, tc.wantEffort, g.Get("reasoning").Raw)
		}
		if g.Get("reasoning.summary").Str != "auto" {
			t.Fatalf("%s effort(%s) missing summary=auto: %s", tc.model, tc.inEffort, g.Get("reasoning").Raw)
		}
		if gotPTC := g.Get("parallel_tool_calls").Bool(); gotPTC != tc.wantPTC {
			t.Fatalf("%s parallel_tool_calls = %v, want %v", tc.model, gotPTC, tc.wantPTC)
		}
		if g.Get("request_country").Str != "US" {
			t.Fatalf("%s request_country = %q, want US", tc.model, g.Get("request_country").Str)
		}
	}

	// 3. Memory turn unconditionally strips any incoming thread/window identity keys from turn_metadata.
	rawMemDirty := []byte(`{
		"model": "gpt-6-sol",
		"input": "consolidate",
		"client_metadata": {
			"x-openai-subagent": "memory_consolidation",
			"x-codex-turn-metadata": "{\"request_kind\":\"memory\",\"installation_id\":\"66666666-6666-4666-8666-666666666666\",\"session_id\":\"019ab740-0000-7111-8222-333344445555\",\"thread_id\":\"019ab740-0000-7111-8222-333344445555\",\"window_id\":\"019ab740-0000-7111-8222-333344445555:0\",\"window_number\":0,\"context_window_id\":1}"
		}
	}`)
	hdrMem, _, err := p.buildResponsesPayload(cred, 1, 1, rawMemDirty)
	if err != nil {
		t.Fatal(err)
	}
	tmMem := gjson.Parse(hdrMem["x-codex-turn-metadata"])
	for _, stripped := range []string{"installation_id", "session_id", "thread_id", "window_id", "window_number", "context_window_id"} {
		if tmMem.Get(stripped).Exists() {
			t.Fatalf("memory turn_metadata leaked %q: %s", stripped, tmMem.Raw)
		}
	}
}
