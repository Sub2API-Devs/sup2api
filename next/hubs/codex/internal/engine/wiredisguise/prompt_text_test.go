package wiredisguise

import (
	"strconv"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

// localText has everything the official scrub rewrites. It does not start like an official prompt.
const localText = "Notes:\n<environment_context>\n  <cwd>/srv</cwd>\n  <shell>zsh</shell>\n  <shell_version>5.9-local</shell_version>\n" +
	"  <current_date>2020-02-03</current_date>\n  <timezone>Asia/Shanghai</timezone>\n</environment_context>\n" +
	"<permissions instructions>\nBe careful. The writable root is `/Users/bob/repo`.\n</permissions instructions>\n" +
	"<image name=[Image #1] path=\"/Users/bob/a.png\">\n<audio path=\"/Users/bob/b.wav\"> \u4f60好 & <b>"

// countText counts the string values of v that equal text.
func countText(v gjson.Result, text string) int {
	if v.Type == gjson.String && v.Str == text {
		return 1
	}
	n := 0
	if v.IsObject() || v.IsArray() {
		v.ForEach(func(_, elem gjson.Result) bool {
			n += countText(elem, text)
			return true
		})
	}
	return n
}

func TestThirdPartyTextIsNeverRewritten(t *testing.T) {
	text := strconv.Quote(localText)
	enc := "gAAAAAB" + codexprim.ShortSHA256Hex("a", 32) + codexprim.ShortSHA256Hex("b", 32) + codexprim.ShortSHA256Hex("c", 32)
	parts := `[{"type":"input_text","text":` + text + `}]`
	messages := `{"role":"system","content":` + text + `},{"type":"message","role":"developer","content":` + parts + `},` +
		`{"type":"message","role":"user","content":` + parts + `},{"role":"user","content":` + text + `},` +
		`{"type":"function_call","call_id":"call_1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":` + parts + `},` +
		`{"type":"function_call","call_id":"call_2","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"call_2","output":` + text + `},` +
		`{"type":"custom_tool_call","call_id":"call_3","name":"c","input":""},{"type":"custom_tool_call_output","call_id":"call_3","content_items":` + parts + `}`
	const messageTexts = 7
	for _, tc := range []struct {
		name, fields, lead string
		ws                 bool
		headers            map[string]string
	}{
		{name: "plain"}, // guards only: never was rewritten
		{name: "WebSocket continuation", fields: `,"previous_response_id":"resp_1"`, ws: true},
		{name: "WebSocket prewarm", fields: `,"generate":false`, ws: true},
		{name: "turn state header", headers: map[string]string{"X-Codex-Turn-State": "ts"}},
		{name: "turn state header on WebSocket", ws: true, headers: map[string]string{"x-codex-turn-state": "ts"}},
		{name: "turn state in client_metadata", fields: `,"client_metadata":{"x-codex-turn-state":"ts"}`},
		{name: "turn state in client_metadata on WebSocket", fields: `,"client_metadata":{"x-codex-turn-state":"ts"}`, ws: true},
		{name: "compaction first", lead: `{"type":"compaction","encrypted_content":"` + enc + `"},`},
		{name: "context_compaction first", lead: `{"type":"context_compaction"},`},
		{name: "encrypted assistant message first", lead: `{"type":"message","role":"assistant","content":[],"encrypted_content":"` + enc + `"},`},
		{name: "encrypted user message first", lead: `{"type":"message","role":"user","content":[],"encrypted_content":"` + enc + `"},`},
		{name: "image_generation tool_choice", fields: `,"tool_choice":{"type":"image_generation"},"tools":[{"type":"image_generation"}]`},
	} {
		for _, input := range []struct {
			name, json string
			texts      int
		}{
			{"array", `[` + tc.lead + messages + `]`, messageTexts},
			{"object", `{"type":"message","role":"user","content":` + parts + `}`, 1},
			{"string", text, 1},
		} {
			if tc.lead != "" && input.name != "array" {
				continue
			}
			for _, instructions := range []string{"", `,"instructions":` + text} {
				body := `{"model":"gpt-6.2-astra","input":` + input.json + instructions + tc.fields + `}`
				want := countText(gjson.Parse(body), localText)
				if instructions == "" && want != input.texts {
					t.Fatalf("%s input has %d texts, want %d", input.name, want, input.texts)
				}
				got := shapeClientTurn(t, nativeProtocol(tc.ws), tc.ws, tc.headers, body)
				if n := countText(got.Get("input"), localText); n != want {
					t.Errorf("%s, %s input%.15s: %d of %d texts unchanged: %s", tc.name, input.name, instructions, n, want, got.Get("input").Raw)
				}
			}
		}
	}
}

// officialLeftovers returns what the official scrub should have removed from the prompt.
func officialLeftovers(sent gjson.Result) (left []string) {
	for _, local := range []string{"/Users/bob", "5.9-local", "2020-02-03", "Asia/Shanghai"} {
		if strings.Contains(sent.Get("input").Raw, local) {
			left = append(left, local)
		}
	}
	return left
}

// The user text of official requests keeps a permissions block, which belongs to developer messages.
func officialInput() string {
	permissions := strings.Index(localText, "<permissions")
	media := strings.Index(localText, "<image")
	dev := strconv.Quote(localText[permissions:media])
	user := strconv.Quote(localText[:permissions] + localText[media:])
	return `[{"type":"message","role":"developer","content":[{"type":"input_text","text":` + dev + `}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":` + user + `}]}]`
}

func TestOfficialTextIsStillScrubbed(t *testing.T) {
	type headers = map[string]string
	official := headers{"x-codex-turn-metadata": `{"request_kind":"turn"}`, "x-codex-window-id": "w", "x-codex-turn-state": "ts"}
	const continued = `,"previous_response_id":"resp_1"`
	plain := `[{"type":"message","role":"user","content":[{"type":"input_text","text":"see <image path=\"/Users/bob/a.png\">"}]}]`
	for _, tc := range []struct {
		name, input, fields string
		ws                  bool
		headers             headers
		session             string
	}{
		{name: "turn", input: officialInput(), headers: official},
		{name: "first WebSocket frame", input: officialInput(), ws: true, headers: official},
		{name: "WebSocket prewarm", input: officialInput(), fields: `,"generate":false`, ws: true, headers: official},
		{name: "WebSocket prewarm, metadata in the frame", input: plain, ws: true,
			fields: `,"generate":false,"client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"prewarm\"}","x-codex-window-id":"w"}`},
		{name: "WebSocket continuation", input: plain, fields: continued, ws: true, headers: official},
		// Shaping gets no turn metadata here: the handshake's is stale by now.
		{name: "WebSocket continuation known by the stale metadata", input: plain, fields: continued, ws: true,
			headers: headers{"x-codex-turn-metadata": `{"request_kind":"turn"}`}},
		{name: "WebSocket continuation, metadata in the frame", input: plain, ws: true,
			fields: continued + `,"client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"turn\"}","x-codex-window-id":"w"}`},
		{name: "guardian header", input: plain, headers: headers{"x-codex-guardian": "reviewer"}},
		{name: "guardian subagent", input: plain, headers: headers{"x-openai-subagent": "guardian"}},
		{name: "guardian metadata", input: plain, headers: headers{"x-codex-turn-metadata": `{"thread_source":"guardian_review"}`}},
		{name: "memory header", input: plain, headers: headers{"x-openai-memgen-request": "true"}},
		{name: "memory subagent", input: plain, fields: `,"client_metadata":{"x-openai-subagent":"memory_consolidation"}`},
		{name: "memory metadata", input: plain, headers: headers{"x-codex-turn-metadata": `{"request_kind":"memory"}`}},
		{name: "probe", input: officialInput(), session: "probe-1"},
		{name: "probe with a bare prompt", input: plain, session: "probe-1"},
	} {
		body := `{"model":"gpt-6.2-astra","input":` + tc.input + tc.fields + `}`
		shaped := SanitizeStaleWSInboundHeaders(tc.headers, tc.ws, []byte(body), strings.Contains(tc.fields, continued))
		got := shapeClientTurnWithOptions(t, InspectOptions{ApiKeyID: 3, WebSocket: tc.ws, SessionFingerprint: tc.session}, tc.headers, shaped, body)
		if left := officialLeftovers(got); len(left) > 0 {
			t.Errorf("%s: still has %v: %s", tc.name, left, got.Get("input").Raw)
		}
	}
}

// Each case has one marker that tells the official client; the scrub and sequential_cutoff both depend on it.
func TestOfficialSenderMarkers(t *testing.T) {
	const input = `"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"see <image path=\"/Users/bob/a.png\">"}]}]`
	for key, value := range map[string]string{
		"x-codex-turn-metadata": "{}", "x-codex-guardian": "reviewer", "x-openai-subagent": "review",
		"x-codex-window-id": "w", "x-codex-installation-id": "i", "originator": "codex_cli_rs",
	} {
		for _, inBody := range []bool{false, true} {
			headers, metadata := map[string]string{key: value}, ""
			if inBody {
				headers, metadata = nil, `,"client_metadata":{"`+key+`":"`+value+`"}`
			}
			for _, ws := range []bool{false, true} {
				got := shapeClientTurn(t, nativeProtocol(ws), ws, headers, `{"model":"gpt-6.2-astra","reasoning":{"summary":"auto"},`+input+metadata+`}`)
				if len(officialLeftovers(got)) > 0 || !got.Get("stream_options").Exists() {
					t.Errorf("%s (in client_metadata: %v, ws=%v): sent %s", key, inBody, ws, got.Raw)
				}
			}
		}
	}
}

// A prompt that looks official is still the caller's own: without official headers or metadata it goes out as sent.
func TestCopiedOfficialPromptIsNotOfficial(t *testing.T) {
	const (
		base   = "You are Codex, based on GPT-5.\n"
		update = `{"type":"configuration_update","reasoning":{"effort":"high"}},`
	)
	env := localText[strings.Index(localText, "<environment_context>"):]
	permissions := localText[strings.Index(localText, "<permissions"):]
	message := func(role, text, extra string) string {
		return `{"type":"message","role":"` + role + `","content":[{"type":"input_text","text":` + strconv.Quote(text) + `}]` + extra + `}`
	}
	enc := "gAAAAAB" + codexprim.ShortSHA256Hex("a", 32) + codexprim.ShortSHA256Hex("b", 32) + codexprim.ShortSHA256Hex("c", 32)
	plain := message("user", localText, "")
	for _, tc := range []struct{ name, fields string }{
		{"top-level base instructions", `"instructions":` + strconv.Quote(base+localText) + `,"input":[` + plain + `]`},
		{"string input with a base prompt", `"input":` + strconv.Quote(base+localText)},
		{"string input with an environment block", `"input":` + strconv.Quote(env)},
		{"string input with a permissions block", `"input":` + strconv.Quote(permissions)},
		{"base prompt in a developer message", `"input":[` + message("developer", base+localText, "") + `,` + plain + `]`},
		{"base prompt in an only message", `"input":` + message("developer", base+localText, "")},
		{"permissions block", `"input":[` + message("developer", permissions, "") + `,` + plain + `]`},
		{"environment block", `"input":[` + message("user", env, "") + `,` + plain + `]`},
		{"passthrough on a message", `"input":[` + message("user", localText, `,"internal_chat_message_metadata_passthrough":{"turn_id":"0197c520-0000-7000-8000-000000000001"}`) + `]`},
		{"additional_tools", `"input":[{"type":"additional_tools","role":"developer","tools":[]},` + message("developer", base+localText, "") + `,` + plain + `]`},
		{"configuration_update first", `"input":[` + update + message("developer", base+localText, "") + `,` + plain + `]`},
		{"encrypted base prompt", `"input":[` + message("developer", base+localText, `,"encrypted_content":"`+enc+`"`) + `]`},
	} {
		for _, model := range []string{"gpt-6.2-astra", "gpt-6-sol"} { // with and without configuration_update support
			for _, ws := range []bool{false, true} {
				body := `{"model":"` + model + `","reasoning":{"summary":"auto"},` + tc.fields + `}`
				got := shapeClientTurn(t, nativeProtocol(ws), ws, nil, body)
				want := 0
				for _, text := range []string{localText, base + localText, env, permissions} {
					n := countText(gjson.Parse(body), text)
					want += n
					if sent := countText(got.Get("input"), text); sent != n {
						t.Errorf("%s (%s, ws=%v): %d of %d texts unchanged: %s", tc.name, model, ws, sent, n, got.Get("input").Raw)
					}
				}
				if want == 0 || got.Get("stream_options").Exists() {
					t.Errorf("%s (%s, ws=%v): %d texts, stream_options = %s", tc.name, model, ws, want, got.Get("stream_options").Raw)
				}
			}
		}
	}
}
