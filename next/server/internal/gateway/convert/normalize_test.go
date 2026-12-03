package convert

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// Messages of a conversation in the IR, for the tests of the rules.
func userMsg(i int, text string) Message {
	path := fmt.Sprintf("m[%d]", i)
	return Message{Role: RoleUser, Path: path, Parts: []Part{textPart(text, path)}}
}

// assistantMsg says text (unless empty) and calls the named ids ("" names a
// call without a name: "id:" calls nothing).
func assistantMsg(i int, text string, calls ...string) Message {
	path := fmt.Sprintf("m[%d]", i)
	m := Message{Role: RoleAssistant, Path: path}
	if text != "" {
		m.Parts = append(m.Parts, textPart(text, path+".text"))
	}
	for j, id := range calls {
		name := "f"
		if id, nameless := strings.CutSuffix(id, ":"); nameless {
			m.Parts = append(m.Parts, Part{Kind: PartToolCall, Path: fmt.Sprintf("%s.calls[%d]", path, j),
				Call: &Call{ID: id, Kind: ToolFunction, Args: "{}"}})
			continue
		}
		m.Parts = append(m.Parts, Part{Kind: PartToolCall, Path: fmt.Sprintf("%s.calls[%d]", path, j),
			Call: &Call{ID: id, Name: name, Kind: ToolFunction, Args: "{}"}})
	}
	return m
}

func resultMsg(i int, id, text string) Message {
	path := fmt.Sprintf("m[%d]", i)
	return Message{Role: RoleTool, Path: path, Parts: []Part{{Kind: PartToolResult, Path: path,
		Result: &Result{ID: id, Parts: []Part{textPart(text, path+".content")}}}}}
}

// shape writes a conversation in one line: "U(text)" a user message,
// "A(text|id,id)" an assistant message and its calls, "T(id=text)" a result.
func shape(msgs []Message) string {
	var out []string
	for _, m := range msgs {
		switch m.Role {
		case RoleTool:
			r := m.Parts[0].Result
			out = append(out, "T("+r.ID+"="+texts(r.Parts, "|")+")")
		case RoleAssistant:
			var text, calls []string
			for _, p := range m.Parts {
				if p.Kind == PartToolCall {
					calls = append(calls, p.Call.ID)
				} else {
					text = append(text, p.Text)
				}
			}
			out = append(out, "A("+strings.Join(text, "|")+"|"+strings.Join(calls, ",")+")")
		default:
			out = append(out, "U("+texts(m.Parts, "|")+")")
		}
	}
	return strings.Join(out, " ")
}

