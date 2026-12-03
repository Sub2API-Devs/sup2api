package convert

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// These tests look at the two internal forms themselves (IR v1): what a
// parser keeps of a request before leaveOut and the builders decide, and
// what a reader keeps of a reply before a writer does.

// describeParts renders parts one per line: kind, text, and the reasoning
// state they carry.
func describeParts(parts []canonPart) string {
	kinds := [...]string{"text", "refusal", "image", "file", "call", "result", "thinking"}
	var b strings.Builder
	for _, p := range parts {
		fmt.Fprintf(&b, "%s@%s %q", kinds[p.kind], p.path, p.text)
		if p.signature != "" {
			fmt.Fprintf(&b, " sig=%s@%s", p.signature, p.sigPath)
		}
		if len(p.sealed) > 0 {
			fmt.Fprintf(&b, " sealed=%s:%s", p.sealedBy, p.sealed)
		}
		if p.result != nil && p.result.unanswering {
			b.WriteString(" unanswering")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func TestParsersKeepReasoningHistory(t *testing.T) {
	tests := []struct {
		name  string
		parse canonParse
		body  string
		// want is describeParts of the assistant messages, in order.
		want string
		// lost are the losses leaveOut records; after it no thinking part,
		// signature or reasoning-only message is left.
		lost []string
	}{
		{"chat", parseChatRequest, `{"model":"m","messages":[{"role":"user","content":"hi"},
			{"role":"assistant","content":"4.","reasoning_content":"Simple sum.","reasoning":{"effort":"x"}},{"role":"user","content":"more"}]}`,
			"thinking@messages[1].reasoning_content \"Simple sum.\"\nthinking@messages[1].reasoning \"\"\ntext@messages[1].content \"4.\"\n",
			[]string{"reasoning:messages[1].reasoning", "reasoning:messages[1].reasoning_content"}},
		{"responses", parseResponsesRequest, `{"model":"m","input":[{"role":"user","content":"hi"},
			{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"Simple sum."}],"encrypted_content":"gAAA"},
			{"type":"reasoning","id":"rs_2","summary":[{"type":"summary_text","text":"Plain."}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"4."}]}]}`,
			"thinking@input[1] \"Simple sum.\" sealed=openai:{\"encrypted_content\":\"gAAA\",\"id\":\"rs_1\",\"summary\":[{\"text\":\"Simple sum.\",\"type\":\"summary_text\"}],\"type\":\"reasoning\"}\n" +
				"thinking@input[2] \"Plain.\"\ntext@input[3].content[0] \"4.\"\n",
			[]string{"reasoning:input[1]", "reasoning:input[2]"}},
		{"anthropic", parseAnthropicRequest, `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"},
			{"role":"assistant","content":[{"type":"thinking","thinking":"Simple sum.","signature":"EqQB"},{"type":"text","text":"4."},
			{"type":"redacted_thinking","data":"xyz"},{"type":"tool_use","id":"t1","name":"f","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`,
			"thinking@messages[1].content[0] \"Simple sum.\" sig=EqQB@\ntext@messages[1].content[1] \"4.\"\n" +
				"thinking@messages[1].content[2] \"\" sealed=anthropic:{\"data\":\"xyz\",\"type\":\"redacted_thinking\"}\ncall@messages[1].content[3] \"\"\n",
			[]string{"reasoning:messages[1].content[0]", "reasoning:messages[1].content[2]"}},
		{"gemini", parseGeminiRequest, `{"contents":[{"role":"user","parts":[{"text":"hi"}]},
			{"role":"model","parts":[{"text":"Simple sum.","thought":true,"thoughtSignature":"s0"},{"text":"4.","thoughtSignature":"s1"},{"text":"","thoughtSignature":"s2"}]},
			{"role":"model","parts":[{"text":"only a thought","thought":true}]},{"role":"user","parts":[{"text":"more"}]}]}`,
			"thinking@contents[1].parts[0] \"Simple sum.\" sig=s0@contents[1].parts[0].thoughtSignature\n" +
				"text@contents[1].parts[1] \"4.\" sig=s1@contents[1].parts[1].thoughtSignature\n" +
				"thinking@contents[1].parts[2].thoughtSignature \"\" sig=s2@\nthinking@contents[2].parts[0] \"only a thought\"\n",
			[]string{"reasoning:contents[1].parts[0]", "reasoning:contents[1].parts[0].thoughtSignature", "reasoning:contents[1].parts[1].thoughtSignature",
				"reasoning:contents[1].parts[2].thoughtSignature", "reasoning:contents[2].parts[0]"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var parsed losses
			c, err := tc.parse([]byte(tc.body), &parsed)
			if err != nil {
				t.Fatal(err)
			}
			if len(parsed.list) > 0 {
				t.Errorf("the parser recorded losses, it only reads: %v", lossStrings(parsed.sorted()))
			}
			var got strings.Builder
			for _, m := range c.msgs {
				if m.role == roleAssistant {
					got.WriteString(describeParts(m.parts))
				}
			}
			if got.String() != tc.want {
				t.Errorf("assistant parts:\n%s\nwant:\n%s", got.String(), tc.want)
			}
			var l losses
			leaveOut(c, &l)
			expectLosses(t, lossStrings(l.sorted()), tc.lost...)
			for _, m := range c.msgs {
				if len(m.parts) == 0 {
					t.Errorf("%s: a message without parts is left", m.path)
				}
				for _, p := range m.parts {
					if p.kind == partThinking || p.signature != "" {
						t.Errorf("%s: reasoning history is left", p.path)
					}
				}
			}
		})
	}
}

// A Gemini functionResponse that answers no call stays in the parsed
// request, and becomes user content in its turn (pairTools, joinSplitUser):
// an "other" loss, its text kept.
func TestGeminiUnansweringResponse(t *testing.T) {
	var l losses
	c, err := parseGeminiRequest([]byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"text":"checking"}]},
		{"role":"user","parts":[{"functionResponse":{"name":"get_weather","response":{"output":"18C"}}},{"text":"and?"}]}]}`), &l)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(c.msgs, func(m canonMsg) bool { return m.role == roleTool })
	if i < 0 || !c.msgs[i].parts[0].result.unanswering || c.msgs[i].parts[0].result.parts[0].text != "18C" {
		t.Fatalf("the response is not kept as an unanswering result: %+v", c.msgs)
	}
	expectLosses(t, lossStrings(l.sorted()))
	leaveOut(c, &l)
	normalize(c, toolRules, &l)
	expectLosses(t, lossStrings(l.sorted()), "other:contents[2].parts[0]")
	last := c.msgs[len(c.msgs)-1]
	if len(c.msgs) != 3 || last.role != roleUser || last.path != "contents[2]" || texts(last.parts, "|") != "Tool result:\n18C|and?" {
		t.Errorf("the unanswering result is not user content of its turn: %+v", c.msgs)
	}
}

func TestTypedParamsAndExt(t *testing.T) {
	var l losses
	c, err := parseChatRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"temperature":0.50,"top_p":1,"stop":["a","b"],"seed":7,
		"presence_penalty":0.1,"frequency_penalty":0.2,"parallel_tool_calls":false,"service_tier":"flex","prompt_cache_key":"k","safety_identifier":"s",
		"user":"u","metadata":{"a":"b"},"verbosity":"low"}`), &l)
	if err != nil {
		t.Fatal(err)
	}
	typed := map[string]*canonParam{"0.50": c.sampling.temperature, "1": c.sampling.topP, "[a b]": c.sampling.stop, "7": c.sampling.seed,
		"0.1": c.sampling.presencePenalty, "0.2": c.sampling.frequencyPenalty, "false": c.sampling.parallelToolCalls,
		"flex": c.service.tier, "k": c.service.cacheKey, "s": c.service.safetyIdentifier}
	for want, p := range typed {
		if p == nil || fmt.Sprint(p.value) != want {
			t.Errorf("typed param %s: got %+v", want, p)
		}
	}
	if c.sampling.topK != nil || c.reasoningSummary != nil {
		t.Error("a param the client did not give is set")
	}
	var ext []string
	for _, e := range c.ext {
		ext = append(ext, e.platform+"."+e.name)
	}
	slices.Sort(ext)
	if want := []string{"openai.metadata", "openai.user", "openai.verbosity"}; !slices.Equal(ext, want) {
		t.Errorf("ext %v, want %v", ext, want)
	}
	// A builder takes a param once, by its neutral name; the rest is lost.
	if p, ok := c.take("temperature"); !ok || p.path != "temperature" {
		t.Errorf("take temperature: %+v %v", p, ok)
	}
	if _, ok := c.take("temperature"); ok {
		t.Error("temperature taken twice")
	}
	if _, ok := c.take("user"); !ok {
		t.Error("ext user not taken")
	}
	c.dropUntaken(&l)
	expectLosses(t, lossStrings(l.sorted()), "other:frequency_penalty", "other:metadata", "other:parallel_tool_calls", "other:presence_penalty",
		"other:prompt_cache_key", "other:safety_identifier", "other:seed", "other:service_tier", "other:stop", "other:top_p", "other:verbosity")
}

