package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// The HTTP bridge of a Responses WebSocket session (websocket_bridge.go,
// CONVERT-MATRIX §3.5): the turns of a session whose account types have no
// WebSocket upstream go over HTTP, one streaming request each.

// The upstream kinds of the bridge tests: the account type of each serves
// one HTTP protocol.
const (
	upResponses = "responses"
	upChat      = "chat"
	upAnthropic = "anthropic"
	upGemini    = "gemini"
	upNoWS      = "nows" // declares every openai endpoint, without platform.websocket.v1
)

var bridgeProtocols = map[string]string{
	upResponses: "openai.responses", upChat: "openai.chat", upAnthropic: "anthropic.messages",
	upGemini: "gemini.generate", upNoWS: "openai.responses",
}

// bridgeUpstream answers the HTTP request of every kind with a stream of
// its protocol saying "hi from <kind>". An input mentioning "reject" is
// answered 400; an account key in fail is answered with that status.
type bridgeUpstream struct {
	srv *httptest.Server

	mu     sync.Mutex
	bodies map[string][]string // kind -> request bodies
	keys   []string            // account key of every request
	fail   map[string]int
	// output is added to the output of a Responses answer.
	output []any
	// hold, when set, is waited for after the first delta of an input
	// mentioning "hold" (or until the request is cut).
	hold chan struct{}
}

func newBridgeUpstream(t *testing.T) *bridgeUpstream {
	u := &bridgeUpstream{bodies: map[string][]string{}, fail: map[string]int{}}
	u.srv = httptest.NewServer(http.HandlerFunc(u.handle))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *bridgeUpstream) requests(kind string) []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.bodies[kind]...)
}

func (u *bridgeUpstream) accountKeys() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.keys...)
}

func (u *bridgeUpstream) handle(w http.ResponseWriter, r *http.Request) {
	kind := strings.TrimPrefix(r.URL.Path, "/")
	raw, _ := io.ReadAll(r.Body)
	key := r.Header.Get("x-api-key")
	u.mu.Lock()
	u.bodies[kind] = append(u.bodies[kind], string(raw))
	u.keys = append(u.keys, key)
	status, extra := u.fail[key], u.output
	u.mu.Unlock()
	if status == 0 && strings.Contains(string(raw), "reject") {
		status = http.StatusBadRequest
	}
	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if kind == upGemini {
			_, _ = fmt.Fprintf(w, `{"error":{"code":%d,"message":"rejected %d","status":"INVALID_ARGUMENT"}}`, status, status)
		} else {
			_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":"rejected %d"}}`, status)
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	model := gjson.GetBytes(raw, "model").String()
	text := "hi from " + kind
	n := len(u.requests(kind))
	ev := func(name string, v any) {
		b, _ := json.Marshal(v)
		if name != "" {
			_, _ = fmt.Fprintf(w, "event: %s\n", name)
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	switch kind {
	case upResponses, upNoWS:
		id := fmt.Sprintf("resp_up_%d", n)
		ev("response.created", map[string]any{"type": "response.created", "response": map[string]any{"id": id, "model": model, "status": "in_progress", "output": []any{}}})
		ev("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": "msg_1", "output_index": 0, "content_index": 0, "delta": text})
		if strings.Contains(string(raw), "cut-off") { // the upstream goes away mid-answer
			return
		}
		if strings.Contains(string(raw), "hold") {
			u.mu.Lock()
			hold := u.hold
			u.mu.Unlock()
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		if strings.Contains(string(raw), "fail") {
			ev("response.failed", map[string]any{"type": "response.failed", "response": map[string]any{"id": id, "model": model, "status": "failed",
				"error": map[string]any{"code": "server_error", "message": "boom"}}})
			return
		}
		output := append([]any{map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "status": "completed",
			"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}}}, extra...)
		ev("response.completed", map[string]any{"type": "response.completed", "response": map[string]any{"id": id, "object": "response", "model": model,
			"status": "completed", "output": output,
			"usage": map[string]any{"input_tokens": wsInput, "output_tokens": wsOutput, "total_tokens": wsInput + wsOutput,
				"input_tokens_details": map[string]any{"cached_tokens": wsCacheRead}}}})
	case upChat:
		chunk := func(delta map[string]any, finish any, usage any) map[string]any {
			c := map[string]any{"id": fmt.Sprintf("chatcmpl-%d", n), "object": "chat.completion.chunk", "created": 1, "model": model,
				"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
			if usage != nil {
				c["choices"], c["usage"] = []any{}, usage
			}
			return c
		}
		ev("", chunk(map[string]any{"role": "assistant", "content": text}, nil, nil))
		ev("", chunk(map[string]any{}, "stop", nil))
		ev("", chunk(nil, nil, map[string]any{"prompt_tokens": wsInput, "completion_tokens": wsOutput, "total_tokens": wsInput + wsOutput}))
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	case upAnthropic:
		ev("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant",
			"model": model, "content": []any{}, "stop_reason": nil, "usage": map[string]any{"input_tokens": wsInput, "output_tokens": 1}}})
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
		ev("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		ev("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{"output_tokens": wsOutput}})
		ev("message_stop", map[string]any{"type": "message_stop"})
	case upGemini:
		ev("", map[string]any{"candidates": []any{map[string]any{"index": 0, "finishReason": "STOP",
			"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": text}}}}},
			"usageMetadata": map[string]any{"promptTokenCount": wsInput, "candidatesTokenCount": wsOutput, "totalTokenCount": wsInput + wsOutput},
			"modelVersion":  model, "responseId": fmt.Sprintf("gem-%d", n)})
	}
}

