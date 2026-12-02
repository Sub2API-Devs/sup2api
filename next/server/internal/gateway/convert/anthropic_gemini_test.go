package convert

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
)

// Anthropic clients served by Gemini through the direct pair: the reply
// side (geminiReader + anthropicWriter).

func agBound(t *testing.T, to string) Converter {
	t.Helper()
	c, ok := Default().Resolve("anthropic.messages", to)
	if !ok {
		t.Fatalf("no converter anthropic.messages -> %s", to)
	}
	if hops := Hops(c); len(hops) != 2 {
		t.Fatalf("anthropic.messages -> %s is composed: %v", to, hops)
	}
	body := `{"model":"gemini-2.5-flash","max_tokens":256,"messages":[{"role":"user","content":"hi"}]}`
	bound, _, err := c.Prepare([]byte(body), Options{Model: "gemini-2.5-flash", Stream: to == "gemini.stream_generate"})
	if err != nil {
		t.Fatal(err)
	}
	return bound
}

// agStream runs Gemini SSE data payloads through the stream converter.
func agStream(t *testing.T, chunks ...string) (string, error) {
	t.Helper()
	var sse strings.Builder
	for _, c := range chunks {
		sse.WriteString("data: " + c + "\n\n")
	}
	out, err := runStream(agBound(t, "gemini.stream_generate"), parseSSE([]byte(sse.String())))
	if errors.As(err, new(*StreamError)) {
		// the stream ended with an error event, written: agStreamErr tells
		err = nil
	}
	return string(out), err
}

// agStreamErr is the error a stream's Flush returned with its events.
func agStreamErr(t *testing.T, chunks ...string) error {
	t.Helper()
	var sse strings.Builder
	for _, c := range chunks {
		sse.WriteString("data: " + c + "\n\n")
	}
	_, err := runStream(agBound(t, "gemini.stream_generate"), parseSSE([]byte(sse.String())))
	return err
}

func agJSON(t *testing.T, body string) ([]byte, error) {
	t.Helper()
	return agBound(t, "gemini.generate").Response([]byte(body))
}

// agEvents returns the event names of a stream in order.
func agEvents(out string) []string {
	var names []string
	for _, ev := range parseSSE([]byte(out)) {
		names = append(names, ev.Name)
	}
	return names
}

func agErrorType(t *testing.T, out string) string {
	t.Helper()
	evs := parseSSE([]byte(out))
	if len(evs) == 0 || evs[len(evs)-1].Name != "error" {
		t.Fatalf("stream does not end with an error event:\n%s", out)
	}
	var e struct {
		Error struct{ Type string } `json:"error"`
	}
	if err := json.Unmarshal(evs[len(evs)-1].Data, &e); err != nil {
		t.Fatal(err)
	}
	return e.Error.Type
}

const agText = `{"candidates":[{"content":{"parts":[{"text":"Hi"}],"role":"model"},"index":0}],"responseId":"r1"}`

func TestAnthropicGeminiIsDirect(t *testing.T) {
	for _, to := range []string{"gemini.generate", "gemini.stream_generate"} {
		agBound(t, to)
	}
}

// A mid-stream error keeps its HTTP code: the Anthropic type follows it,
// else the RPC status name.
func TestAnthropicGeminiMidstreamErrorType(t *testing.T) {
	for _, c := range []struct{ code, status, want string }{
		{"400", "INVALID_ARGUMENT", "invalid_request_error"},
		{"401", "UNAUTHENTICATED", "authentication_error"},
		{"403", "PERMISSION_DENIED", "permission_error"},
		{"404", "NOT_FOUND", "not_found_error"},
		{"413", "", "request_too_large"},
		{"429", "RESOURCE_EXHAUSTED", "rate_limit_error"},
		{"500", "INTERNAL", "api_error"},
		{"503", "UNAVAILABLE", "overloaded_error"},
		{"529", "", "overloaded_error"},
		{`"UNAVAILABLE"`, "", "overloaded_error"},
		{"0", "RESOURCE_EXHAUSTED", "rate_limit_error"},
		{"504", "DEADLINE_EXCEEDED", "api_error"},
	} {
		out, err := agStream(t, agText, `{"error":{"code":`+c.code+`,"message":"boom","status":"`+c.status+`"}}`)
		if err != nil {
			t.Fatal(err)
		}
		if got := agErrorType(t, out); got != c.want {
			t.Errorf("code %s status %s: type %s, want %s", c.code, c.status, got, c.want)
		}
	}
}

