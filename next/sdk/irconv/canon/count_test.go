package canon

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// Counted reads a request off the IR: the text in order (system, each
// message's role and content, the tools), and the media, those the IR
// cannot hold included.
func TestCounted(t *testing.T) {
	for _, tc := range []struct {
		protocol, body string
		want           Counted
	}{
		{ProtocolAnthropic, `{"model":"m","system":[{"type":"text","text":"Be brief."}],
			"tools":[{"name":"get_weather","description":"Weather","input_schema":{"type":"object"}},
				{"type":"web_search_20250305","name":"web_search","user_location":{"city":"Paris"}}],
			"messages":[{"role":"user","content":[{"type":"text","text":"Hi"},{"type":"image","source":{"type":"url","url":"u"}},
				{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"x"}}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"get_weather","input":{"city": "Paris"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"18C"},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"x"}}]}]}]}`,
			Counted{Platform: PlatformAnthropic, Images: 2, Files: 1, Text: []string{"Be brief.", "user", "Hi", "assistant", "get_weather",
				`{"city":"Paris"}`, "tool", "18C", "get_weather", "Weather", `{"type":"object"}`, "web_search", `{"city":"Paris"}`}}},
		{ProtocolGemini, `{"systemInstruction":{"parts":[{"text":"Be brief."}]},"tools":[{"functionDeclarations":[{"name":"f"}]}],
			"contents":[{"role":"user","parts":[{"text":"Hi"},{"inlineData":{"mimeType":"image/png","data":"x"}},
				{"fileData":{"mimeType":"application/pdf","fileUri":"files/a"}},{"inlineData":{"mimeType":"audio/wav","data":"x"}},
				{"fileData":{"mimeType":"video/mp4","fileUri":"files/v"}}]},
			{"role":"model","parts":[{"functionCall":{"name":"f","args":{"a": 1}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":"ok"}}}]}]}`,
			Counted{Platform: PlatformGemini, Images: 1, Files: 1, Audio: 1, Video: 1,
				Text: []string{"Be brief.", "user", "Hi", "assistant", "f", `{"a":1}`, "tool", "ok", "f"}}},
		{ProtocolChat, `{"model":"m","messages":[{"role":"system","content":"S"},{"role":"user","content":"Hello"}]}`,
			Counted{Platform: PlatformOpenAI, Text: []string{"system", "S", "user", "Hello"}}},
	} {
		req, _, err := builtinProtocols[tc.protocol].Parse(context.Background(), ParseInput{Body: []byte(tc.body)})
		if err != nil {
			t.Fatalf("%s: %v", tc.protocol, err)
		}
		if got := req.Counted(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.protocol, got, tc.want)
		}
	}
}

// countConvert converts a count request of from into one of to, the way the
// core does: the inbound side of from parses, the outbound side of to
// builds for the upstream model.
func countConvert(t *testing.T, from, to, body string, params map[string]string) (string, []Loss) {
	t.Helper()
	in, _ := Builtin(from)
	out, _ := Builtin(to)
	req, lost, err := in.Inbound.Parse(context.Background(), ParseInput{Body: []byte(body), PathParams: params})
	if err != nil {
		t.Fatalf("parse %s: %v", from, err)
	}
	if req.Task != TaskCount {
		t.Fatalf("parsed task %v", req.Task)
	}
	built, err := out.Outbound.Build(context.Background(), req, BuildOptions{UpstreamModel: "upstream-model"})
	if err != nil {
		t.Fatalf("build %s: %v", to, err)
	}
	return string(built.Body), append(lost, built.Losses...)
}