type bridgeEnv struct {
	*env
	bup *bridgeUpstream
}

// bridgePlatform of each kind of account type.
var bridgePlatform = map[string]manifest.AccountPlatform{
	upResponses: {Platform: manifest.PlatformOpenAI, Answer: manifest.AnswerPassthrough, Endpoints: []string{"responses"}},
	upChat:      {Platform: manifest.PlatformOpenAI, Answer: manifest.AnswerPassthrough, Endpoints: []string{"chat_completions"}},
	upAnthropic: {Platform: "anthropic", Answer: manifest.AnswerPassthrough, Endpoints: []string{"messages"}},
	upGemini:    {Platform: "gemini", Answer: manifest.AnswerPassthrough, Endpoints: []string{"stream_generate_content"}},
	upNoWS:      {Platform: manifest.PlatformOpenAI, Answer: manifest.AnswerPassthrough},
}

// addBridge adds a "bridge" plugin with an account type of each kind (no
// platform.websocket.v1), the core's converters, and gives e no accounts
// but those addAccount adds.
func addBridge(t *testing.T, e *env) *bridgeEnv {
	b := &bridgeEnv{env: e, bup: newBridgeUpstream(t)}
	m := &manifest.Manifest{Key: "bridge", Version: "0.1.0", ExternalServices: []string{testUpstreamHost},
		Capabilities: []manifest.Capability{{ID: manifest.CapPlatformAdapter}}}
	info := core.PluginInfo{Key: "bridge", Version: "0.1.0", Manifest: m}
	for _, kind := range []string{upResponses, upChat, upAnthropic, upGemini, upNoWS} {
		at := manifest.AccountType{ID: kind, Platforms: []manifest.AccountPlatform{bridgePlatform[kind]}}
		m.AccountTypes = append(m.AccountTypes, at)
		base := b.bup.srv.URL + "/" + kind
		e.gen.accountTypes = append(e.gen.accountTypes, core.AccountTypeBinding{Plugin: info, Type: at,
			Client: &fakePlatform{route: func(*pluginv1.ExecuteRequest) string { return base }}})
	}
	e.gen.plugins = append(e.gen.plugins, info)
	e.accounts.mu.Lock()
	e.accounts.groups[testGroup] = nil
	e.accounts.mu.Unlock()
	e.gw.conv = convert.Default()
	e.pricer.rules[wsModel] = &core.PriceRule{ID: 10, Model: wsModel, Mode: "visual", Expression: "p*3", ExprHash: "w"}
	return b
}

// addAccount adds an account of a bridge kind with the WebSocket protocol
// opened (an extra protocol: its type serves it through a conversion).
func (b *bridgeEnv) addAccount(id int64, priority int, kind string) {
	b.accounts.addTyped(testGroup, id, priority, fmt.Sprintf("key-%d", id), "bridge", kind)
	b.accounts.open(id, convert.ProtocolResponsesWS)
}

func newBridgeEnv(t *testing.T) *bridgeEnv { return addBridge(t, newEnv(t)) }

func (b *bridgeEnv) dial() *wsClient {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(b.srv.URL, "http")+"/v1/responses",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + testKey}}})
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { _ = conn.CloseNow() })
	return &wsClient{t: b.t, conn: conn}
}