// What only the client's own platform takes is kept under it, and lost at
// its path when the upstream is another.
func TestExtByPlatform(t *testing.T) {
	tests := []struct {
		name, body string
		parse      canonParse
		ext, lost  []string
	}{
		{"responses", `{"model":"m","input":"hi","include":["reasoning.encrypted_content"],"reasoning":{"summary":"auto","generate_summary":"concise"}}`,
			parseResponsesRequest, []string{"openai.include", "openai.reasoning_summary"}, []string{"other:include", "other:reasoning.generate_summary", "other:reasoning.summary"}},
		{"anthropic", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"metadata":{"user_id":"u","trace":"t"}}`,
			parseAnthropicRequest, []string{"anthropic.metadata.trace", "anthropic.user"}, []string{"other:metadata.trace", "other:metadata.user_id"}},
		{"gemini", `{"contents":[{"parts":[{"text":"hi"}]}],"generationConfig":{"mediaResolution":"MEDIA_RESOLUTION_LOW","topK":40,"logprobs":false}}`,
			parseGeminiRequest, []string{"gemini.generationConfig.mediaResolution"}, []string{"other:generationConfig.mediaResolution", "other:generationConfig.topK"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var l losses
			c, err := tc.parse([]byte(tc.body), &l)
			if err != nil {
				t.Fatal(err)
			}
			var ext []string
			for _, e := range c.ext {
				ext = append(ext, e.platform+"."+e.name)
			}
			slices.Sort(ext)
			if !slices.Equal(ext, tc.ext) {
				t.Errorf("ext %v, want %v", ext, tc.ext)
			}
			c.dropUntaken(&l)
			expectLosses(t, lossStrings(l.sorted()), tc.lost...)
		})
	}
}

func TestLastIsTurn(t *testing.T) {
	tests := []struct {
		name  string
		parse canonParse
		body  string
		want  bool
	}{
		{"chat ends with assistant", parseChatRequest, `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"["}]}`, true},
		{"chat ends with user", parseChatRequest, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, false},
		{"responses ends with assistant", parseResponsesRequest, `{"model":"m","input":[{"role":"user","content":"hi"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"["}]}]}`, true},
		{"anthropic prefill", parseAnthropicRequest, `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"["}]}`, false},
		{"gemini prefill", parseGeminiRequest, `{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"text":"["}]}]}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var l losses
			c, err := tc.parse([]byte(tc.body), &l)
			if err != nil {
				t.Fatal(err)
			}
			if got := c.lastIsTurn(); got != tc.want {
				t.Errorf("lastIsTurn = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAnthropicFinishWord(t *testing.T) {
	read := func(reason string) Finish {
		m, err := newAnthropicReader(respOpts{}).JSON([]byte(`{"id":"m","model":"c","content":[{"type":"text","text":"x"}],"stop_reason":"` + reason + `","stop_sequence":null}`))
		if err != nil {
			t.Fatal(err)
		}
		return m.Finish
	}
	tests := []struct {
		reason    string
		want      FinishReason
		anthropic string
		// stop is what an Anthropic writer says for it; chat what a chat one says.
		stop, chat string
	}{
		{"end_turn", FinishStop, "end_turn", "end_turn", "stop"},
		{"pause_turn", FinishStop, "pause_turn", "pause_turn", "stop"},
		{"max_tokens", FinishLength, "max_tokens", "max_tokens", "length"},
		{"model_context_window_exceeded", FinishLength, "model_context_window_exceeded", "model_context_window_exceeded", "length"},
		{"refusal", FinishFilter, "refusal", "refusal", "content_filter"},
		{"tool_use", FinishToolUse, "tool_use", "tool_use", "tool_calls"},
		{"brand_new_reason", FinishStop, "", "end_turn", "stop"},
	}
	for _, tc := range tests {
		f := read(tc.reason)
		if f.Reason != tc.want || f.Anthropic != tc.anthropic || f.Raw != tc.reason {
			t.Errorf("%s: read as %+v", tc.reason, f)
		}
		if stop, _ := anthropicStop(f); stop != tc.stop {
			t.Errorf("%s: an Anthropic writer says %q, want %q", tc.reason, stop, tc.stop)
		}
		if got := chatFinishReason(f, false); got != tc.chat {
			t.Errorf("%s: a chat writer says %q, want %q", tc.reason, got, tc.chat)
		}
	}
	// Another upstream has no Anthropic word: the reason decides.
	for f, want := range map[Finish]string{{Reason: FinishStop}: "end_turn", {Reason: FinishStop, StopSequence: "END"}: "stop_sequence",
		{Reason: FinishLength}: "max_tokens", {Reason: FinishFilter}: "refusal", {Reason: FinishToolUse}: "tool_use"} {
		if stop, _ := anthropicStop(f); stop != want {
			t.Errorf("%+v: %q, want %q", f, stop, want)
		}
	}
	// A natural stop of a reply that called tools is a tool-use stop, in
	// the reason and in the word; a pause stays a pause.
	if f := (Finish{Reason: FinishStop, Anthropic: "end_turn"}).withTools(); f.Reason != FinishToolUse || f.Anthropic != "tool_use" {
		t.Errorf("end_turn with tools: %+v", f)
	}
	if f := (Finish{Reason: FinishStop, Anthropic: "pause_turn"}).withTools(); f.Reason != FinishStop || f.Anthropic != "pause_turn" {
		t.Errorf("pause_turn with tools: %+v", f)
	}
}

// Readers keep the reasoning state of a reply as the upstream sent it: the
// signature, or the sealed block or item. A JSON reply and a stream agree.
func TestReadersKeepReasoningState(t *testing.T) {
	sse := func(events ...string) []Event {
		var out []Event
		for _, e := range events {
			var typ struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal([]byte(e), &typ)
			out = append(out, Event{Name: typ.Type, Data: []byte(e)})
		}
		return out
	}
	const item = `{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"Sum."}],"encrypted_content":"gAAA"}`
	tests := []struct {
		name, protocol, body string
		stream               []Event
		// want describes the reasoning blocks: text, signature, sealed.
		want string
	}{
		{"anthropic", "anthropic.messages",
			`{"id":"m","model":"c","content":[{"type":"thinking","thinking":"Sum.","signature":"EqQB"},{"type":"redacted_thinking","data":"xyz"},{"type":"text","text":"4"}],"stop_reason":"end_turn"}`,
			sse(`{"type":"message_start","message":{"id":"m","model":"c","content":[]}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Sum."}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EqQB"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"xyz"}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"4"}}`,
				`{"type":"content_block_stop","index":2}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `{"type":"message_stop"}`),
			`"Sum." sig=EqQB sealed=:` + "\n" + `"" sig= sealed=anthropic:{"type":"redacted_thinking","data":"xyz"}` + "\n"},
		{"responses", "openai.responses",
			`{"id":"r","model":"g","status":"completed","output":[` + item + `,{"type":"message","role":"assistant","content":[{"type":"output_text","text":"4"}]}]}`,
			sse(`{"type":"response.created","response":{"id":"r","model":"g"}}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`,
				`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"Sum."}`,
				`{"type":"response.output_item.done","output_index":0,"item":`+item+`}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"type":"message","role":"assistant","content":[]}}`,
				`{"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"4"}`,
				`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"4"}]}}`,
				`{"type":"response.completed","response":{"id":"r","model":"g","status":"completed","output":[]}}`),
			`"Sum." sig= sealed=openai:` + item + "\n"},
	}
	describe := func(m *Msg) string {
		var b strings.Builder
		for _, blk := range m.Blocks {
			if blk.Kind == BlockReasoning {
				fmt.Fprintf(&b, "%q sig=%s sealed=%s:%s\n", blk.Text, blk.Signature, blk.SealedBy, string(blk.Sealed))
			}
		}
		return b.String()
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, err := readerFor(tc.protocol)(respOpts{}).JSON([]byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if got := describe(m); got != tc.want {
				t.Errorf("JSON:\n%s\nwant:\n%s", got, tc.want)
			}
			r := readerFor(tc.protocol)(respOpts{})
			var ds []Delta
			for _, ev := range tc.stream {
				got, err := r.Event(ev)
				if err != nil {
					t.Fatal(err)
				}
				ds = append(ds, got...)
			}
			sm, err := collect(ds)
			if err != nil {
				t.Fatal(err)
			}
			if got := describe(sm); got != tc.want {
				t.Errorf("stream:\n%s\nwant:\n%s", got, tc.want)
			}
			// No writer of another platform carries the state: each block
			// with state is one reasoning loss.
			w := writerFor("openai.chat")(respOpts{})
			if _, err := w.JSON(sm); err != nil {
				t.Fatal(err)
			}
			if n := len(w.Losses()); n != strings.Count(tc.want, "\n") {
				t.Errorf("%d response losses for %d blocks with state: %v", n, strings.Count(tc.want, "\n"), w.Losses())
			}
		})
	}
}

// The converter names the issuing account on the signatures a reader
// returns; an Anthropic writer wraps a signature only under that name.
func TestSignedByComesFromTheAccount(t *testing.T) {
	const reply = `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}},"thoughtSignature":"c2ln"}]},"finishReason":"STOP"}]}`
	conv, _ := Default().Resolve("anthropic.messages", "gemini.generate")
	for _, binding := range []string{"", gts1.Binding([]byte("secret"), "21")} {
		bound, _, err := conv.Prepare([]byte(`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`),
			Options{Model: "m", UpstreamModel: "gemini-2.5-flash", SignatureBinding: binding})
		if err != nil {
			t.Fatal(err)
		}
		out, err := bound.Response([]byte(reply))
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Content []struct {
				ID string `json:"id"`
			} `json:"content"`
		}
		if err := json.Unmarshal(out, &m); err != nil || len(m.Content) != 1 {
			t.Fatalf("reply: %v %s", err, out)
		}
		if _, wrapped := gts1.DecodeToolID(m.Content[0].ID); wrapped != (binding != "") {
			t.Errorf("binding %q: tool id %q", binding, m.Content[0].ID)
		}
	}
}
