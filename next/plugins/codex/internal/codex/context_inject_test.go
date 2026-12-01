package codex

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestNonCodexClientInjectsIdentityAndEnvironmentContextWithStableCachePrefix(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc1 := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	acc2 := credentials{AccessToken: "at-2", ChatGPTAccountID: "acct-2", InstallationID: "22222222-2222-4222-8222-222222222222"}

	nonCodexHeaders := map[string]string{
		"user-agent": "claude-cli/2.1.0 (external, cli)",
	}

	turn1 := []byte(`{"model":"gpt-6-sol","prompt_cache_key":"conv-cache-1","instructions":"Reply in JSON.","input":[{"role":"system","content":"Schema v1"},{"role":"user","content":"first turn"}]}`)
	turn2 := []byte(`{"model":"gpt-6-sol","prompt_cache_key":"conv-cache-1","instructions":"Reply in JSON.","input":[{"role":"system","content":"Schema v1"},{"role":"user","content":"first turn"},{"role":"assistant","content":[{"type":"output_text","text":"{\"ok\":true}"}]},{"role":"user","content":"second turn"}]}`)

	_, b1, err := p.buildResponsesPayloadWithHeaders(acc1, 10, 5, nonCodexHeaders, turn1)
	if err != nil {
		t.Fatal(err)
	}
	_, b2, err := p.buildResponsesPayloadWithHeaders(acc1, 10, 5, nonCodexHeaders, turn2)
	if err != nil {
		t.Fatal(err)
	}
	_, bAcc2, err := p.buildResponsesPayloadWithHeaders(acc2, 20, 5, nonCodexHeaders, turn1)
	if err != nil {
		t.Fatal(err)
	}

	g1 := gjson.ParseBytes(b1)
	g2 := gjson.ParseBytes(b2)
	gAcc2 := gjson.ParseBytes(bAcc2)

	// Verify exact hierarchy:
	//   [0] developer: You are Codex (GPT-6)
	//   [1] developer: Reply in JSON. (promoted top-level instructions)
	//   [2] developer: Schema v1 (promoted system message)
	//   [3] user:      <environment_context> (placed after all leading developer messages!)
	//   [4] user:      first turn
	wantDate := testNow.UTC().Format("2006-01-02")
	wantEnv := "<environment_context>\n  <current_date>" + wantDate + "</current_date>\n  <timezone>UTC</timezone>\n</environment_context>"
	if g1.Get("input.#").Int() != 5 ||
		g1.Get("input.0.role").Str != "developer" || g1.Get("input.0.content.0.text").Str != codexIdentityGPT6 ||
		g1.Get("input.1.role").Str != "developer" || g1.Get("input.1.content.0.text").Str != "Reply in JSON." ||
		g1.Get("input.2.role").Str != "developer" || g1.Get("input.2.content").Str != "Schema v1" ||
		g1.Get("input.3.role").Str != "user" || g1.Get("input.3.content.0.text").Str != wantEnv ||
		g1.Get("input.4.role").Str != "user" || g1.Get("input.4.content").Str != "first turn" {
		t.Fatalf("unexpected injected input layout: %s", b1)
	}

	// Prefix IDs (input[0..3]) MUST stay byte-for-byte identical across Turn 1 and Turn 2 on acc1
	// so prompt_cache_key prefix caching is 100% preserved, while isolated on acc2!
	for i := range 4 {
		path := "input." + string(rune('0'+i))
		if g1.Get(path).Raw != g2.Get(path).Raw {
			t.Fatalf("turn1 vs turn2 prefix mismatch at %s:\nturn1=%s\nturn2=%s", path, g1.Get(path).Raw, g2.Get(path).Raw)
		}
		if g1.Get(path+".id").Str == gAcc2.Get(path+".id").Str {
			t.Fatalf("account 1 and account 2 shared %s.id = %q", path, g1.Get(path+".id").Str)
		}
	}

	// Model-specific lead sentence selection (GPT-5.5 vs Codex model).
	_, bGPT5, err := p.buildResponsesPayloadWithHeaders(acc1, 10, 5, nonCodexHeaders, []byte(`{"model":"gpt-5.5","input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(bGPT5, "input.0.content.0.text").Str; got != codexIdentityGPT5 {
		t.Fatalf("gpt-5.5 identity = %q, want %q", got, codexIdentityGPT5)
	}
	_, bCodexModel, err := p.buildResponsesPayloadWithHeaders(acc1, 10, 5, nonCodexHeaders, []byte(`{"model":"gpt-5.3-codex-spark","input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(bCodexModel, "input.0.content.0.text").Str; got != codexIdentityCodexCL {
		t.Fatalf("codex model identity = %q, want %q", got, codexIdentityCodexCL)
	}
}

func TestCodexClientsSkipSyntheticInjection(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	plainBody := []byte(`{"model":"gpt-6-sol","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)

	headerCases := []struct {
		name    string
		headers map[string]string
	}{
		{"cli user-agent", map[string]string{"user-agent": "codex_cli_rs/0.172.0 (Mac OS 15.4; arm64) Ghostty"}},
		{"tui user-agent", map[string]string{"user-agent": "codex-tui/0.172.0 (Ubuntu 24.04; x86_64) kitty"}},
		{"vscode user-agent", map[string]string{"user-agent": "codex_vscode/1.2.0 (Windows 10.0.26100; x86_64) vscode"}},
		{"desktop family user-agent", map[string]string{"user-agent": "Codex Desktop/1.0.0 (Mac OS 15.5; arm64)"}},
		{"overridden originator trailer", map[string]string{"user-agent": "cccc/0.172.0 (Ubuntu 24.04; x86_64) xterm (codex-tui; 0.172.0)"}},
		{"originator header", map[string]string{"originator": "codex_exec"}},
		{"turn-metadata header", map[string]string{"x-codex-turn-metadata": `{"turn_id":"019ab73f-f0f4-7111-8222-333344445555","request_kind":"turn"}`}},
		{"window-id header", map[string]string{"x-codex-window-id": "019ab73f-ef00-7abc-8def-0123456789ab:0"}},
	}

	for _, tc := range headerCases {
		_, body, err := p.buildResponsesPayloadWithHeaders(acc, 10, 5, tc.headers, plainBody)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		g := gjson.ParseBytes(body)
		if g.Get("input.#").Int() != 1 || g.Get("input.0.role").Str != "user" || g.Get("input.0.content.0.text").Str != "hello" {
			t.Fatalf("%s: Codex client request must not get synthetic injection, got: %s", tc.name, body)
		}
	}

	// Proxy-stripped Codex request that already carries official text blocks deduplicates per block.
	alreadyHasBoth := []byte(`{"model":"gpt-6-sol","input":[` +
		`{"type":"message","role":"developer","content":[{"type":"input_text","text":"You are Codex, custom instructions"}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context><cwd>/repo</cwd></environment_context>"}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}` +
		`]}`)
	_, bDedup, err := p.buildResponsesPayloadWithHeaders(acc, 10, 5, map[string]string{"user-agent": "python-httpx/0.28"}, alreadyHasBoth)
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(bDedup, "input.#").Int(); got != 3 {
		t.Fatalf("expected deduplication when both blocks already exist, got %d items: %s", got, bDedup)
	}
}

func TestInputItemIDSanitizationAndAccountSaltedHashing(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc1 := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	acc2 := credentials{AccessToken: "at-2", ChatGPTAccountID: "acct-2", InstallationID: "22222222-2222-4222-8222-222222222222"}

	// Simulate a request containing non-standard client IDs (`item_fake_ttft_*`, `chatcmpl-*`, numeric, wrong prefix)
	// alongside server replay items with both invalid (`item_fake_ttft_*`, unencrypted `rs_*`, overlong) and valid IDs.
	overlongMsgID := "msg_" + strings.Repeat("a", 65)
	req := []byte(`{
		"model": "gpt-6-sol",
		"client_metadata": {"session_id": "019ab73f-ef00-7abc-8def-0123456789ab"},
		"input": [
			{"id": "item_fake_ttft_dev001", "type": "message", "role": "system", "content": "sys"},
			{"id": "item_fake_ttft_dn96w503ga5c", "type": "message", "role": "user", "content": "hello"},
			{"id": "at_019ab73f-ef00-7abc-8def-0123456789ab", "type": "message", "role": "user", "content": "wrong prefix on user"},
			{"id": 12345, "type": "message", "role": "user", "content": "numeric id"},
			{"id": "item_fake_ttft_asst1", "call_id": "stray_call", "type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "hi"}]},
			{"id": "` + overlongMsgID + `", "type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "too long"}]},
			{"id": "msg_valid_assistant_1", "type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "kept"}]},
			{"id": "item_fake_ttft_rs1", "type": "reasoning", "summary": []},
			{"id": "rs_unencrypted_404", "type": "reasoning", "summary": []},
			{"id": "rs_encrypted_ok", "type": "reasoning", "summary": [], "encrypted_content": "cipher"},
			{"id": "item_fake_ttft_fc1", "type": "function_call", "call_id": "call_keep_1", "name": "bash", "arguments": "{}"},
			{"id": "fc_valid_1", "type": "function_call", "call_id": "call_keep_2", "name": "bash", "arguments": "{}"},
			{"id": "item_fake_ttft_fco1", "type": "function_call_output", "call_id": "call_keep_1", "output": "ok"},
			{"id": "bad_ctc", "type": "custom_tool_call", "call_id": "ctc_1", "name": "edit", "input": "x"},
			{"id": "ctc_valid_1", "type": "custom_tool_call", "call_id": "ctc_2", "name": "edit", "input": "x"},
			{"id": "bad_ws", "type": "web_search_call", "status": "completed"},
			{"id": "ws_valid_1", "type": "web_search_call", "status": "completed"}
		]
	}`)

	_, b1, err := p.buildResponsesPayload(acc1, 10, 5, req)
	if err != nil {
		t.Fatal(err)
	}
	_, b1Again, err := p.buildResponsesPayload(acc1, 10, 5, req)
	if err != nil {
		t.Fatal(err)
	}
	_, b2, err := p.buildResponsesPayload(acc2, 20, 5, req)
	if err != nil {
		t.Fatal(err)
	}

	g1 := gjson.ParseBytes(b1)
	g1Again := gjson.ParseBytes(b1Again)
	g2 := gjson.ParseBytes(b2)

	// 1. Client items with non-standard IDs are deterministically hashed into `msg_<uuidv5>` / `msg_input_<uuidv7>` and salted per account.
	devID := g1.Get("input.0.id").Str
	userFakeID := g1.Get("input.1.id").Str
	userWrongPfxID := g1.Get("input.2.id").Str
	userNumID := g1.Get("input.3.id").Str

	if !strings.HasPrefix(devID, "msg_") || len(devID) != 40 || devID != g1Again.Get("input.0.id").Str || devID == g2.Get("input.0.id").Str {
		t.Fatalf("developer non-standard id mapping failed: acc1=%q acc2=%q", devID, g2.Get("input.0.id").Str)
	}
	for idx, gotID := range map[int]string{1: userFakeID, 2: userWrongPfxID, 3: userNumID} {
		pStr := "input." + string(rune('0'+idx)) + ".id"
		if !strings.HasPrefix(gotID, "msg_input_") || len(gotID) != 46 {
			t.Fatalf("%s = %q, want msg_input_<uuidv7>", pStr, gotID)
		}
		if _, ver, ok := parseUUIDBytes(strings.TrimPrefix(gotID, "msg_input_")); !ok || ver != 7 {
			t.Fatalf("%s = %q is not valid UUIDv7", pStr, gotID)
		}
		if gotID != g1Again.Get(pStr).Str || gotID == g2.Get(pStr).Str {
			t.Fatalf("%s determinism/isolation failed: run1=%q run2=%q acc2=%q", pStr, gotID, g1Again.Get(pStr).Str, g2.Get(pStr).Str)
		}
	}

	// 2. Server/replay items: invalid/unencrypted/overlong IDs and stray `call_id` on messages are stripped; valid IDs and tool `call_id`s stay intact.
	for _, strippedIdx := range []int{4, 5, 7, 8, 10, 12, 13, 15} {
		item := g1.Get("input").Array()[strippedIdx]
		if item.Get("id").Exists() {
			t.Fatalf("input[%d].id = %q should have been stripped: %s", strippedIdx, item.Get("id").Raw, item.Raw)
		}
	}
	if g1.Get("input.4.call_id").Exists() {
		t.Fatalf("stray call_id on assistant message should be stripped: %s", g1.Get("input.4").Raw)
	}
	wantKept := map[int]string{
		6:  "msg_valid_assistant_1",
		9:  "rs_encrypted_ok",
		11: "fc_valid_1",
		14: "ctc_valid_1",
		16: "ws_valid_1",
	}
	for idx, wantID := range wantKept {
		if got := g1.Get("input").Array()[idx].Get("id").Str; got != wantID {
			t.Fatalf("input[%d].id = %q, want %q", idx, got, wantID)
		}
	}
	if g1.Get("input.10.call_id").Str != "call_keep_1" || g1.Get("input.12.call_id").Str != "call_keep_1" {
		t.Fatalf("tool call_id must be preserved when stripping invalid item id: %s / %s", g1.Get("input.10").Raw, g1.Get("input.12").Raw)
	}
}