func turn(input any, prev string) map[string]any {
	m := map[string]any{"type": "response.create", "model": wsModel, "input": input}
	if prev != "" {
		m["previous_response_id"] = prev
	}
	return m
}

// completedTurn reads a turn to its response.completed and returns the
// text it streamed and the response.
func (c *wsClient) completedTurn() (string, gjson.Result) {
	c.t.Helper()
	var text strings.Builder
	evs := c.until("response.completed")
	for _, ev := range evs {
		if ev.Get("type").String() == "response.output_text.delta" {
			text.WriteString(ev.Get("delta").String())
		}
		if ev.Get("type").String() == "error" {
			c.t.Fatalf("error event: %s", ev.Raw)
		}
	}
	return text.String(), evs[len(evs)-1].Get("response")
}

// The conversation of an upstream request, as one count per protocol.
func conversationLen(kind, body string) int {
	switch kind {
	case upChat:
		return int(gjson.Get(body, "messages.#").Int())
	case upAnthropic:
		return int(gjson.Get(body, "messages.#").Int())
	case upGemini:
		return int(gjson.Get(body, "contents.#").Int())
	}
	return int(gjson.Get(body, "input.#").Int())
}

// Each kind of upstream serves two turns of one connection, the second
// continuing the first by previous_response_id; each turn is one request,
// recorded and billed on its own.
func TestWebSocketBridgeServesEveryUpstreamTurnByTurn(t *testing.T) {
	for _, kind := range []string{upResponses, upChat, upAnthropic, upGemini} {
		t.Run(kind, func(t *testing.T) {
			b := newBridgeEnv(t)
			b.addAccount(21, 50, kind)
			c := b.dial()

			c.send(turn("hello", ""))
			text, resp := c.completedTurn()
			if text != "hi from "+kind || resp.Get("id").String() == "" {
				t.Fatalf("turn 1: text %q response %s", text, resp.Raw)
			}
			r1 := b.record()
			c.send(turn("again", resp.Get("id").String()))
			if text, _ := c.completedTurn(); text != "hi from "+kind {
				t.Fatalf("turn 2: text %q", text)
			}
			r2 := b.record()

			for i, r := range []*core.UsageRecord{r1, r2} {
				if !r.Success || r.Protocol != convert.ProtocolResponsesWS || r.UpstreamProtocol != bridgeProtocols[kind] || !r.Stream ||
					r.AccountID == nil || *r.AccountID != 21 || r.Price == nil || !r.Billable || r.Tokens.Input == 0 || r.Tokens.Output != wsOutput {
					t.Fatalf("turn %d record: %+v tokens %+v", i+1, r, r.Tokens)
				}
				if r.Conversion == nil || strings.Join(r.Conversion.Hops, ",") != convert.ProtocolResponsesWS+","+bridgeProtocols[kind] {
					t.Fatalf("turn %d conversion: %+v", i+1, r.Conversion)
				}
			}
			if r1.RequestID == r2.RequestID {
				t.Fatal("the turns share a request id")
			}
			reqs := b.bup.requests(kind)
			if len(reqs) != 2 {
				t.Fatalf("%d upstream requests", len(reqs))
			}
			// The second request is the whole conversation: hello, the
			// answer, again.
			if n := conversationLen(kind, reqs[1]); n != 3 || !strings.Contains(reqs[1], "hello") || !strings.Contains(reqs[1], "hi from "+kind) {
				t.Fatalf("turn 2 upstream request (%d items): %s", n, reqs[1])
			}
			for _, req := range reqs {
				for _, member := range []string{"type", "generate", "previous_response_id"} {
					if gjson.Get(req, member).Exists() {
						t.Fatalf("%s sent upstream: %s", member, req)
					}
				}
			}
		})
	}
}