// The rules of every target: each call answered once, right after its turn.
func TestPairTools(t *testing.T) {
	missing := "=" + missingToolResult + ")"
	cases := []struct {
		name string
		msgs []Message
		want string
		lost []string
	}{{
		name: "a paired conversation stays as it is",
		msgs: []Message{userMsg(0, "go"), assistantMsg(1, "calling", "a", "b"), resultMsg(2, "a", "A"), resultMsg(3, "b", "B"), userMsg(4, "thanks")},
		want: "U(go) A(calling|a,b) T(a=A) T(b=B) U(thanks)",
	}, {
		name: "parallel calls split over two messages, results scattered and out of order",
		msgs: []Message{userMsg(0, "go"), assistantMsg(1, "calling", "a"), assistantMsg(2, "and", "b"),
			resultMsg(3, "b", "B"), userMsg(4, "note"), resultMsg(5, "a", "A"), assistantMsg(6, "one"), assistantMsg(7, "two")},
		want: "U(go) A(calling|and|a,b) T(a=A) T(b=B) U(note) A(one|) A(two|)",
	}, {
		name: "a call without a result gets one, at the end of the conversation too",
		msgs: []Message{userMsg(0, "go"), assistantMsg(1, "", "a", "b"), resultMsg(2, "b", "B"), userMsg(3, "never mind"), assistantMsg(4, "", "c")},
		want: "U(go) A(|a,b) T(a" + missing + " T(b=B) U(never mind) A(|c) T(c" + missing,
	}, {
		name: "a second result is dropped",
		msgs: []Message{userMsg(0, "go"), assistantMsg(1, "", "a"), resultMsg(2, "a", "A"), resultMsg(3, "a", "A again")},
		want: "U(go) A(|a) T(a=A)",
		lost: []string{"tool:m[3]"},
	}, {
		name: "a result without its call is user content: before any call, of an unknown call, too late",
		msgs: []Message{resultMsg(0, "x", "X"), userMsg(1, "go"), assistantMsg(2, "", "a"), resultMsg(3, "y", "Y"),
			assistantMsg(4, "done"), resultMsg(5, "a", "late")},
		want: "U(Tool result for call x:\nX) U(go) A(|a) T(a" + missing + " U(Tool result for call y:\nY) A(done|) U(Tool result for call a:\nlate)",
		lost: []string{"other:m[0]", "other:m[3]", "other:m[5]"},
	}, {
		name: "an id used again gets a new one, with its result",
		msgs: []Message{userMsg(0, "go"), assistantMsg(1, "", "call_0"), resultMsg(2, "call_0", "one"),
			assistantMsg(3, "", "call_0", "call_0"), resultMsg(4, "call_0", "two"), resultMsg(5, "call_0", "three")},
		want: "U(go) A(|call_0) T(call_0=one) A(|call_0_2,call_0_3) T(call_0_2=two) T(call_0_3=three)",
	}, {
		name: "a call without a name goes with its result",
		msgs: []Message{userMsg(0, "go"), assistantMsg(1, "calling", "a", "n:"), resultMsg(2, "n", "N"), resultMsg(3, "a", "A"),
			assistantMsg(4, "", "m:"), resultMsg(5, "m", "M")},
		want: "U(go) A(calling|a) T(a=A)",
		lost: []string{"tool:m[1].calls[1]", "tool:m[2]", "tool:m[4].calls[0]", "tool:m[5]"},
	}, {
		name: "an assistant turn that says nothing goes",
		msgs: []Message{userMsg(0, "go"), {Role: RoleAssistant, Path: "m[1]"},
			{Role: RoleAssistant, Path: "m[2]", Parts: []Part{textPart("", "m[2]")}}, userMsg(3, "hello?")},
		want: "U(go) U(hello?)",
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &Request{Model: "m", Platform: PlatformOpenAI, Msgs: slices.Clone(tc.msgs)}
			var l losses
			normalize(c, toolRules, &l)
			if got := shape(c.Msgs); got != tc.want {
				t.Errorf("conversation:\n got %s\nwant %s", got, tc.want)
			}
			expectLosses(t, lossStrings(l.sorted()), tc.lost...)
			// Whatever the conversation, every target takes what its own
			// rules leave.
			for _, to := range slices.Sorted(maps.Keys(builtinProtocols)) {
				sides := builtinProtocols[to]
				c := &Request{Model: "m", Platform: PlatformOpenAI, Msgs: slices.Clone(tc.msgs)}
				var l losses
				normalize(c, sides.normalize, &l)
				out, err := sides.build(c, Options{UpstreamModel: conformanceUpstreamModel[platformOf(to)]}, &l)
				if err != nil {
					t.Fatalf("%s: %v", to, err)
				}
				body, _ := json.Marshal(out)
				if lines := validateUpstream(to, body); len(lines) > 0 {
					t.Errorf("%s rejects the request: %v\n%s", to, lines, body)
				}
			}
		})
	}
}

// The pieces of one client message come together again around a result
// that became user content; messages of two client messages stay apart.
func TestJoinSplitUser(t *testing.T) {
	piece := func(path, text string) Message {
		return Message{Role: RoleUser, Path: path, Parts: []Part{textPart(text, path)}}
	}
	orphan := resultMsg(0, "gone", "R")
	orphan.Path, orphan.Parts[0].Path = "contents[1].parts[1]", "contents[1].parts[1]"
	c := &Request{Msgs: []Message{piece("contents[0]", "one"), piece("contents[1]", "before"), orphan, piece("contents[1]", "after"), piece("contents[10]", "next")}}
	var l losses
	normalize(c, toolRules, &l)
	if got, want := shape(c.Msgs), "U(one) U(before|Tool result for call gone:\nR|after) U(next)"; got != want {
		t.Errorf("conversation:\n got %s\nwant %s", got, want)
	}
	if c.Msgs[1].Path != "contents[1]" {
		t.Errorf("the joined message is at %q", c.Msgs[1].Path)
	}
	expectLosses(t, lossStrings(l.sorted()), "other:contents[1].parts[1]")
}

// A conversation opens and closes with a user turn where the target wants
// one; system messages are not turns.
func TestLeadingAndTrailingUser(t *testing.T) {
	system := Message{Role: RoleSystem, Path: "m[0]", Parts: []Part{textPart("be brief", "m[0]")}}
	c := &Request{Msgs: []Message{system, assistantMsg(1, "summary"), userMsg(2, "go"), assistantMsg(3, "["), system}}
	normalize(c, []normalizeRule{leadingUser, trailingUser}, &losses{})
	want := "U(be brief) U(" + historyStartText + ") A(summary|) U(go) A([|) U(" + continueText + ") U(be brief)"
	if got := shape(c.Msgs); got != want {
		t.Errorf("conversation:\n got %s\nwant %s", got, want)
	}
	only := &Request{Msgs: []Message{system}}
	normalize(only, []normalizeRule{leadingUser, trailingUser}, &losses{})
	if len(only.Msgs) != 1 {
		t.Errorf("a conversation of system messages got turns: %s", shape(only.Msgs))
	}
}