// An Anthropic count request goes to Gemini wrapped in
// generateContentRequest, naming the upstream model; what does not change
// the count (max_tokens, sampling, stream) is left out without a loss.
func TestCountAnthropicToGemini(t *testing.T) {
	got, lost := countConvert(t, ProtocolAnthropicCount, ProtocolGeminiCount, `{"model":"claude-x","system":"Be brief.",
		"max_tokens":100,"temperature":0.5,"stream":false,
		"tools":[{"name":"f","description":"F","input_schema":{"type":"object"}}],
		"messages":[{"role":"user","content":"Hi"}]}`, nil)
	want := `{"generateContentRequest":{"contents":[{"role":"user","parts":[{"text":"Hi"}]}],"model":"models/upstream-model",` +
		`"systemInstruction":{"parts":[{"text":"Be brief."}]},` +
		`"tools":[{"functionDeclarations":[{"description":"F","name":"f","parametersJsonSchema":{"type":"object"}}]}]}}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if len(lost) != 0 {
		t.Errorf("losses %v", lossStrings(lost))
	}
}

// A Gemini count request (top-level contents, or generateContentRequest in
// either case) goes to Anthropic as the members count_tokens takes, the
// model the one of the path.
func TestCountGeminiToAnthropic(t *testing.T) {
	inner := `{"model":"models/gemini-x","systemInstruction":{"parts":[{"text":"Be brief."}]},
		"generationConfig":{"temperature":0.2,"maxOutputTokens":50},
		"tools":[{"functionDeclarations":[{"name":"f","description":"F","parameters":{"type":"object"}}]}],
		"contents":[{"role":"user","parts":[{"text":"Hi"}]}]}`
	want := `{"messages":[{"content":[{"text":"Hi","type":"text"}],"role":"user"}],"model":"gemini-x",` +
		`"system":[{"text":"Be brief.","type":"text"}],"tools":[{"description":"F","input_schema":{"type":"object"},"name":"f"}]}`
	params := map[string]string{ParamModel: "gemini-x"}
	for name, body := range map[string]string{
		"wrapped": `{"generateContentRequest":` + inner + `}`,
		"snake":   `{"generate_content_request":` + inner + `}`,
	} {
		got, lost := countConvert(t, ProtocolGeminiCount, ProtocolAnthropicCount, body, params)
		if got != want {
			t.Errorf("%s: got  %s\nwant %s", name, got, want)
		}
		if len(lost) != 0 {
			t.Errorf("%s: losses %v", name, lossStrings(lost))
		}
	}
	got, _ := countConvert(t, ProtocolGeminiCount, ProtocolAnthropicCount, `{"contents":[{"parts":[{"text":"Hi"}]}]}`, params)
	if want := `{"messages":[{"content":[{"text":"Hi","type":"text"}],"role":"user"}],"model":"gemini-x"}`; got != want {
		t.Errorf("top-level: got  %s\nwant %s", got, want)
	}
}

// countReply reads an upstream count reply of from and writes it for a
// client of to.
func countReply(t *testing.T, from, to, body string) ([]byte, error) {
	t.Helper()
	up, _ := Builtin(from)
	client, _ := Builtin(to)
	r, err := up.Outbound.NewReader(ReadOpen{})
	if err != nil {
		t.Fatal(err)
	}
	w, err := client.Inbound.NewWriter(WriteOpen{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Feed([]byte(body)); err != nil {
		t.Fatal(err)
	}
	ds, err := r.Close()
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(ds); err != nil {
		return nil, err
	}
	if h := w.Head(); h.Status != 200 || h.ContentType != "application/json" {
		t.Errorf("head %+v", h)
	}
	return w.Close()
}

func TestCountReplies(t *testing.T) {
	for _, tc := range []struct{ from, to, body, want string }{
		{ProtocolGeminiCount, ProtocolAnthropicCount, `{"totalTokens":96,"promptTokensDetails":[{"modality":"TEXT","tokenCount":96}]}`, `{"input_tokens":96}`},
		{ProtocolGeminiCount, ProtocolAnthropicCount, `{}`, `{"input_tokens":0}`},
		{ProtocolAnthropicCount, ProtocolGeminiCount, `{"input_tokens":458}`, `{"totalTokens":458}`},
	} {
		got, err := countReply(t, tc.from, tc.to, tc.body)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s -> %s %s: got %s (%v), want %s", tc.from, tc.to, tc.body, got, err, tc.want)
		}
	}
	for _, body := range []string{`{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`, `[]`, `{"totalTokens":"x"}`, `nope`} {
		var ue *UpstreamError
		if _, err := countReply(t, ProtocolGeminiCount, ProtocolAnthropicCount, body); !errors.As(err, &ue) {
			t.Errorf("%s: want an upstream error, got %v", body, err)
		}
	}
	// A count reply does not stream.
	p, _ := Builtin(ProtocolGeminiCount)
	r, _ := p.Outbound.NewReader(ReadOpen{Stream: true})
	if _, err := r.Feed([]byte("data: {\"totalTokens\":1}\n\n")); err == nil {
		t.Error("a count stream was read")
	}
}
