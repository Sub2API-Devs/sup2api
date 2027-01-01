package canon

import (
	"encoding/json"
	"testing"
)

// TestReasoningVisibility: an upstream is asked to show its thinking only
// when the client wants to see it. The effort goes through either way, and
// what is not asked for is no loss.
func TestReasoningVisibility(t *testing.T) {
	const (
		anthropic = `{"model":"m","max_tokens":32000,"messages":[{"role":"user","content":"hi"}],`
		gemini    = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":`
		chat      = `{"model":"m","messages":[{"role":"user","content":"hi"}],`
		responses = `{"model":"m","input":"hi",`
	)
	cases := []struct {
		name, client, body string
		// effort is what a Responses upstream is asked for, level what a
		// Gemini one is; shown whether their thinking is.
		effort, level string
		shown         bool
	}{
		{"disabled with effort", "anthropic.messages", anthropic + `"thinking":{"type":"disabled"},"output_config":{"effort":"high"}}`, "high", "high", false},
		{"effort alone", "anthropic.messages", anthropic + `"output_config":{"effort":"low"}}`, "low", "low", false},
		{"enabled", "anthropic.messages", anthropic + `"thinking":{"type":"enabled","budget_tokens":5000}}`, "medium", "medium", true},
		{"enabled with effort", "anthropic.messages", anthropic + `"thinking":{"type":"enabled","budget_tokens":5000},"output_config":{"effort":"high"}}`, "high", "high", true},
		{"adaptive", "anthropic.messages", anthropic + `"thinking":{"type":"adaptive"}}`, "medium", "medium", true},
		{"adaptive with effort", "anthropic.messages", anthropic + `"thinking":{"type":"adaptive"},"output_config":{"effort":"max"}}`, "xhigh", "high", true},
		{"level alone", "gemini.generate", gemini + `{"thinkingLevel":"HIGH"}}}`, "high", "", false},
		{"level, thoughts off", "gemini.generate", gemini + `{"thinkingLevel":"LOW","includeThoughts":false}}}`, "low", "", false},
		{"budget alone", "gemini.generate", gemini + `{"thinkingBudget":8192}}}`, "medium", "", false},
		{"budget, thoughts off", "gemini.generate", gemini + `{"thinking_budget":-1,"include_thoughts":false}}}`, "medium", "", false},
		{"level, thoughts on", "gemini.generate", gemini + `{"thinkingLevel":"HIGH","includeThoughts":true}}}`, "high", "", true},
		{"budget, thoughts on", "gemini.generate", gemini + `{"thinking_budget":1024,"include_thoughts":true}}}`, "low", "", true},
		{"chat effort", "openai.chat", chat + `"reasoning_effort":"high"}`, "high", "high", true},
		{"responses effort", "openai.responses", responses + `"reasoning":{"effort":"high"}}`, "", "high", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.effort != "" {
				want := jobject{"effort": c.effort}
				if c.shown {
					want["summary"] = "auto"
				}
				if got := convertedMember(t, c.client, "openai.responses", c.body, "reasoning"); got != jsonOf(t, want) {
					t.Errorf("responses reasoning %s, want %s", got, jsonOf(t, want))
				}
			}
			if c.level != "" {
				want := jobject{"thinkingConfig": jobject{"thinkingLevel": c.level}}
				if c.shown {
					want["thinkingConfig"].(jobject)["includeThoughts"] = true
				}
				if c.client == "anthropic.messages" {
					want["maxOutputTokens"] = 32000
				}
				if got := convertedMember(t, c.client, "gemini.generate", c.body, "generationConfig"); got != jsonOf(t, want) {
					t.Errorf("gemini generationConfig %s, want %s", got, jsonOf(t, want))
				}
			}
		})
	}
}

// convertedMember is a member of body converted without a loss.
func convertedMember(t *testing.T, client, upstream, body, member string) string {
	t.Helper()
	conv, ok := Default().Resolve(client, upstream)
	if !ok {
		t.Fatalf("no %s to %s conversion", client, upstream)
	}
	bound, out, err := conv.Prepare([]byte(body), Options{UpstreamModel: "gemini-3-flash-preview"})
	if err != nil {
		t.Fatal(err)
	}
	if lost := Losses(bound); len(lost) != 0 {
		t.Errorf("%s losses %v", upstream, lost)
	}
	var o map[string]any
	if err := json.Unmarshal(out, &o); err != nil {
		t.Fatal(err)
	}
	return jsonOf(t, o[member])
}

// TestAnthropicReasoningOrder: thinking and output_config say the same
// whichever is read first.
func TestAnthropicReasoningOrder(t *testing.T) {
	for typ, unrequested := range map[string]bool{"enabled": false, "adaptive": false, "disabled": true} {
		in := jobject{
			"thinking":      jobject{"type": typ, "budget_tokens": json.Number("5000")},
			"output_config": jobject{"effort": "high"},
		}
		for _, order := range [][]string{{"thinking", "output_config"}, {"output_config", "thinking"}} {
			p := &anthropicParser{c: &Request{}, l: &losses{}}
			for _, k := range order {
				if err := p.member(k, in[k]); err != nil {
					t.Fatal(err)
				}
			}
			if got := p.reasoningUnrequested(); got != unrequested || p.c.Reasoning.Effort != "high" {
				t.Errorf("%s, %v: unrequested %v, effort %q", typ, order, got, p.c.Reasoning.Effort)
			}
		}
	}
}
