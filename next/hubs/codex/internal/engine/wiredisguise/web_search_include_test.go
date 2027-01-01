package wiredisguise

import (
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func shapeWebSearchTurn(t *testing.T, ws, forceSalted bool, body string) gjson.Result {
	t.Helper()
	nowMs := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	_, _, shaped := shapeTestWithOptions(t, 7, 3, "", persona.ResolveAgent("", "", false, "", ""),
		HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}, nil, []byte(body), nowMs, ws, forceSalted, true)
	return gjson.ParseBytes(shaped.Body)
}

func TestWebSearchIncludeValues(t *testing.T) {
	const (
		hosted    = `,"tools":[{"type":"web_search"}]`
		base      = `["reasoning.encrypted_content"]`
		results   = `["reasoning.encrypted_content","web_search_call.results"]`
		sources   = `["reasoning.encrypted_content","web_search_call.action.sources"]`
		both      = `["reasoning.encrypted_content","web_search_call.results","web_search_call.action.sources"]`
		askedBoth = `,"include":["web_search_call.results","web_search_call.action.sources"]`
	)
	for _, tc := range []struct{ name, fields, want string }{
		{"results only", hosted + `,"include":["web_search_call.results"]`, results},
		{"sources only", hosted + `,"include":["web_search_call.action.sources"]`, sources},
		{"both", hosted + askedBoth, both},
		{"any order, repeated", hosted + `,"include":["web_search_call.action.sources","web_search_call.results","web_search_call.results","web_search_call.action.sources","reasoning.encrypted_content"]`, both},
		{"after output.encrypted_content", hosted + `,"include":["web_search_call.results","output.encrypted_content"]`,
			`["reasoning.encrypted_content","output.encrypted_content","web_search_call.results"]`},
		{"unknown values", hosted + `,"include":["message.output_text.logprobs","web_search_call","web_search_call.results","file_search_call.results",1]`, results},
		{"web_search_preview", `,"tools":[{"type":"web_search_preview"}]` + askedBoth, both},
		{"dated web_search_preview", `,"tools":[{"type":"web_search_preview_2025_03_11"}]` + askedBoth, both},
		{"next to a function", `,"tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}},{"type":"web_search"}]` + askedBoth, both},
		{"no tools", askedBoth, base},
		{"function named web_search", `,"tools":[{"type":"function","name":"web_search","parameters":{"type":"object","properties":{}}}]` + askedBoth, base},
		{"not asked for", hosted, base},
		{"only the official value", hosted + `,"include":["reasoning.encrypted_content"]`, base},
		{"output.encrypted_content only", hosted + `,"include":["output.encrypted_content"]`, `["reasoning.encrypted_content","output.encrypted_content"]`},
		{"include is no array", hosted + `,"include":"web_search_call.results"`, base},
	} {
		for _, ws := range []bool{false, true} {
			got := shapeWebSearchTurn(t, ws, false, `{"model":"gpt-6.3-astra","input":"latest news"`+tc.fields+`}`)
			if got.Get("include").Raw != tc.want {
				t.Errorf("%s (ws=%v): include = %s, want %s", tc.name, ws, got.Get("include").Raw, tc.want)
			}
		}
	}

	// Responses Lite drops the hosted tool, so there is nothing to ask results of.
	lite := shapeWebSearchTurn(t, false, false, `{"model":"gpt-6.3-astra"`+hosted+askedBoth+`,"input":[
		{"type":"additional_tools","tools":[{"type":"function","name":"exec_command","parameters":{"type":"object","properties":{}}}]},
		{"type":"message","role":"user","content":"hi"}]}`)
	if lite.Get("tools").Exists() || lite.Get("include").Raw != base {
		t.Errorf("responses lite: tools = %s, include = %s", lite.Get("tools").Raw, lite.Get("include").Raw)
	}
}

func TestWebSearchCallReplayDropsResultsAndSources(t *testing.T) {
	const page = "long page text"
	for _, tc := range []struct{ name, in, want string }{
		{"search",
			`{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"go","queries":["go"],"sources":[{"type":"url","url":"https://go.dev"}]},"results":[{"type":"text_result","url":"https://go.dev","snippet":"` + page + `"}]`,
			`{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"go","queries":["go"]}`},
		{"open_page",
			`{"id":"ws_2","type":"web_search_call","status":"completed","results":[{"snippet":"` + page + `"}],"action":{"type":"open_page","url":"https://go.dev"}`,
			`{"id":"ws_2","type":"web_search_call","status":"completed","action":{"type":"open_page","url":"https://go.dev"}`},
		{"null fields",
			`{"id":"ws_3","type":"web_search_call","status":"completed","action":{"type":"search","sources":null},"results":null`,
			`{"id":"ws_3","type":"web_search_call","status":"completed","action":{"type":"search"}`},
		{"without them", // bytes stay as sent, spacing included
			`{"id": "ws_4", "type": "web_search_call",  "status": "completed", "action": {"type": "search", "query": "sources"}`,
			`{"id": "ws_4", "type": "web_search_call",  "status": "completed", "action": {"type": "search", "query": "sources"}`},
		{"without an action",
			`{"id":"ws_5","type":"web_search_call","status":"completed"`,
			`{"id":"ws_5","type":"web_search_call","status":"completed"`},
		{"other item types keep a field of that name",
			`{"id":"fsc_1","type":"file_search_call","status":"completed","results":[{"text":"kept"}]`,
			`{"id":"fsc_1","type":"file_search_call","status":"completed","results":[{"text":"kept"}]`},
	} {
		for _, ws := range []bool{false, true} {
			body := `{"model":"gpt-6.3-astra","tools":[{"type":"web_search"}],"include":["web_search_call.results"],"input":[` +
				`{"role":"user","content":"first"},` + tc.in + `},{"role":"user","content":"next"}]}`
			item := shapeWebSearchTurn(t, ws, false, body).Get("input.1").Raw
			got, _, _ := strings.Cut(item, `,"internal_chat_message_metadata_passthrough"`)
			if strings.TrimSuffix(got, "}") != strings.TrimSuffix(tc.want, "}") {
				t.Errorf("%s (ws=%v): replayed %s, want %s", tc.name, ws, item, tc.want)
			}
		}
	}

	salted := shapeWebSearchTurn(t, false, true, `{"model":"gpt-6.3-astra","input":[{"role":"user","content":"first"},`+
		`{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"go","sources":[]},"results":[]},{"role":"user","content":"next"}]}`).Get("input.1")
	if salted.Get("id").Exists() || salted.Get("results").Exists() || salted.Get("action").Raw != `{"type":"search","query":"go"}` {
		t.Errorf("replay on another account: %s", salted.Raw)
	}
}
