package convert

import (
	"context"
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
		{protocolAnthropic, `{"model":"m","system":[{"type":"text","text":"Be brief."}],
			"tools":[{"name":"get_weather","description":"Weather","input_schema":{"type":"object"}},
				{"type":"web_search_20250305","name":"web_search","user_location":{"city":"Paris"}}],
			"messages":[{"role":"user","content":[{"type":"text","text":"Hi"},{"type":"image","source":{"type":"url","url":"u"}},
				{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"x"}}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"get_weather","input":{"city": "Paris"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"18C"},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"x"}}]}]}]}`,
			Counted{Platform: platformAnthropic, Images: 2, Files: 1, Text: []string{"Be brief.", "user", "Hi", "assistant", "get_weather",
				`{"city":"Paris"}`, "tool", "18C", "get_weather", "Weather", `{"type":"object"}`, "web_search", `{"city":"Paris"}`}}},
		{protocolGemini, `{"systemInstruction":{"parts":[{"text":"Be brief."}]},"tools":[{"functionDeclarations":[{"name":"f"}]}],
			"contents":[{"role":"user","parts":[{"text":"Hi"},{"inlineData":{"mimeType":"image/png","data":"x"}},
				{"fileData":{"mimeType":"application/pdf","fileUri":"files/a"}},{"inlineData":{"mimeType":"audio/wav","data":"x"}},
				{"fileData":{"mimeType":"video/mp4","fileUri":"files/v"}}]},
			{"role":"model","parts":[{"functionCall":{"name":"f","args":{"a": 1}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":"ok"}}}]}]}`,
			Counted{Platform: platformGemini, Images: 1, Files: 1, Audio: 1, Video: 1,
				Text: []string{"Be brief.", "user", "Hi", "assistant", "f", `{"a":1}`, "tool", "ok", "f"}}},
		{protocolChat, `{"model":"m","messages":[{"role":"system","content":"S"},{"role":"user","content":"Hello"}]}`,
			Counted{Platform: platformOpenAI, Text: []string{"system", "S", "user", "Hello"}}},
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