// previous_response_id continues only the connection's last response:
// another id fails the turn, the connection stays.
func TestWebSocketBridgePreviousResponseID(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(21, 50, upChat)
	c := b.dial()

	c.send(turn("hello", "resp_elsewhere")) // nothing to continue yet
	ev := c.until("error")[0]
	if ev.Get("status").Int() != 400 || ev.Get("error.code").String() != "previous_response_not_found" {
		t.Fatalf("unknown id: %s", ev.Raw)
	}
	if r := b.record(); r.Success || r.ErrorType != errTypeInvalidRequest || r.StatusCode != 400 {
		t.Fatalf("refused turn record: %+v", r)
	}
	c.send(turn("hello", ""))
	_, first := c.completedTurn()
	b.record()
	c.send(turn("more", first.Get("id").String()))
	_, second := c.completedTurn()
	b.record()
	// The first response is no longer the last.
	c.send(turn("back", first.Get("id").String()))
	if ev := c.until("error")[0]; ev.Get("error.code").String() != "previous_response_not_found" {
		t.Fatalf("stale id: %s", ev.Raw)
	}
	b.record()
	c.send(turn("on", second.Get("id").String()))
	c.completedTurn()
	b.record()
	reqs := b.bup.requests(upChat)
	if len(reqs) != 3 || conversationLen(upChat, reqs[2]) != 5 {
		t.Fatalf("requests %d, last %s", len(reqs), reqs[len(reqs)-1])
	}
}

// A warm-up turn (generate: false) is answered on the spot, without input
// or an upstream request, and costs nothing; the next turn continues it.
func TestWebSocketBridgeWarmUp(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(21, 50, upResponses)
	c := b.dial()

	c.send(map[string]any{"type": "response.create", "model": wsModel, "generate": false})
	evs := c.until("response.completed")
	id := evs[len(evs)-1].Get("response.id").String()
	if len(evs) != 2 || evs[0].Get("type").String() != "response.created" || id == "" || evs[0].Get("response.id").String() != id {
		t.Fatalf("warm-up events: %v", evs)
	}
	// With input: its input is the conversation the next turn continues.
	c.send(map[string]any{"type": "response.create", "model": wsModel, "generate": false, "input": "context", "previous_response_id": id})
	evs = c.until("response.completed")
	id = evs[len(evs)-1].Get("response.id").String()
	b.noRecord()
	if n := len(b.bup.requests(upResponses)); n != 0 {
		t.Fatalf("%d upstream requests for warm-ups", n)
	}
	c.send(turn("question", id))
	c.completedTurn()
	if r := b.record(); !r.Success || !r.Billable {
		t.Fatalf("record: %+v", r)
	}
	req := b.bup.requests(upResponses)[0]
	if conversationLen(upResponses, req) != 2 || gjson.Get(req, "input.0.content.0.text").String() != "context" || !gjson.Get(req, "stream").Bool() {
		t.Fatalf("upstream request: %s", req)
	}
}

// To HTTP Responses a turn passes through: hosted tools, encrypted
// reasoning and every member the IR has no place for reach the upstream,
// and the answer's items the client and the next turn, as they were.
func TestWebSocketBridgePassthroughKeepsEverything(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(21, 50, upResponses)
	reasoning := map[string]any{"id": "rs_9", "type": "reasoning", "summary": []any{}, "encrypted_content": "ENC-UP"}
	shell := map[string]any{"id": "lsh_1", "type": "local_shell_call", "call_id": "call_9", "status": "completed",
		"action": map[string]any{"type": "exec", "command": []any{"ls"}}}
	b.bup.output = []any{reasoning, shell}
	c := b.dial()

	tools := []any{map[string]any{"type": "web_search"}, map[string]any{"type": "local_shell"},
		map[string]any{"type": "mcp", "server_label": "docs", "server_url": "https://mcp.example/sse"}}
	input := []any{
		map[string]any{"type": "reasoning", "summary": []any{}, "encrypted_content": "ENC-CLIENT"},
		map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "hello"}}},
	}
	msg := turn(input, "")
	msg["tools"], msg["include"], msg["store"], msg["x_unknown"] = tools, []any{"reasoning.encrypted_content"}, false, "kept"
	c.send(msg)
	_, resp := c.completedTurn()
	if out := resp.Get("output"); out.Get("1.encrypted_content").String() != "ENC-UP" || out.Get("2.type").String() != "local_shell_call" {
		t.Fatalf("output reached the client as %s", out.Raw)
	}
	r := b.record()
	if r.Conversion == nil || r.Conversion.Grade != "good" || len(r.Conversion.Lost)+len(r.Conversion.ResponseLost) != 0 {
		t.Fatalf("conversion: %+v", r.Conversion)
	}
	req := b.bup.requests(upResponses)[0]
	wantTools, _ := json.Marshal(tools)
	if gjson.Get(req, "tools").Raw != string(wantTools) || gjson.Get(req, "input.0.encrypted_content").String() != "ENC-CLIENT" ||
		gjson.Get(req, "x_unknown").String() != "kept" || gjson.Get(req, "include.0").String() != "reasoning.encrypted_content" {
		t.Fatalf("upstream request: %s", req)
	}

	c.send(turn([]any{map[string]any{"type": "local_shell_call_output", "call_id": "call_9", "output": "a.txt"}}, resp.Get("id").String()))
	c.completedTurn()
	b.record()
	req = b.bup.requests(upResponses)[1]
	// hello's two items, the three output items, the call's output.
	if n := conversationLen(upResponses, req); n != 6 {
		t.Fatalf("turn 2 input has %d items: %s", n, req)
	}
	if it := gjson.Get(req, "input.3"); it.Get("encrypted_content").String() != "ENC-UP" || it.Get("id").Exists() {
		t.Fatalf("the reasoning item carried on as %s", it.Raw)
	}
	if it := gjson.Get(req, "input.4"); it.Get("type").String() != "local_shell_call" || it.Get("call_id").String() != "call_9" {
		t.Fatalf("the shell call carried on as %s", it.Raw)
	}
}

