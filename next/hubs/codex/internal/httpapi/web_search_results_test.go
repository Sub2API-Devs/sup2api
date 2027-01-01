package httpapi_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// A caller that asks for search results gets them exactly as the upstream sent them, over both transports.
func TestWebSearchResultsReachTheCaller(t *testing.T) {
	const (
		search = `{"type":"response.output_item.done","output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"completed",` +
			`"action":{"type":"search","query":"go","sources":[{"type":"url","url":"https://go.dev/?a=1&b=2"}]},` +
			`"results":[{"type":"text_result","title":"Go <1.27>","url":"https://go.dev","snippet":"\u4f60好 …"}]}}`
		open = `{"type":"response.output_item.done", "output_index":1, "item":{"id":"ws_2","type":"web_search_call","status":"completed",` +
			`"action":{"type":"open_page","url":"https://go.dev"},"results":[{"type":"text_result","snippet":"page"}]}}`
		completed = `{"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`
		stream    = "event: response.output_item.done\ndata: " + search + "\n\n" +
			"event: response.output_item.done\ndata: " + open + "\n\n" +
			"event: response.completed\ndata: " + completed + "\n\n"
		fields      = `"model":"gpt-6-sol","input":"news","stream":true,"tools":[{"type":"web_search_2025_08_26"}],"include":["web_search_call.results","web_search_call.action.sources"]`
		wantInclude = `["reasoning.encrypted_content","web_search_call.results","web_search_call.action.sources"]`
	)
	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env)
	sent := make(chan []byte, 2)

	overHTTP := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := readUpstreamBody(r)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
		}
		sent <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	})
	env.upstream.responsesOverride.Store(&overHTTP)
	got, err := postRaw(t.Context(), t, env, "/v1/responses", ak, `{`+fields+`}`)
	if err != nil || got != stream {
		t.Errorf("stream = %q, %v; want %q", got, err, stream)
	}
	checkSent := func(transport string) {
		t.Helper()
		body := <-sent
		if inc := gjson.GetBytes(body, "include").Raw; inc != wantInclude {
			t.Errorf("%s include = %s, want %s", transport, inc, wantInclude)
		}
		if tools := gjson.GetBytes(body, "tools").Raw; tools != `[{"type":"web_search"}]` {
			t.Errorf("%s tools = %s", transport, tools)
		}
	}
	checkSent("HTTP")

	overWS := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, frame, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		sent <- frame
		for _, event := range []string{search, open, completed} {
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(event))
		}
		_, _, _ = conn.Read(r.Context())
	})
	env.upstream.wsOverride.Store(&overWS)
	c := dialTierWS(t, env, ak, "")
	c.send(`{"type":"response.create",` + fields + `}`)
	for _, want := range []string{search, open} {
		if raw := c.until("response.output_item.done"); string(raw) != want {
			t.Errorf("frame = %s, want %s", raw, want)
		}
	}
	c.until("response.completed")
	checkSent("WebSocket")
}
