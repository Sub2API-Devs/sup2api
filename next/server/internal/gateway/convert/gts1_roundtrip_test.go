package convert

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// Gemini thought signatures through an Anthropic client (CONVERT-MATRIX
// §9.10): the reply carries them as gts1 values, the next request gives
// them back to the account that issued them.

const (
	sigThought = "U0lHX1RIT1VHSFQ=" // "SIG_THOUGHT"
	sigText    = "U0lHX1RFWFQ="     // "SIG_TEXT"
	sigCall    = "U0lHX0NBTEw="     // "SIG_CALL"
)

var (
	bindingA = gts1.Binding([]byte("secret"), "21")
	bindingB = gts1.Binding([]byte("secret"), "22")
)

// gemSignedParts is a Gemini turn signing a thought, a text (on an empty
// part after it, as Gemini 3 does) and a function call.
const gemSignedParts = `[{"text":"plan","thought":true,"thoughtSignature":"` + sigThought + `"},` +
	`{"text":"calling"},{"text":"","thoughtSignature":"` + sigText + `"},` +
	`{"functionCall":{"id":"c1","name":"f","args":{"a":1}},"thoughtSignature":"` + sigCall + `"}]`

const gemSignedReply = `{"candidates":[{"content":{"role":"model","parts":` + gemSignedParts + `},"finishReason":"STOP","index":0}],` +
	`"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4,"totalTokenCount":7},"responseId":"r1"}`

// gtsPrepare converts an Anthropic request to Gemini under opt.
func gtsPrepare(t *testing.T, to, body string, opt Options) (Converter, gjson.Result) {
	t.Helper()
	c, _ := Default().Resolve("anthropic.messages", to)
	opt.Model, opt.Stream = "gemini-3-pro-preview", to == "gemini.stream_generate"
	bound, out, err := c.Prepare([]byte(body), opt)
	if err != nil {
		t.Fatal(err)
	}
	return bound, gjson.ParseBytes(out)
}

const gtsFirst = `{"model":"gemini-3-pro-preview","max_tokens":256,"tools":[{"name":"f","input_schema":{"type":"object"}}],` +
	`"messages":[{"role":"user","content":"hi"}]}`

// gtsNext is the request after a reply: its content as the assistant turn,
// and the result of its tool call.
func gtsNext(t *testing.T, content string) string {
	t.Helper()
	id := gjson.Get(content, `#(type=="tool_use").id`).String()
	if id == "" {
		t.Fatalf("no tool_use in %s", content)
	}
	result, _ := json.Marshal(id)
	return `{"model":"gemini-3-pro-preview","max_tokens":256,"tools":[{"name":"f","input_schema":{"type":"object"}}],` +
		`"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":` + content + `},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":` + string(result) + `,"content":"ok"}]}]}`
}

// modelParts is the model turn of a converted Gemini request.
func modelParts(t *testing.T, req gjson.Result) gjson.Result {
	t.Helper()
	m := req.Get(`contents.#(role=="model").parts`)
	if !m.Exists() {
		t.Fatalf("no model turn in %s", req.Raw)
	}
	return m
}

func TestGTS1RoundTripJSON(t *testing.T) {
	bound, _ := gtsPrepare(t, "gemini.generate", gtsFirst, Options{SignatureBinding: bindingA})
	out, err := bound.Response([]byte(gemSignedReply))
	if err != nil {
		t.Fatal(err)
	}
	content := gjson.GetBytes(out, "content")
	types := []string{}
	for _, b := range content.Array() {
		types = append(types, b.Get("type").String())
	}
	if strings.Join(types, ",") != "thinking,text,thinking,tool_use" {
		t.Fatalf("blocks %v: %s", types, out)
	}
	if got := content.Get("0.signature").String(); got != gts1.EncodeThinkingSignature(bindingA, sigThought) {
		t.Errorf("thinking signature %q", got)
	}
	if got := content.Get("2").Raw; got != `{"signature":"`+gts1.EncodeThinkingSignature(bindingA, sigText)+`","thinking":"","type":"thinking"}` {
		t.Errorf("text signature carrier %s", got)
	}
	wantID, _ := gts1.EncodeToolID("c1", bindingA, sigCall)
	if got := content.Get("3.id").String(); got != wantID {
		t.Errorf("tool_use id %q, want %q", got, wantID)
	}
	for _, l := range Losses(bound) {
		if l.Category == LossReasoning {
			t.Errorf("signature carried yet lost: %+v", l)
		}
	}

	_, req := gtsPrepare(t, "gemini.generate", gtsNext(t, content.Raw), Options{SignatureBinding: bindingA})
	parts := modelParts(t, req)
	if parts.Get("#").Int() != 2 || parts.Get("0.text").String() != "calling" || parts.Get("0.thoughtSignature").String() != sigText ||
		parts.Get("1.functionCall.id").String() != "c1" || parts.Get("1.thoughtSignature").String() != sigCall {
		t.Fatalf("model turn %s", parts.Raw)
	}
	if id := req.Get(`contents.2.parts.0.functionResponse.id`).String(); id != "c1" {
		t.Errorf("functionResponse id %q in %s", id, req.Raw)
	}
}

