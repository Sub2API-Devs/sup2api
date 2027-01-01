package wiredisguise

import (
	"strings"
	"testing"
)

func TestSequentialCutoffIsNotAddedToAnExplicitSummary(t *testing.T) {
	const (
		added     = `{"reasoning_summary_delivery":"sequential_cutoff"}`
		user      = `"input":"hi"`
		metadata  = `{"request_kind":"turn"}`
		baseInput = `"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"You are Codex, based on GPT-5."}]},{"type":"message","role":"user","content":"hi"}]`
	)
	type headers = map[string]string
	frames := []struct {
		name, fields string
		ws           bool
	}{
		{"HTTP", "", false},
		{"first frame", `,"type":"response.create"`, true},
		{"continuation frame", `,"type":"response.create","previous_response_id":"resp_1"`, true},
		{"prewarm frame", `,"type":"response.create","generate":false`, true},
	}
	for _, tc := range []struct {
		name, body  string
		headers     headers
		wantSummary string
		want        string // stream_options
	}{
		{"auto", user + `,"reasoning":{"summary":"auto"}`, nil, "auto", ""},
		{"concise", user + `,"reasoning":{"effort":"high","summary":"concise"}`, nil, "concise", ""},
		{"detailed", user + `,"reasoning":{"summary":" Detailed "}`, nil, "detailed", ""},
		{"stream_options null", user + `,"reasoning":{"summary":"auto"},"stream_options":null`, nil, "auto", ""},
		{"another client's headers", user + `,"reasoning":{"summary":"auto"}`, headers{"originator": "opencode", "session-id": "s"}, "auto", ""},

		{"no reasoning", user, nil, "auto", added},
		{"no summary", user + `,"reasoning":{"effort":"high"}`, nil, "auto", added},
		{"null summary", user + `,"reasoning":{"effort":"high","summary":null}`, nil, "auto", added},
		{"invalid summary", user + `,"reasoning":{"summary":"verbose"}`, nil, "auto", added},
		{"summary of another type", user + `,"reasoning":{"summary":true}`, nil, "auto", added},
		{"none", user + `,"reasoning":{"summary":"none"}`, nil, "", ""},
		{"own sequential_cutoff", user + `,"reasoning":{"summary":"auto"},"stream_options":{"reasoning_summary_delivery":"sequential_cutoff"}`, nil, "auto", added},
		{"own other stream_options", user + `,"reasoning":{"summary":"auto"},"stream_options":{"include_usage":true}`, nil, "auto", ""},

		{"turn metadata header", user + `,"reasoning":{"summary":"auto"}`, headers{"x-codex-turn-metadata": metadata}, "auto", added},
		{"turn metadata in the body", user + `,"reasoning":{"summary":"auto"},"client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"turn\"}"}`, nil, "auto", added},
		{"official originator", user + `,"reasoning":{"summary":"detailed"}`, headers{"originator": "codex_cli_rs"}, "detailed", added},
		{"window id header", user + `,"reasoning":{"summary":"auto"}`, headers{"x-codex-window-id": "w"}, "auto", added},
		{"turn state in the body", user + `,"reasoning":{"summary":"auto"},"client_metadata":{"x-codex-turn-state":"ts"}`, nil, "auto", added},
		{"official base instructions", baseInput + `,"reasoning":{"summary":"auto"}`, nil, "auto", added},
	} {
		for _, model := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
			for _, tools := range []string{"", `,"tools":[{"type":"web_search"}]`} {
				for _, f := range frames {
					got := shapeWebSearchTurnWithHeaders(t, f.ws, false, tc.headers, `{"model":"`+model+`",`+tc.body+tools+f.fields+`}`)
					if got.Get("stream_options").Raw != tc.want || got.Get("reasoning.summary").Str != tc.wantSummary {
						t.Errorf("%s (%s%s, %s): stream_options = %s, reasoning = %s", tc.name, model, tools, f.name, got.Get("stream_options").Raw, got.Get("reasoning").Raw)
					}
				}
			}
		}
	}

	// The hub puts the turn state of the upstream handshake into the headers of WebSocket frames. Only over HTTP does
	// the header come from the caller.
	body := `{"model":"gpt-6.2-astra",` + user + `,"reasoning":{"summary":"auto"}}`
	for _, ws := range []bool{false, true} {
		got := shapeWebSearchTurnWithHeaders(t, ws, false, headers{"X-Codex-Turn-State": "ts"}, body)
		if got.Get("stream_options").Exists() == ws {
			t.Errorf("turn state header (ws=%v): stream_options = %s", ws, strings.TrimSpace(got.Get("stream_options").Raw))
		}
	}
}
