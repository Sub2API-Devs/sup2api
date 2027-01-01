package httpapi_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// allowWSConnections makes room for a test that dials one connection after another: a closed one frees its slot only
// after the Hub has wound it up.
func allowWSConnections(t *testing.T, env *hubTestEnv, n int) {
	t.Helper()
	if status, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", loginTestAdmin(t, env), nil, map[string]any{"ws_max_connections": n}); status != http.StatusOK {
		t.Fatalf("settings: %d %s", status, raw)
	}
}

// The upstream handshake returns a turn state, which the Hub puts into the following frames. That must not make a
// third-party caller official: its text goes out as sent and its summary without sequential_cutoff on every turn. The
// official client's <environment_context> is still normalized, and its summary keeps sequential_cutoff.
func TestPromptTextOverWebSocketTurns(t *testing.T) {
	const (
		local = "Notes: <environment_context>\n  <cwd>/srv</cwd>\n  <shell_version>5.9-local</shell_version>\n  <current_date>2020-02-03</current_date>\n" +
			"  <timezone>Asia/Shanghai</timezone>\n</environment_context>\n<permissions instructions>\nThe writable root is `/Users/bob/repo`.\n</permissions instructions>\n" +
			"<image path=\"/Users/bob/a.png\"> <audio path=\"/Users/bob/b.wav\">"
		media = `<image path=\"/Users/bob/a.png\"> <audio path=\"/Users/bob/b.wav\">` // as it stands in the JSON

		head      = `{"type":"response.create","model":"gpt-6.2-astra","reasoning":{"effort":"high","summary":"detailed"}`
		continued = `,"previous_response_id":"resp_1"`
	)
	part := func(text string) string { return `[{"type":"input_text","text":` + strconv.Quote(text) + `}]` }
	user := func(text string) string { return `{"type":"message","role":"user","content":` + part(text) + `}` }
	toolOutput := func(text string) string {
		return head + continued + `,"input":[{"type":"function_call_output","call_id":"call_1","output":` + part(text) + `}]}`
	}

	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env)
	allowWSConnections(t, env, 16)
	sent := make(chan string, 1)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Codex-Turn-State", "ts-of-the-handshake")
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, frame, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			sent <- string(frame)
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`))
		}
	})
	env.upstream.wsOverride.Store(&upstream)
	// run sends the frames over one connection and returns what the upstream got.
	run := func(seed string, headers map[string]string, frames ...string) []string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		h := http.Header{"Authorization": {"Bearer " + ak}, "X-Codex-Hub-Upstream-Model": {"gpt-6.2-astra"}}
		if seed != "" {
			h.Set("X-Codex-Hub-WS-Init", base64.RawURLEncoding.EncodeToString([]byte(seed)))
		}
		for name, value := range headers {
			h.Set(name, value)
		}
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(env.httpSrv.URL, "http")+"/v1/responses", &websocket.DialOptions{HTTPHeader: h})
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.CloseNow()
		c := &tierWSClient{t: t, ctx: ctx, conn: conn}
		got := make([]string, 0, len(frames))
		for _, frame := range frames {
			c.send(frame)
			c.until("response.completed")
			got = append(got, <-sent)
		}
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return got
	}

	messages := `,"input":[{"type":"message","role":"developer","content":` + part(local) + `},` + user(local) + `]}`
	first := head + `,"instructions":` + strconv.Quote(local) + messages
	next := head + continued + messages
	for _, tc := range []struct {
		name, seed string
		frames     []string
	}{
		{"handshake without a turn", "", []string{first, toolOutput(local), next}},
		{"handshake for the first turn", first, []string{first, toolOutput(local), next}},
		{"prewarm first", first, []string{head + `,"generate":false` + messages, first, next}},
		{"turn state handed back", "", []string{first, head + continued + `,"client_metadata":{"x-codex-turn-state":"ts"}` + messages}},
	} {
		for i, raw := range run(tc.seed, nil, tc.frames...) {
			if got, want := strings.Count(raw, strconv.Quote(local)), strings.Count(tc.frames[i], strconv.Quote(local)); got != want {
				t.Errorf("%s, frame %d: %d of %d texts unchanged: %s", tc.name, i, got, want, raw)
			}
			if gjson.Get(raw, "stream_options").Exists() || gjson.Get(raw, "reasoning.summary").Str != "detailed" {
				t.Errorf("%s, frame %d: upstream got %s", tc.name, i, raw)
			}
			if tc.frames[i] == first && gjson.Get(raw, "client_metadata.x-codex-turn-state").Str != "ts-of-the-handshake" {
				t.Errorf("%s: the first turn has no turn state: %s", tc.name, raw)
			}
		}
	}

	// The same handshake leaves the official client official, from its first frame on.
	official := map[string]string{"x-codex-turn-metadata": `{"request_kind":"turn"}`, "x-codex-window-id": "w"}
	turn := `,"input":[` + user(local) + `]}`
	for _, tc := range []struct {
		name, seed string
		frames     []string
	}{
		{"handshake without a turn", "", []string{head + turn, toolOutput(local), head + continued + turn}},
		{"handshake for the first turn", head + turn, []string{head + turn, toolOutput(local), head + continued + turn}},
		{"prewarm first", head + turn, []string{head + `,"generate":false` + turn, head + turn}},
	} {
		for i, raw := range run(tc.seed, official, tc.frames...) {
			// Local paths stay; only the environment block of a user message is normalized.
			fromTool := tc.frames[i] == toolOutput(local)
			if !strings.Contains(raw, media) || !strings.Contains(raw, "The writable root is `/Users/bob/repo`.") ||
				strings.Contains(raw, strconv.Quote(local)) != fromTool || strings.Contains(raw, "5.9-local") != fromTool {
				t.Errorf("official client, %s, frame %d: upstream got %s", tc.name, i, raw)
			}
			if gjson.Get(raw, "stream_options.reasoning_summary_delivery").Str != "sequential_cutoff" || gjson.Get(raw, "reasoning.summary").Str != "detailed" {
				t.Errorf("official client, %s, frame %d: upstream got %s", tc.name, i, raw)
			}
			if tc.frames[i] == head+turn && gjson.Get(raw, "client_metadata.x-codex-turn-state").Str != "ts-of-the-handshake" {
				t.Errorf("official client, %s: the first turn has no turn state: %s", tc.name, raw)
			}
		}
	}
}
