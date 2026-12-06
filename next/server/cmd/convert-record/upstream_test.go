package main

import (
	"strings"
	"testing"
)

func TestSanitize(t *testing.T) {
	in := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"EqQBCgIY\"}}\n\n" +
		"data: {\"id\":\"msg_013Zva2CMHLNnXjNJJKqJ2EF\",\"content\":[{\"type\":\"tool_use\",\"id\":\"toolu_01T1x1\"}],\"usage\":{\"input_tokens\":3}}\n\n"
	out := string(sanitizeSSE([]byte(in)))
	for _, secret := range []string{"EqQBCgIY", "013Zva2CMHLNnXjNJJKqJ2EF", "01T1x1"} {
		if strings.Contains(out, secret) {
			t.Errorf("%s left in %s", secret, out)
		}
	}
	for _, kept := range []string{"event: content_block_delta", `"signature":"` + fakeSecret, `"id":"msg_`, `"id":"toolu_`, `"input_tokens":3`} {
		if !strings.Contains(out, kept) {
			t.Errorf("%s missing in %s", kept, out)
		}
	}
	if fakeID("call_x") != fakeID("call_x") || fakeID("call_x") == fakeID("call_y") {
		t.Error("fake ids must be stable and distinct")
	}
}

func TestWithStream(t *testing.T) {
	body := []byte(`{"model":"m","stream":true,"stream_options":{"include_usage":true}}`)
	if got := string(withStream(recordEndpoints("openai.chat")[false], body, false)); got != `{"model":"m","stream":false}` {
		t.Errorf("chat json %s", got)
	}
	if got := string(withStream(recordEndpoints("anthropic.messages")[true], body, true)); got != `{"model":"m","stream":true}` {
		t.Errorf("anthropic stream %s", got)
	}
	if got := string(withStream(recordEndpoints("gemini.generate")[true], body, true)); got != string(body) {
		t.Errorf("gemini %s", got)
	}
}

// A reply of each stream mode is recorded from the endpoint of the mode.
func TestRecordEndpoints(t *testing.T) {
	for protocol, want := range map[string][2]string{
		"openai.chat":            {"chat_completions", "chat_completions"},
		"gemini.generate":        {"generate_content", "stream_generate_content"},
		"anthropic.count_tokens": {"count_tokens", ""},
	} {
		got := recordEndpoints(protocol)
		if got[false].ID != want[0] || got[true].ID != want[1] {
			t.Errorf("%s: %s, %s", protocol, got[false].ID, got[true].ID)
		}
	}
	t.Setenv("CONVERT_RECORD_GEMINI_KEY", "k")
	t.Setenv("CONVERT_RECORD_GEMINI_BASE_URL", "https://gemini.test")
	u, err := upstreamFor(recordEndpoints("gemini.generate")[true], "m")
	if err != nil || u.url != "https://gemini.test/v1beta/models/m:streamGenerateContent?alt=sse" {
		t.Errorf("url %v %v", u, err)
	}
}