// A strict loss policy refuses a conversion losing anything; the frame
// members of a turn are no loss.
func TestWebSocketBridgeStrictPolicyAcrossProtocols(t *testing.T) {
	for _, kind := range []string{upChat, upAnthropic, upGemini} {
		t.Run(kind, func(t *testing.T) {
			b := newBridgeEnv(t)
			b.addAccount(21, 50, kind)
			b.accounts.mu.Lock()
			b.accounts.accounts[21].ConversionLossPolicy = core.LossPolicyStrict
			b.accounts.mu.Unlock()
			c := b.dial()
			c.send(turn("hello", ""))
			c.completedTurn()
			if r := b.record(); !r.Success || r.Conversion == nil || r.Conversion.Policy != core.LossPolicyStrict {
				t.Fatalf("record: %+v", r)
			}
		})
	}
	// The inbound side drops them too, for whoever converts a frame as it is.
	conv, _ := convert.Default().Resolve(convert.ProtocolResponsesWS, "openai.chat")
	frame := []byte(`{"type":"response.create","generate":true,"model":"m","input":"hi"}`)
	bound, _, err := conv.Prepare(frame, convert.Options{Model: "m"})
	if err != nil || len(convert.Losses(bound)) != 0 {
		t.Fatalf("frame converted with %v, losses %v", err, convert.Losses(bound))
	}
}

// An openai type declaring the WebSocket endpoint without a plugin that
// builds upstream WebSocket requests serves its turns over HTTP.
func TestWebSocketBridgeTypeWithoutWebSocketCapability(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(21, 50, upNoWS)
	c := b.dial()
	c.send(turn("hello", ""))
	if text, _ := c.completedTurn(); text != "hi from "+upNoWS {
		t.Fatalf("text %q", text)
	}
	if r := b.record(); !r.Success || r.UpstreamProtocol != "openai.responses" || r.AccountType != upNoWS {
		t.Fatalf("record: %+v", r)
	}
}

// A session with an account of a type relaying WebSocket upstream is native,
// however many types could bridge it.
func TestWebSocketBridgeNativeFirst(t *testing.T) {
	e := newWSEnv(t)
	b := addBridge(t, e.env)
	e.accounts.mu.Lock()
	e.accounts.groups[testGroup] = []int64{11}
	e.accounts.mu.Unlock()
	b.addAccount(21, 100, upChat)
	c := e.mustDial()
	c.send(create(wsModel, "hello"))
	c.until("response.completed")
	if r := e.record(); *r.AccountID != 11 || r.UpstreamProtocol != "openai.responses_ws" {
		t.Fatalf("record: %+v", r)
	}
	if n := len(b.bup.requests(upChat)); n != 0 {
		t.Fatalf("%d bridged requests", n)
	}
}

