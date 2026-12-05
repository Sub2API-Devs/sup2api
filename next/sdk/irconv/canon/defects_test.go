package canon

import (
	"errors"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// Regression tests of the defects found by the survey of thread 26 (t2,
// .project-files/thread25-full/defects.md), one per defect number. Each
// failed before its fix.

const (
	pGemini = "gemini.generate"
)

// defectReply converts an upstream reply for the client of a pair, JSON or
// SSE, and returns what the client gets.
func defectReply(t *testing.T, from, to, request, upstream string, stream bool) (string, []Loss, error) {
	t.Helper()
	p, ok := assembled(from, to)
	if !ok {
		t.Fatalf("no pair %s -> %s", from, to)
	}
	bound, _, err := p.Prepare([]byte(request), Options{Model: "m", Stream: stream})
	if err != nil {
		t.Fatal(err)
	}
	if !stream {
		out, err := bound.Response([]byte(upstream))
		return string(out), Losses(bound), err
	}
	out, err := runStream(bound, parseSSE([]byte(upstream)))
	return string(out), Losses(bound), err
}

const (
	defChatReq      = `{"model": "m", "messages": [{"role": "user", "content": "hi"}]}`
	defResponsesReq = `{"model": "m", "input": "hi"}`
	defAnthropicReq = `{"model": "m", "max_tokens": 100, "messages": [{"role": "user", "content": "hi"}]}`
	defGeminiReq    = `{"contents": [{"role": "user", "parts": [{"text": "hi"}]}]}`
)

// D1: an OpenAI chat upstream gets max_completion_tokens whoever the
// client is (reasoning models refuse max_tokens).
func TestDefectD1MaxCompletionTokens(t *testing.T) {
	j, _, _ := mustConvert(t, pAnthropic, pChat, defAnthropicReq, Options{})
	expectJSON(t, j, map[string]string{"max_completion_tokens": "100", "!max_tokens": ""})
	j, _, _ = mustConvert(t, pGemini, pChat, `{"generationConfig": {"maxOutputTokens": 50}, "contents": [{"role": "user", "parts": [{"text": "hi"}]}]}`, Options{Model: "m"})
	expectJSON(t, j, map[string]string{"max_completion_tokens": "50", "!max_tokens": ""})
}

// D2: Anthropic takes temperature or top_p, not both.
func TestDefectD2TemperatureAndTopP(t *testing.T) {
	j, _, lost := mustConvert(t, pChat, pAnthropic, `{"model": "m", "temperature": 0.7, "top_p": 0.9, "messages": [{"role": "user", "content": "hi"}]}`, Options{})
	expectJSON(t, j, map[string]string{"temperature": "0.7", "!top_p": ""})
	expectLosses(t, lost, "other:top_p")
	j, _, lost = mustConvert(t, pChat, pAnthropic, `{"model": "m", "top_p": 0.9, "messages": [{"role": "user", "content": "hi"}]}`, Options{})
	expectJSON(t, j, map[string]string{"top_p": "0.9"})
	expectLosses(t, lost)
}

// D3: an Anthropic schema is strict for OpenAI only when OpenAI's strict
// mode can take it (every property required, no additional properties).
func TestDefectD3StrictOnlyWhenItFits(t *testing.T) {
	loose := `{"model": "m", "max_tokens": 100, "messages": [{"role": "user", "content": "hi"}], "output_config": {"format": {"type": "json_schema",
		"schema": {"type": "object", "properties": {"a": {"type": "string"}, "b": {"type": "integer"}}, "required": ["a"], "additionalProperties": false}}}}`
	for _, to := range []string{pChat, pResponses} {
		j, _, lost := mustConvert(t, pAnthropic, to, loose, Options{})
		if s := j.Get("response_format.json_schema.strict|text.format.strict").String(); j.Get("response_format.json_schema.strict").Bool() || j.Get("text.format.strict").Bool() {
			t.Errorf("%s: strict %s\n%s", to, s, j.Raw)
		}
		expectLosses(t, lost, "other:output_config.format.strict")
	}
	tight := strings.Replace(loose, `"required": ["a"]`, `"required": ["a", "b"]`, 1)
	j, _, lost := mustConvert(t, pAnthropic, pChat, tight, Options{})
	expectJSON(t, j, map[string]string{"response_format.json_schema.strict": "true"})
	expectLosses(t, lost)
}

// D4: Anthropic structured outputs want additionalProperties false on every
// object.
func TestDefectD4AnthropicClosedObjects(t *testing.T) {
	j, _, _ := mustConvert(t, pChat, pAnthropic, `{"model": "m", "messages": [{"role": "user", "content": "hi"}], "response_format": {"type": "json_schema", "json_schema": {"name": "p", "strict": true,
		"schema": {"type": "object", "properties": {"o": {"type": "object", "properties": {"x": {"type": "number"}}}, "l": {"type": "array", "items": {"type": "object", "properties": {}}}}}}}}`, Options{})
	expectJSON(t, j, map[string]string{
		"output_config.format.schema.additionalProperties":                    "false",
		"output_config.format.schema.properties.o.additionalProperties":       "false",
		"output_config.format.schema.properties.l.items.additionalProperties": "false",
	})
}

// D5: json_object to OpenAI needs the word json in the conversation.
func TestDefectD5JSONWord(t *testing.T) {
	body := `{"generationConfig": {"responseMimeType": "application/json"}, "contents": [{"role": "user", "parts": [{"text": "List two colors."}]}]}`
	j, _, lost := mustConvert(t, pGemini, pChat, body, Options{Model: "m"})
	if !strings.Contains(strings.ToLower(j.Get("messages").Raw), "json") {
		t.Errorf("chat: no json in the messages: %s", j.Raw)
	}
	expectLosses(t, lost)
	j, _, _ = mustConvert(t, pGemini, pResponses, body, Options{Model: "m"})
	if !strings.Contains(strings.ToLower(j.Get("input").Raw), "json") {
		t.Errorf("responses: no json in the input: %s", j.Raw)
	}
	// Said by the client already: nothing is added.
	j, _, _ = mustConvert(t, pChat, pResponses, `{"model": "m", "response_format": {"type": "json_object"}, "messages": [{"role": "user", "content": "Two colors as JSON."}]}`, Options{})
	expectJSON(t, j, map[string]string{"input.#": "1"})
}

// D6: Gemini takes allowedFunctionNames with ANY or VALIDATED, not AUTO.
func TestDefectD6AllowedAuto(t *testing.T) {
	j, _, _ := mustConvert(t, pResponses, pGemini, `{"model": "m", "input": "hi", "tools": [{"type": "function", "name": "f"}, {"type": "function", "name": "g"}],
		"tool_choice": {"type": "allowed_tools", "mode": "auto", "tools": [{"type": "function", "name": "g"}]}}`, Options{})
	expectJSON(t, j, map[string]string{"toolConfig.functionCallingConfig.mode": "VALIDATED", "toolConfig.functionCallingConfig.allowedFunctionNames.0": "g"})
}

// D7: an empty first user message does not leave the conversation opening
// with the assistant.
func TestDefectD7EmptyFirstUser(t *testing.T) {
	body := `{"model": "m", "messages": [{"role": "user", "content": ""}, {"role": "assistant", "content": "ok"}, {"role": "user", "content": "real"}]}`
	j, _, _ := mustConvert(t, pChat, pAnthropic, body, Options{})
	expectJSON(t, j, map[string]string{"messages.0.role": "user"})
	j, _, _ = mustConvert(t, pChat, pGemini, body, Options{UpstreamModel: "gemini-2.5-flash"})
	expectJSON(t, j, map[string]string{"contents.0.role": "user"})
	// Whitespace is no text for Anthropic either.
	j, _, _ = mustConvert(t, pChat, pAnthropic, strings.Replace(body, `"content": ""`, `"content": "   "`, 1), Options{})
	expectJSON(t, j, map[string]string{"messages.0.role": "user"})
	if strings.TrimSpace(j.Get("messages.0.content.0.text").String()) == "" {
		t.Errorf("whitespace text sent: %s", j.Raw)
	}
}

// D8: tool names that break the target's rules are renamed, consistently,
// and the reply gives the client's names back.
func TestDefectD8ToolNames(t *testing.T) {
	body := `{"contents": [{"role": "user", "parts": [{"text": "hi"}]}, {"role": "model", "parts": [{"functionCall": {"name": "mcp.weather:get", "args": {}}}]},
		{"role": "user", "parts": [{"functionResponse": {"name": "mcp.weather:get", "response": {"output": "18C"}}}]}],
		"tools": [{"functionDeclarations": [{"name": "mcp.weather:get"}]}], "toolConfig": {"functionCallingConfig": {"mode": "ANY", "allowedFunctionNames": ["mcp.weather:get"]}}}`
	for _, to := range []string{pChat, pResponses, pAnthropic} {
		j, _, _ := mustConvert(t, pGemini, to, body, Options{Model: "m"})
		raw := j.Raw
		if strings.Contains(raw, "mcp.weather:get") {
			t.Errorf("%s: the name went upstream as it is: %s", to, raw)
		}
	}
	// The reply's call comes back under the client's name.
	reply := `{"id": "msg", "type": "message", "role": "assistant", "model": "c", "content": [{"type": "tool_use", "id": "t1", "name": "mcp_weather_get", "input": {}}],
		"stop_reason": "tool_use", "usage": {"input_tokens": 1, "output_tokens": 1}}`
	p, _ := assembled(pGemini, pAnthropic)
	bound, up, err := p.Prepare([]byte(body), Options{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	name := gjson.GetBytes(up, "tools.0.name").String()
	out, err := bound.Response([]byte(strings.Replace(reply, "mcp_weather_get", name, 1)))
	if err != nil || gjson.GetBytes(out, "candidates.0.content.parts.0.functionCall.name").String() != "mcp.weather:get" {
		t.Errorf("reply %s (%v), upstream name %q", out, err, name)
	}
	// Too long, and a leading digit for Gemini.
	long := strings.Repeat("a", 70)
	j, _, _ := mustConvert(t, pAnthropic, pChat, `{"model": "m", "max_tokens": 10, "messages": [{"role": "user", "content": "hi"}], "tools": [{"name": "`+long+`", "input_schema": {"type": "object"}}]}`, Options{})
	if n := j.Get("tools.0.function.name").String(); len(n) > 64 {
		t.Errorf("name of %d characters", len(n))
	}
	j, _, _ = mustConvert(t, pChat, pGemini, `{"model": "m", "messages": [{"role": "user", "content": "hi"}], "tools": [{"type": "function", "function": {"name": "1st-tool"}}]}`, Options{UpstreamModel: "gemini-2.5-flash"})
	if n := j.Get("tools.0.functionDeclarations.0.name").String(); n == "1st-tool" || n == "" {
		t.Errorf("gemini name %q", n)
	}
}

// D9: an image in a model turn has no place in an assistant message of
// responses or Anthropic: it is left out as an image loss.
func TestDefectD9AssistantImage(t *testing.T) {
	body := `{"contents": [{"role": "user", "parts": [{"text": "draw"}]}, {"role": "model", "parts": [{"text": "here"}, {"inlineData": {"mimeType": "image/png", "data": "iVBORw0KGgo="}}]},
		{"role": "user", "parts": [{"text": "again"}]}]}`
	for _, to := range []string{pResponses, pAnthropic} {
		j, _, lost := mustConvert(t, pGemini, to, body, Options{Model: "m"})
		if strings.Contains(j.Raw, "iVBORw0KGgo=") {
			t.Errorf("%s: assistant image sent: %s", to, j.Raw)
		}
		expectLosses(t, lost, "image:contents[1].parts[1]")
	}
}

// D12: web_search_options only reaches a search model.
func TestDefectD12WebSearchOptions(t *testing.T) {
	body := `{"model": "m", "input": "hi", "tools": [{"type": "web_search"}]}`
	j, _, lost := mustConvert(t, pResponses, pChat, body, Options{UpstreamModel: "gpt-4.1"})
	expectJSON(t, j, map[string]string{"!web_search_options": ""})
	expectLosses(t, lost, "tool:tools[0]")
	j, _, lost = mustConvert(t, pResponses, pChat, body, Options{UpstreamModel: "gpt-4o-search-preview"})
	expectJSON(t, j, map[string]string{"web_search_options": "{}"})
	expectLosses(t, lost)
}

// D13: chat takes no tool_choice without tools.
func TestDefectD13ToolChoiceWithoutTools(t *testing.T) {
	j, _, lost := mustConvert(t, pResponses, pChat, `{"model": "m", "input": "hi", "tools": [], "tool_choice": "auto"}`, Options{})
	expectJSON(t, j, map[string]string{"!tool_choice": ""})
	expectLosses(t, lost)
	j, _, lost = mustConvert(t, pResponses, pChat, `{"model": "m", "input": "hi", "tool_choice": "none"}`, Options{})
	expectJSON(t, j, map[string]string{"!tool_choice": ""})
	expectLosses(t, lost)
}

// D15: OpenAI takes png, jpeg, webp and gif images.
func TestDefectD15ImageTypes(t *testing.T) {
	body := `{"contents": [{"role": "user", "parts": [{"text": "x"}, {"inlineData": {"mimeType": "image/heic", "data": "AAAA"}}, {"inlineData": {"mimeType": "image/webp", "data": "AAAA"}}]}]}`
	for _, to := range []string{pChat, pResponses} {
		j, _, lost := mustConvert(t, pGemini, to, body, Options{Model: "m"})
		if strings.Contains(j.Raw, "image/heic") || !strings.Contains(j.Raw, "image/webp") {
			t.Errorf("%s: %s", to, j.Raw)
		}
		expectLosses(t, lost, "image:contents[0].parts[1]")
	}
}

// D16: OpenAI and Anthropic structured outputs take an object at the
// root; text/x.enum is no JSON at all.
func TestDefectD16NonObjectSchema(t *testing.T) {
	enum := `{"generationConfig": {"responseMimeType": "text/x.enum", "responseSchema": {"type": "STRING", "enum": ["a", "b"]}}, "contents": [{"role": "user", "parts": [{"text": "x"}]}]}`
	arr := `{"generationConfig": {"responseMimeType": "application/json", "responseJsonSchema": {"type": "array", "items": {"type": "string"}}}, "contents": [{"role": "user", "parts": [{"text": "x"}]}]}`
	for _, to := range []string{pChat, pResponses, pAnthropic} {
		for name, body := range map[string]string{"enum": enum, "array": arr} {
			j, _, lost := mustConvert(t, pGemini, to, body, Options{Model: "m"})
			if j.Get("response_format").Exists() || j.Get("text.format").Exists() || j.Get("output_config.format").Exists() {
				t.Errorf("%s %s: structured output sent: %s", to, name, j.Raw)
			}
			if len(lost) == 0 {
				t.Errorf("%s %s: no loss", to, name)
			}
		}
	}
}

// D17: audio input goes between chat input_audio and Gemini inlineData.
func TestDefectD17Audio(t *testing.T) {
	j, _, lost := mustConvert(t, pChat, pGemini, `{"model": "m", "messages": [{"role": "user", "content": [{"type": "text", "text": "x"}, {"type": "input_audio", "input_audio": {"data": "UklGRg==", "format": "wav"}}]}]}`, Options{UpstreamModel: "gemini-2.5-flash"})
	expectJSON(t, j, map[string]string{"contents.0.parts.1.inlineData.mimeType": "audio/wav", "contents.0.parts.1.inlineData.data": "UklGRg=="})
	expectLosses(t, lost)
	j, _, lost = mustConvert(t, pGemini, pChat, `{"contents": [{"role": "user", "parts": [{"text": "x"}, {"inlineData": {"mimeType": "audio/mpeg", "data": "SUQz"}}]}]}`, Options{Model: "m"})
	expectJSON(t, j, map[string]string{"messages.0.content.1.type": "input_audio", "messages.0.content.1.input_audio.format": "mp3", "messages.0.content.1.input_audio.data": "SUQz"})
	expectLosses(t, lost)
}

// D18: the thinking budget leaves room for the answer.
func TestDefectD18BudgetLeavesAnAnswer(t *testing.T) {
	j, _, _ := mustConvert(t, pChat, pAnthropic, `{"model": "m", "max_completion_tokens": 4000, "reasoning_effort": "high", "messages": [{"role": "user", "content": "hi"}]}`, Options{})
	budget, max := j.Get("thinking.budget_tokens").Int(), j.Get("max_tokens").Int()
	if max != 4000 || budget < 1024 || max-budget < 1000 {
		t.Errorf("max_tokens %d, budget %d: %s", max, budget, j.Raw)
	}
}

// D19: a chat stream whose tool call chunks have no index starts a new call
// with each new id.
func TestDefectD19CallsWithoutIndex(t *testing.T) {
	sse := `data: {"id":"c","choices":[{"index":0,"delta":{"role":"assistant"}}]}

data: {"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]}}]}

data: {"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"id":"call_2","type":"function","function":{"name":"get_time","arguments":"{\"tz\":\"UTC\"}"}}]}}]}

data: {"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`
	out, _, err := defectReply(t, pResponses, pChat, `{"model": "m", "input": "hi", "stream": true}`, sse, true)
	if err != nil {
		t.Fatal(err)
	}
	done := ""
	for _, ev := range parseSSE([]byte(out)) {
		if gjson.GetBytes(ev.Data, "type").String() == "response.completed" {
			done = gjson.GetBytes(ev.Data, "response.output").Raw
		}
	}
	if n := gjson.Get(done, "#").Int(); n != 2 || gjson.Get(done, "1.name").String() != "get_time" || gjson.Get(done, "1.arguments").String() != `{"tz":"UTC"}` {
		t.Errorf("calls %s", done)
	}
}

// D21: a reasoning block with nothing the client can see writes no item.
func TestDefectD21NoEmptyReasoningItem(t *testing.T) {
	reply := `{"id": "msg", "type": "message", "role": "assistant", "model": "c", "content": [{"type": "redacted_thinking", "data": "RED"}, {"type": "text", "text": "hi"}],
		"stop_reason": "end_turn", "usage": {"input_tokens": 1, "output_tokens": 1}}`
	out, lost, err := defectReply(t, pResponses, pAnthropic, defResponsesReq, reply, false)
	if err != nil {
		t.Fatal(err)
	}
	if n := gjson.Get(out, "output.#").Int(); n != 1 || gjson.Get(out, "output.0.type").String() != "message" {
		t.Errorf("output %s", gjson.Get(out, "output").Raw)
	}
	if len(lost) == 0 {
		t.Error("the redacted thinking is no loss")
	}
	sse := `event: message_start
data: {"type":"message_start","message":{"id":"msg","type":"message","role":"assistant","model":"c","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"RED"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hi"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`
	out, _, err = defectReply(t, pResponses, pAnthropic, `{"model": "m", "input": "hi", "stream": true}`, sse, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, `"reasoning"`) {
		t.Errorf("stream writes a reasoning item:\n%s", out)
	}
}

// D22: an Anthropic client gets no web_search_result_location it could not
// send back (it has no encrypted_index): the citation is a response loss.
func TestDefectD22NoCitationWithoutIndex(t *testing.T) {
	reply := `{"id": "r", "object": "response", "status": "completed", "model": "c", "output": [{"type": "message", "id": "m1", "role": "assistant", "status": "completed",
		"content": [{"type": "output_text", "text": "See example.", "annotations": [{"type": "url_citation", "url": "https://example.com", "title": "Ex", "start_index": 4, "end_index": 11}]}]}],
		"usage": {"input_tokens": 1, "output_tokens": 1}}`
	out, lost, err := defectReply(t, pAnthropic, pResponses, defAnthropicReq, reply, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "web_search_result_location") || gjson.Get(out, "content.0.text").String() != "See example." {
		t.Errorf("reply %s", out)
	}
	if len(lost) == 0 {
		t.Error("the citation is no loss")
	}
}

// D26: an upstream 200 that is no reply is an upstream error, not an empty
// answer.
func TestDefectD26NoReplyIsAnError(t *testing.T) {
	for name, tc := range map[string]struct{ from, to, req, body string }{
		"chat empty":       {pResponses, pChat, defResponsesReq, ``},
		"chat error":       {pResponses, pChat, defResponsesReq, `{"error": {"message": "boom", "type": "server_error"}}`},
		"anthropic error":  {pChat, pAnthropic, defChatReq, `{"type": "error", "error": {"type": "overloaded_error", "message": "Overloaded"}}`},
		"responses error":  {pChat, pResponses, defChatReq, `{"error": {"message": "boom", "type": "server_error"}}`},
		"responses status": {pChat, pResponses, defChatReq, `{"id": "r", "output": []}`},
	} {
		_, _, err := defectReply(t, tc.from, tc.to, tc.req, tc.body, false)
		var ue *UpstreamError
		if !errors.As(err, &ue) {
			t.Errorf("%s: %v, want an upstream error", name, err)
		}
	}
}

// D28: an error event in the stream speaks the client protocol's words, as
// the same error answered over HTTP does.
func TestDefectD28StreamErrorWords(t *testing.T) {
	overloaded := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"
	out, _, _ := defectReply(t, pChat, pAnthropic, `{"model": "m", "stream": true, "messages": [{"role": "user", "content": "hi"}]}`, overloaded, true)
	if !strings.Contains(out, `{"error":{"code":null,"message":"Overloaded","type":"server_error"}}`) {
		t.Errorf("chat client:\n%s", out)
	}
	out, _, _ = defectReply(t, pGemini, pAnthropic, `{"contents": [{"role": "user", "parts": [{"text": "hi"}]}]}`, overloaded, true)
	if !strings.Contains(out, `"code":503`) || !strings.Contains(out, `"status":"UNAVAILABLE"`) {
		t.Errorf("gemini client:\n%s", out)
	}
	limited := "event: error\ndata: {\"type\":\"error\",\"code\":\"rate_limit_exceeded\",\"message\":\"slow\"}\n\n"
	out, _, _ = defectReply(t, pAnthropic, pResponses, `{"model": "m", "max_tokens": 10, "stream": true, "messages": [{"role": "user", "content": "hi"}]}`, limited, true)
	if !strings.Contains(out, `"type":"rate_limit_error"`) {
		t.Errorf("anthropic client:\n%s", out)
	}
}

// d23Stream converts a streamed upstream reply for an Anthropic client
// through the built-in sides, the writer given estimate, and returns the
// message_start and message_delta usages the client reads.
func d23Stream(t *testing.T, upstream, sse string, estimate func() int64) (start, final gjson.Result) {
	t.Helper()
	up, ok := Builtin(upstream)
	if !ok {
		t.Fatalf("no protocol %s", upstream)
	}
	client, _ := Builtin(pAnthropic)
	req, _, err := client.Inbound.Parse(t.Context(), ParseInput{Body: []byte(defAnthropicReq)})
	if err != nil {
		t.Fatal(err)
	}
	built, err := up.Outbound.Build(t.Context(), req, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := up.Outbound.NewReader(ReadOpen{Ctx: t.Context(), Stream: true, Built: built})
	if err != nil {
		t.Fatal(err)
	}
	w, err := client.Inbound.NewWriter(WriteOpen{Ctx: t.Context(), Stream: true, Request: req, InputEstimate: estimate})
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	ds, err := r.Feed([]byte(sse))
	if err != nil {
		t.Fatal(err)
	}
	b, err := w.Write(ds)
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, b...)
	if ds, err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if b, err = w.Write(ds); err != nil {
		t.Fatal(err)
	}
	out = append(out, b...)
	if b, err = w.Close(); err != nil {
		t.Fatal(err)
	}
	out = append(out, b...)
	for _, line := range strings.Split(string(out), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		switch e := gjson.Parse(data); e.Get("type").String() {
		case "message_start":
			start = e.Get("message.usage")
		case "message_delta":
			final = e.Get("usage")
		}
	}
	if !start.Exists() || !final.Exists() {
		t.Fatalf("no message_start or message_delta usage:\n%s", out)
	}
	return start, final
}

// D23: a chat or Gemini upstream tells its usage only at the end of the
// stream, so an Anthropic client's message_start had input_tokens 0. It
// now has the estimate the writer is given; message_delta keeps the
// upstream's final usage, and a usage the upstream told before the first
// event wins over the estimate.
func TestDefectD23MessageStartEstimate(t *testing.T) {
	chatSSE := "data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"}}]}\n\n" +
		"data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":2}}\n\n" +
		"data: [DONE]\n\n"
	geminiLate := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hi\"}]}}]}\n\n" +
		"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"!\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":2}}\n\n"
	geminiEarly := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hi\"}]}}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":1}}\n\n" +
		"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"!\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":2}}\n\n"
	calls := 0
	estimate := func() int64 { calls++; return 7 }
	for _, c := range []struct {
		name, upstream, sse string
		estimate            func() int64
		start               int64
	}{
		{"chat, no estimate", pChat, chatSSE, nil, 0},
		{"chat", pChat, chatSSE, estimate, 7},
		{"chat, estimate failed", pChat, chatSSE, func() int64 { return 0 }, 0},
		{"gemini, usage at the end", "gemini.stream_generate", geminiLate, estimate, 7},
		{"gemini, usage from the start", "gemini.stream_generate", geminiEarly, func() int64 { t.Error("estimated a known usage"); return 7 }, 11},
	} {
		t.Run(c.name, func(t *testing.T) {
			start, final := d23Stream(t, c.upstream, c.sse, c.estimate)
			if got := start.Get("input_tokens").Int(); got != c.start {
				t.Errorf("message_start input_tokens %d, want %d: %s", got, c.start, start.Raw)
			}
			if got := final.Get("input_tokens").Int(); got != 11 {
				t.Errorf("message_delta input_tokens %d, want the upstream's 11: %s", got, final.Raw)
			}
			if got := final.Get("output_tokens").Int(); got != 2 {
				t.Errorf("message_delta output_tokens %d, want 2: %s", got, final.Raw)
			}
		})
	}
	if calls != 2 {
		t.Errorf("estimate called %d times, want once per stream (2)", calls)
	}
}
