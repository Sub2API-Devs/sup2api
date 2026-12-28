package wiredisguise

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
)

func TestTextFormatStrictPreservationAlwaysOn(t *testing.T) {
	nowMs := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	guardianSchema := `{"type":"object","properties":{"outcome":{"type":"string","enum":["allow","deny"]},"risk_level":{"type":"string"},"rationale":{"type":"string"}},"required":["outcome"],"additionalProperties":false}`
	cases := []struct {
		name       string
		bodyField  string
		wantStrict bool
	}{
		{
			name:       "guardian text.format strict false",
			bodyField:  `"text":{"verbosity":"low","format":{"type":"json_schema","name":"codex_output_schema","strict":false,"schema":` + guardianSchema + `}}`,
			wantStrict: false,
		},
		{
			name:       "text.format explicit strict true",
			bodyField:  `"text":{"format":{"type":"json_schema","strict":true,"schema":` + guardianSchema + `}}`,
			wantStrict: true,
		},
		{
			name:       "text.format omitted strict defaults false",
			bodyField:  `"text":{"format":{"type":"json_schema","schema":` + guardianSchema + `}}`,
			wantStrict: false,
		},
		{
			name:       "text.format non-bool strict defaults false",
			bodyField:  `"text":{"format":{"type":"json_schema","strict":"false","schema":` + guardianSchema + `}}`,
			wantStrict: false,
		},
		{
			name:       "chat response_format nested json_schema strict false",
			bodyField:  `"response_format":{"type":"json_schema","json_schema":{"name":"guardian","strict":false,"schema":` + guardianSchema + `}}`,
			wantStrict: false,
		},
		{
			name:       "chat response_format outer strict false fallback",
			bodyField:  `"response_format":{"type":"json_schema","strict":false,"json_schema":{"name":"guardian","schema":` + guardianSchema + `}}`,
			wantStrict: false,
		},
	}

	for _, disableRectify := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s/rectifyDisabled=%v", tc.name, disableRectify), func(t *testing.T) {
				req := []byte(`{"model":"gpt-6.3-astra","input":"review",` + tc.bodyField + `}`)
				env, err := InspectInbound(req, nil, InspectOptions{ApiKeyID: 1, EmulateClient: true, NowMs: nowMs})
				if err != nil {
					t.Fatalf("InspectInbound: %v", err)
				}
				ids := DeriveBaseIdentity(10, 1, "11111111-1111-4111-8111-111111111111", "seatbelt", true, env, nowMs)
				sh, err := ShapeRequest(req, env, ids, agent, ShapeOptions{
					Auth:                     auth,
					EncryptedRectifyDisabled: disableRectify,
					NowMs:                    nowMs,
				})
				if err != nil {
					t.Fatalf("ShapeRequest: %v", err)
				}
				g := gjson.ParseBytes(sh.Body)
				strictVal := g.Get("text.format.strict")
				if (strictVal.Type != gjson.True && strictVal.Type != gjson.False) || strictVal.Bool() != tc.wantStrict {
					t.Fatalf("text.format.strict = %s, want %v (full text=%s)", strictVal.Raw, tc.wantStrict, g.Get("text").Raw)
				}
				if g.Get("text.format.name").Str != "codex_output_schema" {
					t.Fatalf("text.format.name = %q, want codex_output_schema", g.Get("text.format.name").Str)
				}
				if g.Get("text.format.schema.required.#").Int() != 1 || g.Get("text.format.schema.required.0").Str != "outcome" {
					t.Fatalf("guardian required fields mutated: %s", g.Get("text.format.schema").Raw)
				}
			})
		}
	}
}