// A turn that fails is an error event: the connection stays, and the next
// turn continues the last response that was answered.
func TestWebSocketBridgeTurnFailure(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(21, 50, upResponses)
	c := b.dial()
	c.send(turn("hello", ""))
	_, resp := c.completedTurn()
	b.record()

	c.send(turn("reject this", resp.Get("id").String()))
	if ev := c.until("error")[0]; ev.Get("status").Int() != 400 || !strings.Contains(ev.Get("error.message").String(), "rejected") {
		t.Fatalf("rejected turn: %s", ev.Raw)
	}
	if r := b.record(); r.Success || r.StatusCode != 400 {
		t.Fatalf("rejected turn record: %+v", r)
	}
	c.send(turn("fail now", resp.Get("id").String()))
	c.until("response.failed")
	if r := b.record(); r.Success {
		t.Fatalf("failed turn record: %+v", r)
	}
	// The plugin classified the failure and cooled the only account down, as
	// it does on a native session; the next turn needs it back.
	b.accounts.mu.Lock()
	if !slices.Equal(b.accounts.cooldowns, []int64{21}) {
		t.Errorf("cooldowns %v", b.accounts.cooldowns)
	}
	delete(b.accounts.cooldown, 21)
	b.accounts.mu.Unlock()
	c.send(turn("again", resp.Get("id").String()))
	c.completedTurn()
	b.record()
	reqs := b.bup.requests(upResponses)
	if last := reqs[len(reqs)-1]; conversationLen(upResponses, last) != 3 || strings.Contains(last, "reject") || strings.Contains(last, "fail now") {
		t.Fatalf("the failed turns are in the conversation: %s", last)
	}
}

// The turns of a session stay on its account while it has room, and move
// to another when it fails, carrying the conversation along.
func TestWebSocketBridgeSwitchesAccounts(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(31, 50, upChat)
	b.addAccount(32, 10, upChat)
	c := b.dial()
	c.send(turn("hello", ""))
	_, resp := c.completedTurn()
	if r := b.record(); *r.AccountID != 31 {
		t.Fatalf("turn 1 on %d", *r.AccountID)
	}
	// 32 now comes first by priority; the session stays on 31.
	b.accounts.mu.Lock()
	b.accounts.accounts[32].Priority = 99
	b.accounts.mu.Unlock()
	c.send(turn("second", resp.Get("id").String()))
	_, resp = c.completedTurn()
	if r := b.record(); *r.AccountID != 31 {
		t.Fatalf("turn 2 on %d", *r.AccountID)
	}
	// 31 fails: the turn fails over to 32 with the whole conversation.
	b.bup.mu.Lock()
	b.bup.fail["key-31"] = http.StatusTooManyRequests
	b.bup.mu.Unlock()
	b.accounts.mu.Lock()
	b.accounts.accounts[32].Priority = 10
	b.accounts.mu.Unlock()
	c.send(turn("third", resp.Get("id").String()))
	c.completedTurn()
	if r := b.record(); *r.AccountID != 32 || r.Attempts != 2 || !r.Success {
		t.Fatalf("turn 3: %+v", r)
	}
	keys := b.bup.accountKeys()
	reqs := b.bup.requests(upChat)
	if keys[len(keys)-1] != "key-32" || conversationLen(upChat, reqs[len(reqs)-1]) != 5 {
		t.Fatalf("keys %v, last request %s", keys, reqs[len(reqs)-1])
	}
}

// A passthrough stream the upstream ends without a terminal event is ended
// with an error event, and the turn recorded as failed.
func TestWebSocketBridgeCutStreamEnds(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(21, 50, upResponses)
	c := b.dial()
	c.send(turn("cut-off", ""))
	evs := c.until("error")
	if ev := evs[len(evs)-1]; ev.Get("status").Int() != 502 || ev.Get("error.message").String() != "upstream stream ended unexpectedly" {
		t.Fatalf("end of a cut stream: %s", ev.Raw)
	}
	if r := b.record(); r.Success || r.StatusCode != 502 || r.ErrorMessage != "upstream stream ended unexpectedly" {
		t.Fatalf("record: %+v", r)
	}
	// The connection goes on.
	c.send(turn("hello", ""))
	c.completedTurn()
	b.record()
}

// A message during a bridged turn is refused at once; the turn goes on.
func TestWebSocketBridgeTurnInProgress(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(21, 50, upResponses)
	b.bup.hold = make(chan struct{})
	c := b.dial()
	c.send(turn("hold", ""))
	c.until("response.output_text.delta")
	for range 3 { // more than the reader's buffer: the session keeps reading
		c.send(turn("meanwhile", ""))
		if ev := c.until("error")[0]; ev.Get("status").Int() != 409 || ev.Get("error.code").String() != "response_in_progress" {
			t.Fatalf("message during a turn: %s", ev.Raw)
		}
	}
	close(b.bup.hold)
	c.completedTurn()
	if r := b.record(); !r.Success {
		t.Fatalf("record: %+v", r)
	}
	if n := len(b.bup.requests(upResponses)); n != 1 {
		t.Fatalf("%d upstream requests", n)
	}
}