// finishReason -> stop_reason, or a retryable error.
func TestAnthropicGeminiFinishReasons(t *testing.T) {
	for _, c := range []struct{ reason, want string }{
		{"STOP", "end_turn"},
		{"OTHER", "end_turn"},
		{"FINISH_REASON_UNSPECIFIED", "end_turn"},
		{"MAX_TOKENS", "max_tokens"},
		{"SAFETY", "refusal"},
		{"RECITATION", "refusal"},
		{"BLOCKLIST", "refusal"},
		{"PROHIBITED_CONTENT", "refusal"},
		{"SPII", "refusal"},
		{"IMAGE_SAFETY", "refusal"},
		{"LANGUAGE", "refusal"},
		{"MALFORMED_FUNCTION_CALL", "error"},
		{"UNEXPECTED_TOOL_CALL", "error"},
		{"TOO_MANY_TOOL_CALLS", "error"},
		{"MISSING_THOUGHT_SIGNATURE", "error"},
	} {
		end := `{"candidates":[{"content":{"parts":[{"text":"Hi"}],"role":"model"},"finishReason":"` + c.reason +
			`","index":0}],"responseId":"r1"}`
		out, err := agStream(t, end)
		if err != nil {
			t.Fatal(err)
		}
		if c.want == "error" {
			// Text was written already: the client has part of a reply.
			if got := agErrorType(t, out); got != "api_error" {
				t.Errorf("%s after content: %s, want api_error", c.reason, got)
			}
			if strings.Contains(out, "message_stop") {
				t.Errorf("%s: a failed reply must not stop normally:\n%s", c.reason, out)
			}
		} else if !strings.Contains(out, `"stop_reason":"`+c.want+`"`) {
			t.Errorf("%s: want stop_reason %s:\n%s", c.reason, c.want, out)
		}
		js, err := agJSON(t, end)
		switch {
		case c.want == "error":
			var re *RetryableError
			if !errors.As(err, &re) || re.Status != 502 {
				t.Errorf("%s JSON: want *RetryableError 502, got %v", c.reason, err)
			}
		case err != nil:
			t.Errorf("%s JSON: %v", c.reason, err)
		case !strings.Contains(string(js), `"stop_reason":"`+c.want+`"`):
			t.Errorf("%s JSON: want stop_reason %s: %s", c.reason, c.want, js)
		}
	}
}

// A tool failure, or a reply with nothing to show, before any content is a
// retryable overload; reasoning alone is no answer.
func TestAnthropicGeminiRetryableBeforeContent(t *testing.T) {
	for name, chunks := range map[string][]string{
		"malformed":    {`{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL","index":0}],"usageMetadata":{"promptTokenCount":10,"totalTokenCount":10},"responseId":"r1"}`},
		"empty stop":   {`{"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"finishReason":"STOP","index":0}],"responseId":"r1"}`},
		"empty other":  {`{"candidates":[{"finishReason":"OTHER","index":0}],"responseId":"r1"}`},
		"usage only":   {`{"candidates":[{"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":3,"totalTokenCount":3}}`},
		"thought only": {`{"candidates":[{"content":{"parts":[{"text":"hmm","thought":true}],"role":"model"},"finishReason":"STOP","index":0}],"responseId":"r1"}`},
	} {
		out, err := agStream(t, chunks...)
		if err != nil {
			t.Fatal(name, err)
		}
		want := "overloaded_error"
		if name == "thought only" {
			want = "api_error" // the thinking block was written
		}
		if got := agErrorType(t, out); got != want {
			t.Errorf("%s: %s, want %s:\n%s", name, got, want, out)
		}
		if _, err := agJSON(t, chunks[0]); !errors.As(err, new(*RetryableError)) {
			t.Errorf("%s JSON: want *RetryableError, got %v", name, err)
		}
	}
	// A tool call is an answer.
	out, _ := agStream(t, `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"run","args":{}}}],"role":"model"},"finishReason":"STOP","index":0}],"responseId":"r1"}`)
	if !strings.Contains(out, `"stop_reason":"tool_use"`) {
		t.Errorf("a tool call only reply is tool_use:\n%s", out)
	}
	// A blocked prompt is a refusal, not an empty reply.
	out, _ = agStream(t, `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"promptTokenCount":3,"totalTokenCount":3}}`)
	if !strings.Contains(out, `"stop_reason":"refusal"`) {
		t.Errorf("blocked prompt is a refusal:\n%s", out)
	}
	if !strings.Contains(out, `"text":"Request blocked by upstream safety filter (blockReason: PROHIBITED_CONTENT)"`) {
		t.Errorf("blocked prompt says why:\n%s", out)
	}
	js, err := agJSON(t, `{"promptFeedback":{"blockReason":"SAFETY"}}`)
	if err != nil || !strings.Contains(string(js), `"stop_reason":"refusal"`) ||
		!strings.Contains(string(js), `"text":"Request blocked by upstream safety filter (blockReason: SAFETY)"`) {
		t.Errorf("blocked prompt JSON: %s %v", js, err)
	}
	// A safety stop without content says why; with content it adds nothing.
	empty := `{"candidates":[{"finishReason":"SAFETY","index":0}],"responseId":"r1"}`
	js, err = agJSON(t, empty)
	if err != nil || !strings.Contains(string(js), `"text":"Response blocked by upstream safety filter (finishReason: SAFETY)"`) {
		t.Errorf("safety stop JSON: %s %v", js, err)
	}
	out, _ = agStream(t, empty)
	if !strings.Contains(out, `(finishReason: SAFETY)`) || !strings.Contains(out, `"stop_reason":"refusal"`) {
		t.Errorf("safety stop stream:\n%s", out)
	}
	out, _ = agStream(t, `{"candidates":[{"content":{"parts":[{"text":"Hi"}],"role":"model"},"finishReason":"SAFETY","index":0}],"responseId":"r1"}`)
	if strings.Contains(out, "safety filter") {
		t.Errorf("a safety stop after content adds text:\n%s", out)
	}
}

