package convert

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// readerFor and writerFor return the event reader and writer of a built-in
// protocol, nil when it is none.
func readerFor(protocol string) func(respOpts) eventReader {
	if p := builtinProtocols[protocol]; p != nil {
		return p.reader
	}
	return nil
}

func writerFor(protocol string) func(respOpts) eventWriter {
	if p := builtinProtocols[protocol]; p != nil {
		return p.writer
	}
	return nil
}

// assembled returns the pair of two built-in protocols as the default
// registry assembles it from their sides.
func assembled(from, to string) (*pairConverter, bool) {
	c, ok := NewRegistry(builtinSides()...).Resolve(from, to)
	if !ok {
		return nil, false
	}
	return c.(*pairConverter), true
}

// builtinSides are the built-in units without the transition converters.
func builtinSides() []Unit {
	var out []Unit
	for _, u := range builtinUnits() {
		if u.Legacy == nil {
			out = append(out, u)
		}
	}
	return out
}

// req runs the request side of a pair: the upstream body, what the reply
// needs of the request, and the losses added to l.
func (p *pairConverter) convert(body []byte, opt Options, l *losses) ([]byte, respOpts, error) {
	req, built, lost, err := p.request(body, opt)
	if err != nil {
		return nil, respOpts{}, err
	}
	l.list = append(l.list, lost...)
	ro := req.resp
	ro.customTools = built.customTools
	return built.Body, ro, nil
}

// fakeSide is a side whose requests are scripted: parse and build stand in
// for Parse and Build, the replies are those of the built-in protocol.
type fakeSide struct {
	*builtinProtocol
	parse func(body []byte) (*Request, []Loss, error)
	build func(req *Request) (*Built, error)
}

func (s fakeSide) Parse(_ context.Context, in ParseInput) (*Request, []Loss, error) {
	return s.parse(in.Body)
}

func (s fakeSide) Build(_ context.Context, req *Request, _ BuildOptions) (*Built, error) {
	return s.build(req)
}

type noSide struct{ name string }

func (noSide) Parse(context.Context, ParseInput) (*Request, []Loss, error) {
	return &Request{}, nil, nil
}
func (noSide) NewWriter(WriteOpen) (Writer, error) { return nil, errors.New("no writer") }
func (noSide) Build(context.Context, *Request, BuildOptions) (*Built, error) {
	return &Built{}, nil
}
func (noSide) NewReader(ReadOpen) (Reader, error) { return nil, errors.New("no reader") }

// A registry converts a protocol with an inbound side to one with an
// outbound side, whoever provides either; the grade is the worse of the
// two sides', and fair at best across platforms.
func TestRegistrySides(t *testing.T) {
	side := noSide{}
	r := NewRegistry(
		Unit{Protocol: "a.x", Inbound: side, Outbound: side},
		Unit{Protocol: "a.y", Outbound: side, Owner: "p", Plugin: "p", Version: "1.2.0"},
		Unit{Protocol: "a.fair", Outbound: side, Grade: GradeFair},
		Unit{Protocol: "b.z", Inbound: side, Outbound: side, Grade: GradeDiscouraged},
		Unit{Protocol: "g.one", Inbound: side, Outbound: side, API: "g"},
		Unit{Protocol: "g.two", Inbound: side, Outbound: side, API: "g"},
	)
	for _, tc := range []struct {
		from, to string
		grade    Grade // 0: no conversion
	}{
		{"a.x", "a.y", GradeGood},
		{"a.x", "a.fair", GradeFair},
		{"a.x", "b.z", GradeFair},
		{"b.z", "a.x", GradeFair},
		{"a.x", "a.x", 0},
		{"a.y", "a.x", 0}, // a.y has no inbound side
		{"g.one", "g.two", 0},
		{"g.one", "a.x", GradeFair},
		{"a.x", "nowhere", 0},
	} {
		c, ok := r.Conversion(tc.from, tc.to)
		want := tc.grade != 0
		if ok != want || ok && (c.Rank != int(tc.grade) || !reflect.DeepEqual(c.Hops, []string{tc.from, tc.to})) {
			t.Errorf("%s -> %s: %+v %v, want grade %s", tc.from, tc.to, c, ok, tc.grade)
		}
	}
	if _, p, ok := r.Outbound("a.y"); !ok || p != (Provider{Protocol: "a.y", Side: SideOutbound, Owner: "p", Plugin: "p", Version: "1.2.0", Grade: GradeGood}) {
		t.Errorf("outbound a.y: %+v %v", p, ok)
	}
	if _, p, ok := r.Inbound("b.z"); !ok || p.Owner != ProviderCore || p.Plugin != ProviderCore || p.Grade != GradeFair {
		t.Errorf("inbound b.z: %+v %v", p, ok)
	}
	if _, _, ok := r.Inbound("a.y"); ok {
		t.Error("a.y has an inbound side")
	}
	ps := r.Providers()
	if len(ps) != 10 || ps[0].Protocol != "a.fair" || ps[1].Protocol != "a.x" || ps[1].Side != SideInbound || ps[2].Side != SideOutbound {
		t.Errorf("providers %+v", ps)
	}
	var nilReg *Registry
	if _, _, ok := nilReg.Inbound("a.x"); ok || nilReg.Providers() != nil {
		t.Error("nil registry has sides")
	}
}

// A transition converter serves its pair in place of the two sides, and
// only its pair.
func TestRegistryLegacy(t *testing.T) {
	side := noSide{}
	legacy := stub{"a.x", "a.y"}
	r := NewRegistry(Unit{Protocol: "a.x", Inbound: side, Outbound: side}, Unit{Protocol: "a.y", Inbound: side, Outbound: side},
		Unit{Legacy: legacy}, Unit{Legacy: stub{"img.gen", "a.y"}})
	if c, _ := r.Resolve("a.x", "a.y"); c != Converter(legacy) {
		t.Errorf("a.x -> a.y is %T", c)
	}
	if c, _ := r.Resolve("a.y", "a.x"); c == nil || reflect.TypeOf(c) != reflect.TypeOf(&pairConverter{}) {
		t.Errorf("a.y -> a.x is %T", c)
	}
	if !r.CanConvert("img.gen", "a.y") || r.CanConvert("img.gen", "a.x") {
		t.Error("a transition converter serves its pair only")
	}
	if _, _, ok := r.Inbound("img.gen"); ok {
		t.Error("a transition converter gives its protocols no side")
	}
	for name, units := range map[string][]Unit{
		"legacy twice":      Legacy(legacy, legacy),
		"inbound twice":     {{Protocol: "a.x", Inbound: side}, {Protocol: "a.x", Inbound: side}},
		"outbound twice":    {{Protocol: "a.x", Outbound: side}, {Protocol: "a.x", Outbound: side}},
		"no side":           {{Protocol: "a.x"}},
		"no protocol":       {{Inbound: side}},
		"legacy with sides": {{Protocol: "a.x", Inbound: side, Legacy: legacy}},
	} {
		if _, err := newRegistry(units); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := newRegistry(Legacy(legacy, legacy)); !errors.Is(err, ErrDuplicate) {
		t.Errorf("duplicate: %v", err)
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
		r, err := builtinProtocols[protocolAnthropic].NewReader(ReadOpen{Stream: true})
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