// Call ids over a protocol's limit are shortened, the call's and its
// result's alike; the others stay.
func TestShortCallIDs(t *testing.T) {
	long := "call_" + strings.Repeat("x", 120)
	c := &Request{Msgs: []Message{userMsg(0, "go"), assistantMsg(1, "", long, "short"), resultMsg(2, long, "L"), resultMsg(3, "short", "S")}}
	normalize(c, []normalizeRule{shortCallIDs(chatCallIDLimit)}, &losses{})
	call, result := c.Msgs[1].Parts[0].Call.ID, c.Msgs[2].Parts[0].Result.ID
	if call != result || len(call) > chatCallIDLimit || !strings.HasPrefix(call, "call_") || call == long {
		t.Errorf("long id: call %q, result %q", call, result)
	}
	if c.Msgs[1].Parts[1].Call.ID != "short" || c.Msgs[3].Parts[0].Result.ID != "short" {
		t.Errorf("a short id changed: %s", shape(c.Msgs))
	}
}

// The gts1 values an Anthropic client sends back give the ids and the
// signatures they carry back, signed by Gemini under the binding; what the
// client sends back as the upstream wrote it is signed by its own platform.
func TestUnsign(t *testing.T) {
	binding := gts1.Binding([]byte("secret"), "21")
	id, err := gts1.EncodeToolID("toolu_1", binding, "c2lnLWNhbGw=")
	if err != nil {
		t.Fatal(err)
	}
	body := `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"go"},
		{"role":"assistant","content":[
			{"type":"thinking","thinking":"hm","signature":"claude-signature"},
			{"type":"text","text":"calling"},
			{"type":"thinking","thinking":"","signature":"` + gts1.EncodeThinkingSignature(binding, "c2lnLXRleHQ=") + `"},
			{"type":"tool_use","id":"` + id + `","name":"f","input":{}},
			{"type":"tool_use","id":"toolu_2__gts1_cut","name":"f","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"ok"}]}]}`
	var l losses
	c, err := parseAnthropicRequest([]byte(body), &l)
	if err != nil {
		t.Fatal(err)
	}
	unsign(c)
	parts := c.Msgs[1].Parts
	own := Signer{Family: PlatformGemini, Binding: binding}
	want := []struct {
		signature string
		by        Signer
	}{{"claude-signature", Signer{Family: PlatformAnthropic}}, {"c2lnLXRleHQ=", own}, {"c2lnLWNhbGw=", own}, {"", Signer{}}}
	if len(parts) != len(want) {
		t.Fatalf("parts: %+v", parts)
	}
	for i, w := range want {
		if parts[i].Signature != w.signature || parts[i].SignedBy != w.by {
			t.Errorf("part %d: signature %q by %+v, want %q by %+v", i, parts[i].Signature, parts[i].SignedBy, w.signature, w.by)
		}
	}
	if parts[2].Call.ID != "toolu_1" || c.Msgs[2].Parts[0].Result.ID != "toolu_1" {
		t.Errorf("ids not restored: call %q, result %q", parts[2].Call.ID, c.Msgs[2].Parts[0].Result.ID)
	}
	if parts[3].Call.ID != "toolu_2__gts1_cut" {
		t.Errorf("an id that does not decode changed: %q", parts[3].Call.ID)
	}

	// Every target gets the original ids, not only Gemini.
	j, _, _ := mustConvert(t, pAnthropic, pChat, body, Options{})
	if got := j.Get("messages.1.tool_calls.0.id").String(); got != "toolu_1" {
		t.Errorf("chat upstream call id %q", got)
	}
	if got := j.Get("messages.2.tool_call_id").String(); got != "toolu_1" {
		t.Errorf("chat upstream result id %q", got)
	}
}

// gts1 carries Gemini signatures: an Anthropic writer wraps no signature
// another family issued, whatever its binding.
func TestAnthropicWriterWrapsGeminiSignaturesOnly(t *testing.T) {
	binding := gts1.Binding([]byte("secret"), "21")
	for family, wrapped := range map[string]bool{PlatformGemini: true, PlatformAnthropic: false, PlatformOpenAI: false} {
		b := &Block{Kind: BlockToolCall, ToolID: "t1", Signature: "c2ln", SignedBy: Signer{Family: family, Binding: binding}}
		w := &anthropicWriter{}
		if _, ok := gts1.DecodeToolID(w.toolID(b)); ok != wrapped {
			t.Errorf("%s: tool id %q", family, w.toolID(b))
		}
		if got := w.thinkingSignature(b) != ""; got != wrapped {
			t.Errorf("%s: thinking signature %q", family, w.thinkingSignature(b))
		}
	}
}
