package canon

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// testPair is anthropic upstream serving a responses client whose custom
// tool apply_patch went upstream wrapped as a function.
func testPair() *pairConverter {
	in := fakeSide{builtinProtocol: builtinProtocols[ProtocolResponses], parse: func(body []byte) (*Request, []Loss, error) {
		if string(body) == "bad" {
			return nil, nil, &RequestError{Cause: errors.New("cannot")}
		}
		return &Request{}, []Loss{{Category: LossOther, Path: "top_k"}}, nil
	}}
	out := fakeSide{builtinProtocol: builtinProtocols[ProtocolAnthropic], build: func(*Request) (*Built, error) {
		return &Built{Body: []byte(`{"converted":true}`), Losses: []Loss{{Category: LossTool, Path: "tools[1]"}, {Category: LossOther, Path: "top_k"}},
			customTools: map[string]bool{"apply_patch": true}}, nil
	}}
	return &pairConverter{from: ProtocolResponses, to: ProtocolAnthropic, grade: GradeFair, in: in, out: out}
}

const patchCall = `{"id":"msg_1","model":"claude","content":[` +
	`{"type":"thinking","thinking":"plan","signature":"sig"},` +
	`{"type":"tool_use","id":"toolu_1","name":"apply_patch","input":{"input":"*** Begin Patch"}}],` +
	`"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}`

func TestPairPrepare(t *testing.T) {
	p := testPair()
	if _, err := p.Response([]byte(patchCall)); !errors.Is(err, errUnbound) {
		t.Fatalf("unbound Response: %v", err)
	}
	if _, err := p.NewStream().Event(Event{}); !errors.Is(err, errUnbound) {
		t.Fatalf("unbound stream: %v", err)
	}
	bound, out, err := p.Prepare([]byte(`{}`), Options{Model: "gpt-5"})
	if err != nil || string(out) != `{"converted":true}` {
		t.Fatalf("Prepare: %s %v", out, err)
	}
	if bound.From() != p.From() || bound.To() != p.To() || bound.Grade() != GradeFair {
		t.Fatal("bound converter changed its pair")
	}
	if got := fmt.Sprint(Losses(bound)); got != "[tool:tools[1] other:top_k]" {
		t.Errorf("request losses %s", got)
	}
	var re *RequestError
	if _, _, err := p.Prepare([]byte("bad"), Options{}); !errors.As(err, &re) {
		t.Errorf("RequestError not kept: %v", err)
	}
}

func TestPairResponseUnwrapsCustomTools(t *testing.T) {
	bound, _, err := testPair().Prepare([]byte(`{}`), Options{Model: "gpt-5"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := bound.Response([]byte(patchCall))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"type":"custom_tool_call"`, `"input":"*** Begin Patch"`, `"call_id":"toolu_1"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("reply lacks %s: %s", want, out)
		}
	}
	if strings.Contains(string(out), "encrypted_content") || strings.Contains(string(out), "sig") {
		t.Errorf("reasoning state crossed protocols: %s", out)
	}
	if got := fmt.Sprint(Losses(bound)); got != "[reasoning:response.content[0] tool:tools[1] other:top_k]" {
		t.Errorf("losses %s", got)
	}
}

func TestPairStreamUnwrapsCustomTools(t *testing.T) {
	bound, _, err := testPair().Prepare([]byte(`{}`), Options{})
	if err != nil {
		t.Fatal(err)
	}
	stream := `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","model":"claude","usage":{"input_tokens":10}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"apply_patch","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"input\":\"*** Be"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"gin Patch\"}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}

`
	out, err := runStream(bound, parseSSE([]byte(stream)))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"type":"custom_tool_call"`, `response.custom_tool_call_input.delta`, `"delta":"*** Begin Patch"`,
		`"input":"*** Begin Patch"`, `response.completed`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("stream lacks %s:\n%s", want, out)
		}
	}
	if _, err := runStream(bound, parseSSE([]byte(stream[:strings.Index(stream, "event: message_delta")]))); !errors.Is(err, errNoFinish) {
		t.Errorf("truncated stream: %v", err)
	}
}

func TestReaderWriterTables(t *testing.T) {
	for _, p := range []string{"openai.chat", "openai.responses", "anthropic.messages", "gemini.generate", "gemini.stream_generate",
		"anthropic.count_tokens", "gemini.count_tokens"} {
		if readerFor(p) == nil || writerFor(p) == nil {
			t.Errorf("%s: missing reader or writer", p)
		}
	}
	if readerFor("openai.embeddings") != nil {
		t.Error("openai.embeddings has a reader")
	}
}

// A reply's bytes may be cut anywhere: the reader gives the same events.
func TestReplyReaderAnyCut(t *testing.T) {
	stream := "event: message_start\r\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude\",\"usage\":{\"input_tokens\":3}}}\r\n\r\n" +
		": keepalive\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"héllo\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	read := func(size int) *Msg {
		r, err := builtinProtocols[ProtocolAnthropic].NewReader(ReadOpen{Stream: true})
		if err != nil {
			t.Fatal(err)
		}
		var ds []Delta
		for b := []byte(stream); len(b) > 0; {
			n := min(size, len(b))
			got, err := r.Feed(b[:n])
			if err != nil {
				t.Fatalf("cut %d: %v", size, err)
			}
			ds, b = append(ds, got...), b[n:]
		}
		end, err := r.Close()
		if err != nil {
			t.Fatalf("cut %d: %v", size, err)
		}
		m, err := collect(append(ds, end...))
		if err != nil {
			t.Fatalf("cut %d: %v", size, err)
		}
		return m
	}
	whole := read(len(stream))
	if len(whole.Blocks) != 1 || whole.Blocks[0].Text != "héllo" || whole.Finish.Reason != FinishStop {
		t.Fatalf("reply %+v", whole)
	}
	for _, size := range []int{1, 2, 3, 7, 64} {
		if got := read(size); !reflect.DeepEqual(got, whole) {
			t.Errorf("cut %d: %+v", size, got)
		}
	}
}

// A JSON reply is the events of a stream of it: the same Msg comes back.
func TestMsgDeltasRoundTrip(t *testing.T) {
	m := &Msg{
		ID: "r1", Model: "m", Created: 7,
		Blocks: []Block{
			{Kind: BlockReasoning, Text: "plan", Signature: "sig"},
			{Kind: BlockReasoning, Sealed: []byte(`{"data":"x"}`), SealedBy: PlatformAnthropic},
			{Kind: BlockText, Text: "hi", Annotations: []Citation{{URL: "https://a.example", Title: "A"}}},
			{Kind: BlockToolCall, ToolKind: ToolFunction, ToolID: "c1", ToolName: "f", Args: `{"a":1}`, Signature: "ts"},
		},
		Usage:  Usage{Set: true, Input: 3, Output: 2},
		Finish: Finish{Reason: FinishToolUse, Anthropic: "tool_use"},
	}
	got, err := collect(msgDeltas(m))
	if err != nil || !reflect.DeepEqual(got, m) {
		t.Errorf("round trip %v:\n got %+v\nwant %+v", err, got, m)
	}
}