// A stream cut before its finish, or empty, ends with an error event; an
// empty one starts the message first.
func TestAnthropicGeminiTruncatedStream(t *testing.T) {
	out, err := agStream(t, agText)
	if err != nil {
		t.Fatal(err)
	}
	if got := agErrorType(t, out); got != "api_error" || strings.Contains(out, "message_stop") {
		t.Errorf("cut stream after content: %s\n%s", got, out)
	}
	out, err = agStream(t)
	if err != nil {
		t.Fatal(err)
	}
	if names := strings.Join(agEvents(out), ","); names != "message_start,error" {
		t.Errorf("empty stream events %s", names)
	}
	if got := agErrorType(t, out); got != "overloaded_error" {
		t.Errorf("empty stream: %s", got)
	}
	// Only a start, no content.
	out, _ = agStream(t, `{"candidates":[{"content":{"parts":[],"role":"model"},"index":0}],"usageMetadata":{"promptTokenCount":4,"totalTokenCount":4},"responseId":"r1"}`)
	if got := agErrorType(t, out); got != "overloaded_error" {
		t.Errorf("stream cut before content: %s", got)
	}
}

// message_start carries the usage of the first chunk, cache reads apart;
// message_delta the final usage, thoughts in the output, also when only a
// trailing chunk carries it.
func TestAnthropicGeminiUsage(t *testing.T) {
	out, err := agStream(t,
		`{"candidates":[{"content":{"parts":[{"text":"Hi"}],"role":"model"},"index":0}],"usageMetadata":{"promptTokenCount":1234,"cachedContentTokenCount":1000,"candidatesTokenCount":1,"totalTokenCount":1235},"responseId":"r1"}`,
		`{"candidates":[{"content":{"parts":[{"text":"!"}],"role":"model"},"finishReason":"STOP","index":0}],"responseId":"r1"}`,
		`{"usageMetadata":{"promptTokenCount":1234,"cachedContentTokenCount":1000,"candidatesTokenCount":2,"thoughtsTokenCount":30,"totalTokenCount":1266},"responseId":"r1"}`)
	if err != nil {
		t.Fatal(err)
	}
	evs := parseSSE([]byte(out))
	if evs[0].Name != "message_start" || !strings.Contains(string(evs[0].Data), `"cache_read_input_tokens":1000,"input_tokens":234`) {
		t.Errorf("message_start usage: %s", evs[0].Data)
	}
	var delta string
	for _, ev := range evs {
		if ev.Name == "message_delta" {
			delta = string(ev.Data)
		}
	}
	if !strings.Contains(delta, `"usage":{"cache_creation_input_tokens":0,"cache_read_input_tokens":1000,"input_tokens":234,"output_tokens":32}`) {
		t.Errorf("message_delta usage: %s", delta)
	}
	if !strings.HasSuffix(strings.Join(agEvents(out), ","), "message_delta,message_stop") {
		t.Errorf("stream end: %v", agEvents(out))
	}
}