func TestGTS1RoundTripStream(t *testing.T) {
	bound, _ := gtsPrepare(t, "gemini.stream_generate", gtsFirst, Options{SignatureBinding: bindingA})
	chunk := func(parts, finish string) string {
		return `{"candidates":[{"content":{"role":"model","parts":` + parts + `}` + finish + `,"index":0}],"responseId":"r1"}`
	}
	out, err := runStream(bound, parseSSE([]byte(
		"data: "+chunk(`[{"text":"plan","thought":true}]`, "")+"\n\n"+
			"data: "+chunk(`[{"text":"","thought":true,"thoughtSignature":"`+sigThought+`"},{"text":"calling"}]`, "")+"\n\n"+
			"data: "+chunk(`[{"text":"","thoughtSignature":"`+sigText+`"}]`, "")+"\n\n"+
			"data: "+chunk(`[{"functionCall":{"id":"c1","name":"f","args":{"a":1}},"thoughtSignature":"`+sigCall+`"}]`, `,"finishReason":"STOP"`)+"\n\n")))
	if err != nil {
		t.Fatal(err)
	}
	// Rebuild the content the way a client does.
	var blocks []map[string]any
	for _, ev := range parseSSE(out) {
		d := gjson.ParseBytes(ev.Data)
		switch ev.Name {
		case "content_block_start":
			var b map[string]any
			_ = json.Unmarshal([]byte(d.Get("content_block").Raw), &b)
			if d.Get("index").Int() != int64(len(blocks)) {
				t.Fatalf("index %d after %d blocks:\n%s", d.Get("index").Int(), len(blocks), out)
			}
			blocks = append(blocks, b)
		case "content_block_delta":
			b := blocks[d.Get("index").Int()]
			switch dl := d.Get("delta"); dl.Get("type").String() {
			case "thinking_delta":
				b["thinking"] = b["thinking"].(string) + dl.Get("thinking").String()
			case "text_delta":
				b["text"] = b["text"].(string) + dl.Get("text").String()
			case "signature_delta":
				b["signature"] = dl.Get("signature").String()
			case "input_json_delta":
				b["input"] = json.RawMessage(dl.Get("partial_json").String())
			}
		}
	}
	content, _ := json.Marshal(blocks)
	if gjson.GetBytes(content, "0.signature").String() != gts1.EncodeThinkingSignature(bindingA, sigThought) ||
		gjson.GetBytes(content, "2.signature").String() != gts1.EncodeThinkingSignature(bindingA, sigText) {
		t.Fatalf("signatures not carried: %s", content)
	}
	_, req := gtsPrepare(t, "gemini.stream_generate", gtsNext(t, string(content)), Options{SignatureBinding: bindingA})
	parts := modelParts(t, req)
	if parts.Get("0.thoughtSignature").String() != sigText || parts.Get("1.thoughtSignature").String() != sigCall ||
		parts.Get("1.functionCall.id").String() != "c1" {
		t.Fatalf("model turn %s", parts.Raw)
	}
}

// A signature goes back only to the account that issued it; another
// account, or the retry after a rejection, gets the bypass. The ids are
// restored either way.
func TestGTS1ReplayOnlyUnderItsBinding(t *testing.T) {
	bound, _ := gtsPrepare(t, "gemini.generate", gtsFirst, Options{SignatureBinding: bindingA})
	out, err := bound.Response([]byte(gemSignedReply))
	if err != nil {
		t.Fatal(err)
	}
	next := gtsNext(t, gjson.GetBytes(out, "content").Raw)
	for name, opt := range map[string]Options{
		"other account": {SignatureBinding: bindingB},
		"no binding":    {},
		"retry":         {SignatureBinding: bindingA, NoSignatureReplay: true},
	} {
		_, req := gtsPrepare(t, "gemini.generate", next, opt)
		parts := modelParts(t, req)
		if strings.Contains(req.Raw, sigCall) || strings.Contains(req.Raw, sigText) || strings.Contains(req.Raw, "gts1") {
			t.Errorf("%s: replayed %s", name, req.Raw)
		}
		if parts.Get("1.functionCall.id").String() != "c1" || parts.Get("1.thoughtSignature").String() != "skip_thought_signature_validator" {
			t.Errorf("%s: model turn %s", name, parts.Raw)
		}
	}
}

// A signature whose tool id would pass 2048 bytes is not encoded: the id
// stays, and the signature is a reasoning loss.
func TestGTS1TooLongNotEncoded(t *testing.T) {
	long := base64.StdEncoding.EncodeToString(make([]byte, 1600))
	reply := `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"c1","name":"f","args":{}},` +
		`"thoughtSignature":"` + long + `"}]},"finishReason":"STOP","index":0}],"responseId":"r1"}`
	bound, _ := gtsPrepare(t, "gemini.generate", gtsFirst, Options{SignatureBinding: bindingA})
	out, err := bound.Response([]byte(reply))
	if err != nil {
		t.Fatal(err)
	}
	if id := gjson.GetBytes(out, "content.0.id").String(); id != "c1" {
		t.Errorf("id %q", id)
	}
	lost := false
	for _, l := range Losses(bound) {
		lost = lost || l.Category == LossReasoning
	}
	if !lost {
		t.Errorf("no reasoning loss for the dropped signature: %v", Losses(bound))
	}
}

// Without a binding (any upstream but Gemini) nothing changes: no gts1
// value in the reply.
func TestGTS1NoBindingNoValues(t *testing.T) {
	bound, _ := gtsPrepare(t, "gemini.generate", gtsFirst, Options{})
	out, err := bound.Response([]byte(gemSignedReply))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "gts1") || strings.Contains(string(out), "signature") {
		t.Fatalf("reply carries signatures: %s", out)
	}
}