// A conversation grown beyond the request size limit fails the turn with
// 413; the connection stays and a new conversation goes on.
func TestWebSocketBridgeHistoryTooLarge(t *testing.T) {
	b := newBridgeEnv(t)
	gw := noQueueSettings()
	gw.MaxRequestBodyMB = 1
	b.setSettings(gw, StickySettings{Enabled: false, DefaultTTLSeconds: 3600})
	b.addAccount(21, 50, upChat)
	c := b.dial()
	big := strings.Repeat("x", 700<<10)
	c.send(turn(big, ""))
	_, resp := c.completedTurn()
	b.record()
	c.send(turn(big, resp.Get("id").String()))
	if ev := c.until("error")[0]; ev.Get("status").Int() != 413 {
		t.Fatalf("too large: %s", ev.Raw)
	}
	if r := b.record(); r.Success || r.StatusCode != 413 {
		t.Fatalf("record: %+v", r)
	}
	c.send(turn("fresh start", ""))
	c.completedTurn()
	if r := b.record(); !r.Success {
		t.Fatalf("record: %+v", r)
	}
	if n := len(b.bup.requests(upChat)); n != 2 {
		t.Fatalf("%d upstream requests", n)
	}
}

// A client leaving during a bridged turn cancels it: recorded as a client
// cancellation, not as a success.
func TestWebSocketBridgeClientLeaves(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(21, 50, upResponses)
	b.bup.hold = make(chan struct{})
	defer close(b.bup.hold)
	c := b.dial()
	c.send(turn("hold", ""))
	c.until("response.output_text.delta")
	_ = c.conn.CloseNow()
	if r := b.record(); r.Success || r.ErrorType != errTypeClientCanceled {
		t.Fatalf("record: %+v", r)
	}
}

// A client sends its next turn as soon as it has a turn's
// response.completed, while the bridged turn is still being recorded: the
// message waits for the record and starts the next turn, it is not refused
// as one during a turn.
func TestWebSocketBridgeNextTurnRightAfterCompleted(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(21, 50, upChat)
	// An unbuffered settler holds the turn in its record until read.
	b.settler.ch = make(chan *core.UsageRecord)
	// The second message reaches the session loop before turn 1 is
	// recorded, every time.
	held := make(chan struct{}, 1)
	b.gw.ws.held = func(context.Context) { held <- struct{}{} }
	c := b.dial()

	c.send(turn("hello", ""))
	_, resp := c.completedTurn()
	c.send(turn("again", resp.Get("id").String()))
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("the next turn's message was not held")
	}
	if r := b.record(); !r.Success {
		t.Fatalf("turn 1 record: %+v", r)
	}
	if text, _ := c.completedTurn(); text != "hi from "+upChat {
		t.Fatalf("turn 2: text %q", text)
	}
	if r := b.record(); !r.Success {
		t.Fatalf("turn 2 record: %+v", r)
	}
	reqs := b.bup.requests(upChat)
	if len(reqs) != 2 || conversationLen(upChat, reqs[1]) != 3 {
		t.Fatalf("upstream requests: %v", reqs)
	}
}

// A client gone while its next turn's message waits for the bridged turn's
// record gets no turn: only the bridged turn is recorded, not a canceled one.
func TestWebSocketBridgeHeldTurnClientGone(t *testing.T) {
	b := newBridgeEnv(t)
	b.addAccount(21, 50, upChat)
	b.settler.ch = make(chan *core.UsageRecord)
	held := make(chan context.Context, 1)
	b.gw.ws.held = func(present context.Context) { held <- present }
	c := b.dial()

	c.send(turn("hello", ""))
	_, resp := c.completedTurn()
	c.send(turn("again", resp.Get("id").String()))
	var present context.Context
	select {
	case present = <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("the next turn's message was not held")
	}
	_ = c.conn.CloseNow()
	select {
	case <-present.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not see the client leave")
	}
	if r := b.record(); !r.Success {
		t.Fatalf("turn 1 record: %+v", r)
	}
	b.noRecord()
	if n := len(b.bup.requests(upChat)); n != 1 {
		t.Fatalf("%d upstream requests", n)
	}
}