func TestWholePartEncryptedArrayStrippingAndPassthroughAlignment(t *testing.T) {
	nowMs := time.Date(2026, 12, 28, 10, 30, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	trustedFernet := "gAAAAABnTRUSTED_SUB_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	untrustedFernet := "gAAAAABnUNTRUST_SUB_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"

	req := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"input": [
			{
				"type": "agent_message",
				"id": "amsg_trusted_keep",
				"content": [
					{"type": "input_text", "text": "<subagent_notification>done A</subagent_notification>"},
					{"type": "encrypted_content", "encrypted_content": %q}
				],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "0196ed00-0000-7000-8000-000000000001",
					"content_item_kinds": ["multi_agent.inter_agent_message", "unknown"],
					"content_item_metadata": [{"provenance":{"type":"harness","hook":false}}, {"provenance":{"type":"harness","hook":false}}]
				}
			},
			{
				"type": "agent_message",
				"id": "amsg_untrusted_strip_part",
				"content": [
					{"type": "input_text", "text": "<subagent_notification>done B</subagent_notification>"},
					{"type": "encrypted_content", "encrypted_content": %q}
				],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "0196ed00-0000-7000-8000-000000000001",
					"content_item_kinds": ["multi_agent.inter_agent_message", "unknown"],
					"content_item_metadata": [{"provenance":{"type":"harness","hook":false}}, {"provenance":{"type":"user"}}]
				}
			},
			{
				"type": "agent_message",
				"id": "amsg_drop_empty_untrusted",
				"content": [
					{"type": "encrypted_content", "encrypted_content": %q}
				]
			},
			{
				"type": "agent_message",
				"id": "amsg_drop_malformed_skeleton",
				"content": [
					{"type": "encrypted_content"}
				]
			},
			{
				"type": "message",
				"id": "msg_asst_drop_empty",
				"role": "assistant",
				"content": [
					{"type": "encrypted_content", "encrypted_content": %q}
				]
			},
			{
				"type": "message",
				"id": "msg_asst_hybrid_keep",
				"role": "assistant",
				"content": [
					{"type": "output_text", "text": "Hybrid text survives", "encrypted_content": %q},
					{"type": "output_text", "text": "Null enc cleaned", "encrypted_content": null}
				]
			},
			{
				"type": "function_call",
				"id": "fc_01",
				"call_id": "call_ToolOut01",
				"name": "exec_command",
				"arguments": "{}"
			},
			{
				"type": "function_call_output",
				"call_id": "call_ToolOut01",
				"output": [
					{"type": "encrypted_content", "encrypted_content": %q}
				]
			},
			{
				"type": "mcp_tool_call_output",
				"call_id": "call_ToolOut02",
				"content_items": [
					{"type": "encrypted_content", "encrypted_content": %q}
				]
			},
			{
				"type": "computer_call_output",
				"id": "cco_stale_01",
				"call_id": "call_ToolOut03",
				"output": [
					{"type": "input_text", "text": "screen ok"},
					{"type": "encrypted_content", "encrypted_content": %q}
				]
			},
			{
				"type": "message",
				"role": "user",
				"content": [
					{"type": "input_text", "text": "Next user turn"},
					{"type": "encrypted_content", "encrypted_content": %q}
				]
			}
		]
	}`,
		trustedFernet, untrustedFernet, untrustedFernet, untrustedFernet,
		untrustedFernet, untrustedFernet, untrustedFernet, untrustedFernet, untrustedFernet,
	))

	env, err := InspectInbound(req, nil, InspectOptions{ApiKeyID: 7, EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatalf("InspectInbound: %v", err)
	}
	ids := DeriveBaseIdentity(15, 7, "11111111-1111-4111-8111-111111111111", "seatbelt", true, env, nowMs)
	ids.ReasoningCacheChecked = true
	ids.ReasoningIDsByEncHash = map[string]string{
		codexprim.ShortSHA256Hex(trustedFernet, 16): "",
	}

	sh, err := ShapeRequest(req, env, ids, agent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatalf("ShapeRequest: %v", err)
	}
	bodyStr := string(sh.Body)
	for _, forbidden := range []string{
		untrustedFernet,
		`{"type":"encrypted_content"}`,
		"amsg_untrusted_strip_part",
		"amsg_drop_empty_untrusted",
		"amsg_drop_malformed_skeleton",
		"msg_asst_drop_empty",
		"msg_asst_hybrid_keep",
		"cco_stale_01",
	} {
		if strings.Contains(bodyStr, forbidden) {
			t.Fatalf("shaped body retained forbidden skeleton/token %q:\n%s", forbidden, bodyStr)
		}
	}

	g := gjson.ParseBytes(sh.Body)
	items := g.Get("input").Array()
	// Note: auto-RLite or developer items: no top-level tools/instructions were passed, so items correspond directly to surviving input elements (11 - 3 dropped = 8 items).
	if len(items) != 8 {
		t.Fatalf("len(input) = %d, want 8:\n%s", len(items), g.Get("input").Raw)
	}

	// [0] trusted agent_message kept intact with amsg_trusted_keep and 2 parts + 2 kinds + 2 metadata.
	if items[0].Get("id").Str != "amsg_trusted_keep" ||
		items[0].Get("content.#").Int() != 2 ||
		items[0].Get("content.1.encrypted_content").Str != trustedFernet ||
		items[0].Get("internal_chat_message_metadata_passthrough.content_item_kinds.#").Int() != 2 ||
		items[0].Get("internal_chat_message_metadata_passthrough.content_item_metadata.#").Int() != 2 {
		t.Fatalf("trusted agent_message mutated unexpectedly: %s", items[0].Raw)
	}

	// [1] untrusted agent_message had content[1] whole-part stripped, id deleted, and passthrough sliced to len 1!
	if items[1].Get("id").Exists() ||
		items[1].Get("content.#").Int() != 1 ||
		items[1].Get("content.0.text").Str != "<subagent_notification>done B</subagent_notification>" ||
		items[1].Get("internal_chat_message_metadata_passthrough.content_item_kinds.#").Int() != 1 ||
		items[1].Get("internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "multi_agent.inter_agent_message" ||
		items[1].Get("internal_chat_message_metadata_passthrough.content_item_metadata.#").Int() != 1 ||
		items[1].Get("internal_chat_message_metadata_passthrough.content_item_metadata.0.provenance.type").Str != "harness" {
		t.Fatalf("partially stripped agent_message mismatch: %s", items[1].Raw)
	}

	// [2] hybrid assistant message kept both text parts, deleted encrypted_content keys and outer id.
	if items[2].Get("id").Exists() ||
		items[2].Get("content.#").Int() != 2 ||
		items[2].Get("content.0.encrypted_content").Exists() ||
		items[2].Get("content.1.encrypted_content").Exists() ||
		items[2].Get("content.0.text").Str != "Hybrid text survives" {
		t.Fatalf("hybrid assistant message mismatch: %s", items[2].Raw)
	}

	// [4] emptied function_call_output falls back to output: "" while keeping call_id!
	if items[4].Get("type").Str != "function_call_output" ||
		items[4].Get("call_id").Str != "call_ToolOut01" ||
		items[4].Get("output").Type != gjson.String ||
		items[4].Get("output").Str != "" {
		t.Fatalf("emptied function_call_output mismatch: %s", items[4].Raw)
	}

	// [5] emptied mcp_tool_call_output sets content_items: [] and output: "" while keeping call_id!
	if items[5].Get("type").Str != "mcp_tool_call_output" ||
		items[5].Get("call_id").Str != "call_ToolOut02" ||
		!items[5].Get("content_items").IsArray() ||
		items[5].Get("content_items.#").Int() != 0 ||
		items[5].Get("output").Type != gjson.String ||
		items[5].Get("output").Str != "" {
		t.Fatalf("emptied mcp_tool_call_output mismatch: %s", items[5].Raw)
	}

	// [6] computer_call_output stripped untrusted part, kept remaining text part, deleted stale id.
	if items[6].Get("type").Str != "computer_call_output" ||
		items[6].Get("id").Exists() ||
		items[6].Get("output.#").Int() != 1 ||
		items[6].Get("output.0.text").Str != "screen ok" {
		t.Fatalf("computer_call_output partial strip mismatch: %s", items[6].Raw)
	}

	// [7] user message stripped untrusted encrypted part and generated passthrough arrays of length 1!
	if items[7].Get("content.#").Int() != 1 ||
		items[7].Get("internal_chat_message_metadata_passthrough.content_item_kinds.#").Int() != 1 ||
		items[7].Get("internal_chat_message_metadata_passthrough.content_item_metadata.#").Int() != 1 {
		t.Fatalf("user message passthrough length mismatch after part removal: %s", items[7].Raw)
	}
}

func TestEncryptedRectifyDisabledPreservesAllValidFernetCiphertexts(t *testing.T) {
	nowMs := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	rsFernet := "gAAAAABnDISABLED_RS1_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	rsCachedFernet := "gAAAAABnDISABLED_RS2_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	cmpFernet := "gAAAAABnDISABLED_CMP_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	subFernet := "gAAAAABnDISABLED_SUB_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	outFernet := "gAAAAABnDISABLED_OUT_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	argFernet := "gAAAAABnDISABLED_ARG_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	rsClientID := "rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4"
	rsCachedID := "rs_0b11223344556677016b29c38d9b30dc9376f5406d1f4caff5"

	req := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"input": [
			{"type": "reasoning", "id": %q, "encrypted_content": %q, "summary": []},
			{"type": "reasoning", "id": "rs_stale_override_me", "encrypted_content": %q, "summary": []},
			{"type": "compaction", "id": "cmp_keep_1", "encrypted_content": %q},
			{
				"type": "agent_message",
				"id": "amsg_keep_1",
				"content": [
					{"type": "input_text", "text": "subagent msg"},
					{"type": "encrypted_content", "encrypted_content": %q},
					{"type": "encrypted_content"}
				]
			},
			{
				"type": "function_call",
				"id": "fc_keep_1",
				"call_id": "call_Keep01",
				"name": "exec_command",
				"arguments": %q,
				"encrypted_function_args": ["secret"]
			},
			{
				"type": "function_call_output",
				"call_id": "call_Keep01",
				"output": [
					{"type": "encrypted_content", "encrypted_content": %q}
				]
			},
			{"type": "message", "role": "user", "content": "continue"}
		]
	}`,
		rsClientID, rsFernet,
		rsCachedFernet,
		cmpFernet,
		subFernet,
		fmt.Sprintf(`{"secret":%q,"cmd":"echo ok"}`, argFernet),
		outFernet,
	))

	for _, forceSalted := range []bool{false, true} {
		t.Run(fmt.Sprintf("forceSalted=%v", forceSalted), func(t *testing.T) {
			env, err := InspectInbound(req, nil, InspectOptions{ApiKeyID: 4, EmulateClient: true, NowMs: nowMs})
			if err != nil {
				t.Fatalf("InspectInbound: %v", err)
			}
			ids := DeriveIdentityWithOptions(20, 4, "11111111-1111-4111-8111-111111111111", "seatbelt", true, env, nowMs, forceSalted, nil)
			ids.ReasoningCacheChecked = true
			ids.ReasoningIDsByEncHash = map[string]string{
				codexprim.ShortSHA256Hex(rsCachedFernet, 16): rsCachedID,
			}

			sh, err := ShapeRequest(req, env, ids, agent, ShapeOptions{
				Auth:                     auth,
				EncryptedRectifyDisabled: true,
				NowMs:                    nowMs,
			})
			if err != nil {
				t.Fatalf("ShapeRequest: %v", err)
			}
			outStr := string(sh.Body)
			for _, mustKeep := range []string{rsFernet, rsCachedFernet, cmpFernet, subFernet, outFernet, argFernet} {
				if !strings.Contains(outStr, mustKeep) {
					t.Fatalf("EncryptedRectifyDisabled=true lost valid Fernet %q (forceSalted=%v):\n%s", mustKeep, forceSalted, outStr)
				}
			}
			if strings.Contains(outStr, `{"type":"encrypted_content"}`) {
				t.Fatalf("malformed empty skeleton must still be dropped when EncryptedRectifyDisabled=true:\n%s", outStr)
			}

			g := gjson.ParseBytes(sh.Body)
			if g.Get("input.#").Int() != 7 {
				t.Fatalf("expected all 7 items preserved when EncryptedRectifyDisabled=true, got %d:\n%s", g.Get("input.#").Int(), g.Get("input").Raw)
			}
			if !forceSalted {
				if g.Get("input.0.id").Str != rsClientID {
					t.Fatalf("same-account uncached valid rs_ ID should be preserved when rectify disabled, got %q", g.Get("input.0.id").Str)
				}
				if g.Get("input.2.id").Str != "cmp_keep_1" || g.Get("input.4.id").Str != "fc_keep_1" {
					t.Fatalf("same-account replay IDs lost when rectify disabled: %s", g.Get("input").Raw)
				}
			} else if g.Get("input.0.id").Exists() {
				t.Fatalf("forceSalted uncached rs_ ID should be stripped while keeping encrypted_content: %s", g.Get("input.0").Raw)
			}
			if g.Get("input.1.id").Str != rsCachedID {
				t.Fatalf("cached rs_ ID mismatch: got %q, want %q", g.Get("input.1.id").Str, rsCachedID)
			}
			if !slices.Equal([]string{g.Get("input.4.encrypted_function_args.0").Str}, []string{"secret"}) ||
				gjson.Get(g.Get("input.4.arguments").Str, "secret").Str != argFernet {
				t.Fatalf("encrypted_function_args/arguments mutated when rectify disabled: %s", g.Get("input.4").Raw)
			}
		})
	}
}
