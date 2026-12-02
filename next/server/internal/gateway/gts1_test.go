package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// ---------------------------------------------------------------- gts1 (CONVERT-MATRIX §9.10)

const (
	gtsSigCall = "U0lHX0NBTEw=" // "SIG_CALL"
	gtsSigText = "U0lHX1RFWFQ=" // "SIG_TEXT"
	gemCalls   = `{"candidates":[{"content":{"role":"model","parts":[{"text":"calling"},{"text":"","thoughtSignature":"` + gtsSigText + `"},` +
		`{"functionCall":{"id":"c1","name":"f","args":{"a":1}},"thoughtSignature":"` + gtsSigCall + `"}]},"finishReason":"STOP","index":0}],` +
		`"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12},"responseId":"r1"}`
	gemSignatureRejected = `{"error":{"code":400,"message":"Corrupted thought signature.","status":"INVALID_ARGUMENT"}}`
)

// gemReplies is a non-stream Gemini upstream answering its calls in turn
// with replies (status, body), then with gemCalls; it keeps each call.
type gemReplies struct {
	srv     *httptest.Server
	mu      sync.Mutex
	replies [][2]string
	calls   []upstreamCall
}

func newGemReplies(t *testing.T, replies ...[2]string) *gemReplies {
	g := &gemReplies{replies: replies}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.calls = append(g.calls, upstreamCall{key: r.Header.Get("x-api-key"), body: body})
		reply := [2]string{"200", gemCalls}
		if len(g.replies) > 0 {
			reply, g.replies = g.replies[0], g.replies[1:]
		}
		g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if reply[0] != "200" {
			w.WriteHeader(http.StatusBadRequest)
		}
		_, _ = io.WriteString(w, reply[1])
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gemReplies) list() []upstreamCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]upstreamCall(nil), g.calls...)
}

const gtsTools = `"tools":[{"name":"f","input_schema":{"type":"object"}}]`

// gtsNextTurn is the request after content, the assistant reply holding a
// tool call, with its result.
func gtsNextTurn(content gjson.Result) map[string]any {
	id := content.Get(`#(type=="tool_use").id`).String()
	var blocks any
	_ = json.Unmarshal([]byte(content.Raw), &blocks)
	return map[string]any{"model": "gemini-2.5-pro", "max_tokens": 256,
		"tools": []any{map[string]any{"name": "f", "input_schema": map[string]any{"type": "object"}}},
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"role": "assistant", "content": blocks},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "ok"}}},
		}}
}

// A Gemini reply carries the account's signatures as gts1 values bound to
// it; the next request gives them back. Gemini rejecting one runs the
// attempt once more on the same account without any, and the client gets
// that answer.
func TestGTS1RoundTripAndRejectedSignatureRetry(t *testing.T) {
	g := newGemReplies(t, [2]string{"200", gemCalls}, [2]string{"400", gemSignatureRejected})
	e, _ := gemEnvAt(t, g.srv.URL)
	e.accounts.groups[testGroup] = []int64{21}

	var first map[string]any
	_ = json.Unmarshal([]byte(`{"model":"gemini-2.5-pro","max_tokens":256,`+gtsTools+`,"messages":[{"role":"user","content":"hi"}]}`), &first)
	r := e.messages(first)
	binding := gts1.Binding(e.gw.gts1Secret, "21")
	wantID, _ := gts1.EncodeToolID("c1", binding, gtsSigCall)
	content := r.json().Get("content")
	if r.status != 200 || content.Get(`#(type=="tool_use").id`).String() != wantID ||
		content.Get("1.signature").String() != gts1.EncodeThinkingSignature(binding, gtsSigText) {
		t.Fatalf("reply %d %s", r.status, r.body)
	}
	e.record()

	r = e.messages(gtsNextTurn(content))
	if r.status != 200 {
		t.Fatalf("retry not answered: %d %s", r.status, r.body)
	}
	calls := g.list()
	if len(calls) != 3 || calls[1].key != "gem-21" || calls[2].key != "gem-21" {
		t.Fatalf("calls %+v", calls)
	}
	replayed, retried := gjson.ParseBytes(calls[1].body), gjson.ParseBytes(calls[2].body)
	model := `contents.#(role=="model").parts`
	if replayed.Get(model+".1.thoughtSignature").String() != gtsSigCall || replayed.Get(model+".0.thoughtSignature").String() != gtsSigText {
		t.Errorf("signatures not replayed: %s", calls[1].body)
	}
	if strings.Contains(string(calls[2].body), gtsSigCall) || retried.Get(model+".1.thoughtSignature").String() != "skip_thought_signature_validator" ||
		retried.Get(model+".1.functionCall.id").String() != "c1" {
		t.Errorf("retry still replays: %s", calls[2].body)
	}
	if rec := e.record(); !rec.Success {
		t.Errorf("record %+v", rec)
	}
}

// A second rejection is the answer: the retry happens once.
func TestGTS1RejectedSignatureRetriedOnce(t *testing.T) {
	g := newGemReplies(t, [2]string{"200", gemCalls}, [2]string{"400", gemSignatureRejected}, [2]string{"400", gemSignatureRejected})
	e, _ := gemEnvAt(t, g.srv.URL)
	e.accounts.groups[testGroup] = []int64{21}
	var first map[string]any
	_ = json.Unmarshal([]byte(`{"model":"gemini-2.5-pro","max_tokens":256,`+gtsTools+`,"messages":[{"role":"user","content":"hi"}]}`), &first)
	content := e.messages(first).json().Get("content")
	e.record()

	r := e.messages(gtsNextTurn(content))
	if r.status != http.StatusBadRequest || r.json().Get("type").String() != "error" {
		t.Fatalf("second rejection: %d %s", r.status, r.body)
	}
	if n := len(g.list()); n != 3 {
		t.Fatalf("%d upstream calls, want 3", n)
	}
}

// An Anthropic account gets the history without gts1 values: ids restored
// on both sides, gts1 thinking blocks gone, and manual thinking off when
// the tool-loop turn is left without a thinking block.
func TestGTS1StrippedForNativeRoute(t *testing.T) {
	e := newEnv(t)
	binding := gts1.Binding([]byte("x"), "21")
	id, _ := gts1.EncodeToolID("toolu_1", binding, gtsSigCall)
	carrier := gts1.EncodeThinkingSignature(binding, gtsSigText)
	var b map[string]any
	_ = json.Unmarshal([]byte(`{"model":"`+testModel+`","max_tokens":2048,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[
		{"role":"user","content":"hi"},
		{"role":"assistant","content":[{"type":"text","text":"calling"},{"type":"thinking","thinking":"","signature":"`+carrier+`"},
			{"type":"tool_use","id":"`+id+`","name":"f","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"`+id+`","content":"ok"}]}]}`), &b)
	if r := e.messages(b); r.status != 200 {
		t.Fatalf("status %d %s", r.status, r.body)
	}
	sent := gjson.ParseBytes(e.up.last().body)
	if strings.Contains(sent.Raw, "gts1") || sent.Get("thinking").Exists() ||
		sent.Get("messages.1.content.#").Int() != 2 || sent.Get("messages.1.content.1.id").String() != "toolu_1" ||
		sent.Get("messages.2.content.0.tool_use_id").String() != "toolu_1" {
		t.Fatalf("sent %s", sent.Raw)
	}
}
