package convert

import "testing"

// The anthropic.messages <- gemini stream reports its head: no content and
// no failure before the first part, content from the first text or
// thought part, and at the end a retryable failure of a reply Gemini
// ended without one.
func TestHeadReporter(t *testing.T) {
	conv, ok := Default().Resolve("anthropic.messages", "gemini.stream_generate")
	if !ok {
		t.Fatal("no anthropic.messages -> gemini.stream_generate")
	}
	bound, _, err := conv.Prepare([]byte(`{"model":"gemini-2.5-pro","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		Options{Model: "gemini-2.5-pro", Stream: true})
	if err != nil {
		t.Fatal(err)
	}
	usage := `{"usageMetadata":{"promptTokenCount":10,"totalTokenCount":10},"responseId":"r"}`
	for _, c := range []struct {
		name     string
		events   []string
		flush    bool
		answered bool
		failed   bool
	}{
		{"usage only", []string{usage}, false, false, false},
		{"text", []string{usage, `{"candidates":[{"content":{"role":"model","parts":[{"text":"a"}]}}]}`}, false, true, false},
		{"thought", []string{`{"candidates":[{"content":{"role":"model","parts":[{"text":"a","thought":true}]}}]}`}, false, true, false},
		{"malformed", []string{`{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}]}`}, true, false, true},
		{"empty", []string{`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"STOP"}]}`}, true, false, true},
		{"cut", []string{usage}, true, false, true},
	} {
		h, ok := bound.NewStream().(HeadReporter)
		if !ok {
			t.Fatal("not a HeadReporter")
		}
		sc := h.(StreamConverter)
		for _, d := range c.events {
			if _, err := sc.Event(Event{Data: []byte(d)}); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		if c.flush {
			_, _ = sc.Flush()
		}
		f := h.Failed()
		if h.Answered() != c.answered || (f != nil) != c.failed || f != nil && !f.Retryable {
			t.Errorf("%s: answered %v failed %+v", c.name, h.Answered(), f)
		}
	}
}