// Text, thinking and tool calls keep their order and indexes; a call
// without arguments has {}.
func TestAnthropicGeminiInterleaving(t *testing.T) {
	out, err := agStream(t,
		`{"candidates":[{"content":{"parts":[{"text":"think","thought":true},{"text":"Let me look."}],"role":"model"},"index":0}],"responseId":"r1"}`,
		`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"ls"},"thoughtSignature":"SIG"},{"functionCall":{"name":"cat","args":{"f":"a"}}}],"role":"model"},"index":0}],"responseId":"r1"}`,
		`{"candidates":[{"content":{"parts":[{"text":"more","thought":true},{"text":"Done."}],"role":"model"},"finishReason":"STOP","index":0}],"responseId":"r1"}`)
	if err != nil {
		t.Fatal(err)
	}
	type ev struct {
		Index        int
		ContentBlock struct{ Type, Name string } `json:"content_block"`
		Delta        struct {
			Type        string
			PartialJSON string `json:"partial_json"`
		}
	}
	var starts []string
	args := map[int]string{}
	for i, e := range parseSSE([]byte(out)) {
		var x ev
		_ = json.Unmarshal(e.Data, &x)
		switch e.Name {
		case "content_block_start":
			if x.Index != len(starts) {
				t.Errorf("event %d: block index %d, want %d", i, x.Index, len(starts))
			}
			starts = append(starts, x.ContentBlock.Type+":"+x.ContentBlock.Name)
		case "content_block_delta":
			if x.Index != len(starts)-1 {
				t.Errorf("event %d: delta for block %d, open %d", i, x.Index, len(starts)-1)
			}
			args[x.Index] += x.Delta.PartialJSON
		}
	}
	want := "thinking:,text:,tool_use:ls,tool_use:cat,thinking:,text:"
	if got := strings.Join(starts, ","); got != want {
		t.Errorf("blocks %s, want %s", got, want)
	}
	if args[2] != "{}" || args[3] != `{"f":"a"}` {
		t.Errorf("tool arguments %q %q", args[2], args[3])
	}
	if !strings.Contains(out, `"stop_reason":"tool_use"`) {
		t.Errorf("want tool_use:\n%s", out)
	}
}

// Calls without an id get ids unique across replies without a responseId,
// stable within one reply when it has one.
func TestAnthropicGeminiSynthCallIDs(t *testing.T) {
	call := `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"bash","args":{"cmd":"ls"}}}],"role":"model"},"finishReason":"STOP","index":0}]}`
	idOf := func(body string) string {
		out, err := agStream(t, body)
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`"id":"(call_[0-9a-f]+)"`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("no call id:\n%s", out)
		}
		return m[1]
	}
	if a, b := idOf(call), idOf(call); a == b {
		t.Errorf("two replies without responseId share call id %s", a)
	}
	withID := strings.Replace(call, `]}`, `],"responseId":"r9"}`, 1)
	if got := idOf(withID); got != synthCallID("r9", 0) {
		t.Errorf("call id %s, want %s", got, synthCallID("r9", 0))
	}
}

// The part signatures reach the IR (for a later round trip) but never the
// client.
func TestGeminiReaderKeepsSignatures(t *testing.T) {
	r := newGeminiReader(respOpts{})
	m, err := r.JSON([]byte(`{"candidates":[{"content":{"parts":[{"text":"plan","thought":true,"thoughtSignature":"S1"},` +
		`{"text":"ok","thoughtSignature":"S2"},{"functionCall":{"name":"f","args":{}},"thoughtSignature":"S3"}],"role":"model"},"finishReason":"STOP"}],"responseId":"r"}`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range m.Blocks {
		got = append(got, b.Signature)
	}
	if strings.Join(got, ",") != "S1,S2,S3" {
		t.Errorf("signatures %v", got)
	}
	out, _ := agStream(t, `{"candidates":[{"content":{"parts":[{"text":"plan","thought":true,"thoughtSignature":"SIGX"},{"text":"ok"}],"role":"model"},"finishReason":"STOP","index":0}],"responseId":"r1"}`)
	if strings.Contains(out, "SIGX") {
		t.Errorf("a signature reached the client:\n%s", out)
	}
}

// A stream that ended with an error event (an upstream error, a retryable
// failure, a cut) flushes a *StreamError beside its events, for the gateway
// to record the request failed; a finished one flushes none.
func TestAnthropicGeminiStreamError(t *testing.T) {
	for name, c := range map[string]struct {
		chunks    []string
		retryable bool
		status    int
	}{
		"midstream": {[]string{agText, `{"error":{"code":503,"message":"boom","status":"UNAVAILABLE"}}`}, false, 503},
		"malformed": {[]string{`{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL","index":0}],"responseId":"r1"}`}, true, 502},
		"empty":     {[]string{`{"candidates":[{"finishReason":"STOP","index":0}],"responseId":"r1"}`}, true, 502},
		"cut":       {[]string{agText}, true, 0},
		"no events": {nil, true, 0},
	} {
		var se *StreamError
		if err := agStreamErr(t, c.chunks...); !errors.As(err, &se) || se.Retryable != c.retryable || se.Status != c.status {
			t.Errorf("%s: %v (%+v)", name, err, se)
		}
	}
	end := `{"candidates":[{"content":{"parts":[{"text":"Hi"}],"role":"model"},"finishReason":"STOP","index":0}],"responseId":"r1"}`
	if err := agStreamErr(t, end); err != nil {
		t.Errorf("a finished stream: %v", err)
	}
}
