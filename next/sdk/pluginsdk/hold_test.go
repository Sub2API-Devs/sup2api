package pluginsdk_test

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// recorded is an AnswerWriter that keeps what it was given.
type recorded struct {
	commits int
	body    []byte
}

func (r *recorded) Commit(pluginsdk.AnswerHead) error { r.commits++; return nil }
func (r *recorded) Committed() bool                   { return r.commits > 0 }
func (r *recorded) Write(p []byte) (int, error) {
	if r.commits == 0 {
		r.commits++
	}
	r.body = append(r.body, p...)
	return len(p), nil
}

// A Hold has three ways out: the first content event commits and lets
// everything through; an error event before any content is kept for Err
// and nothing is committed, whatever is written afterwards; an answer that
// ends without content is committed by Close. However the bytes are cut.
func TestHoldThreeWaysOut(t *testing.T) {
	for _, tc := range []struct {
		name      string
		answer    string
		committed int // bytes written through before Close: 0 when held
		err       string
	}{
		{"content", sseAnswer, len(sseAnswer), ""},
		{"error first", sseStart + sseError + sseText, 0, "busy"},
		// A keep-alive between the head and the error is no content either.
		{"ping, then error", sseStart + "event: ping\ndata: {\"type\":\"ping\"}\n\n" + sseError + sseText, 0, "busy"},
		{"no content", sseStart, 0, ""},
		{"nothing", "", 0, ""},
	} {
		for cut, chunks := range cuts(tc.answer) {
			w := &recorded{}
			hold := pluginsdk.HoldUntilContent("anthropic.messages", w)
			for _, chunk := range chunks {
				if n, err := hold.Write(chunk); err != nil || n != len(chunk) {
					t.Fatalf("%s/%s: write: %d %v", tc.name, cut, n, err)
				}
			}
			before := len(w.body)
			e := hold.Err()
			if err := hold.Close(); err != nil {
				t.Fatalf("%s/%s: close: %v", tc.name, cut, err)
			}
			switch {
			case before != tc.committed:
				t.Errorf("%s/%s: %d bytes let through before Close, want %d", tc.name, cut, before, tc.committed)
			case tc.err != "":
				if e == nil || e.Message != tc.err || e.Type != "overloaded_error" || e.Status != 529 || w.Committed() {
					t.Errorf("%s/%s: err %+v, committed %v", tc.name, cut, e, w.Committed())
				}
			case e != nil || w.commits != 1 || string(w.body) != tc.answer:
				t.Errorf("%s/%s: err %v, %d commits, answer:\n%s", tc.name, cut, e, w.commits, w.body)
			}
		}
	}
}

// Every built-in protocol that streams has its content and error events
// told apart; the error comes back in the protocol's own shape.
func TestHoldKnowsTheBuiltinProtocols(t *testing.T) {
	data := func(s string) string { return "data: " + s + "\n\n" }
	for _, tc := range []struct {
		protocol, content, failure string
		status                     int
		body                       string
	}{
		{"openai.chat",
			data(`{"id":"c1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}]}`),
			data(`{"error":{"message":"busy","type":"server_error","code":503}}`),
			503, `{"error":{"code":null,"message":"busy","type":"server_error"}}`},
		{"openai.responses",
			sse("response.created", `{"type":"response.created","response":{"id":"resp_1","model":"m","status":"in_progress"}}`) +
				sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`) +
				sse("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hi"}`),
			// An error event carries no status: the one its type stands for,
			// its code as the client would have read it, and the OpenAI
			// type of that status.
			sse("error", `{"type":"error","code":"rate_limit_exceeded","message":"busy"}`),
			429, `{"error":{"code":"rate_limit_exceeded","message":"busy","type":"rate_limit_error"}}`},
		{"gemini.stream_generate",
			data(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}],"modelVersion":"m"}`),
			data(`{"error":{"code":429,"message":"busy","status":"RESOURCE_EXHAUSTED"}}`),
			429, `{"error":{"code":429,"message":"busy","status":"RESOURCE_EXHAUSTED"}}`},
	} {
		w := &recorded{}
		hold := pluginsdk.HoldUntilContent(tc.protocol, w)
		if _, err := hold.Write([]byte(tc.content)); err != nil || hold.Err() != nil || string(w.body) != tc.content {
			t.Errorf("%s: content not let through: %v %v %q", tc.protocol, err, hold.Err(), w.body)
		}
		w = &recorded{}
		hold = pluginsdk.HoldUntilContent(tc.protocol, w)
		_, _ = hold.Write([]byte(tc.failure + tc.content))
		e := hold.Err()
		if e == nil || w.Committed() || e.Message != "busy" || e.Status != tc.status || tc.body != "" && string(e.Body) != tc.body {
			t.Errorf("%s: error %+v body %s, committed %v", tc.protocol, e, bodyOf(e), w.Committed())
		}
	}
}

func bodyOf(e *pluginsdk.StreamError) string {
	if e == nil {
		return ""
	}
	return string(e.Body)
}

// A protocol that is not built in has no events the SDK knows: its answer
// goes through from the first byte.
func TestHoldLetsOtherProtocolsThrough(t *testing.T) {
	w := &recorded{}
	hold := pluginsdk.HoldUntilContent("acme.chat", w)
	if _, err := hold.Write([]byte("a")); err != nil || string(w.body) != "a" || hold.Err() != nil || hold.Close() != nil || w.commits != 1 {
		t.Fatalf("passthrough: %q %v, %d commits", w.body, err, w.commits)
	}
}
