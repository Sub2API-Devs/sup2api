package main

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/tidwall/gjson"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/converter"
)

// Outbound serves the accounts declaring talk.say: it builds their
// requests from the IR and reads their replies into IR events.
type Outbound struct{}

func (Outbound) Build(_ *converter.Context, req *irv1.Request, _ converter.BuildOptions) (*converter.Built, error) {
	b := &builder{}
	for _, p := range req.GetSystem() {
		b.system(p, "system")
	}
	for i, m := range req.GetMessages() {
		for j, p := range m.GetParts() {
			b.part(m.GetRole(), p, fmt.Sprintf("messages[%d].parts[%d]", i, j))
		}
	}
	if len(b.turns) == 0 {
		return nil, &converter.Reject{Reason: "talk.say needs a turn of text"}
	}
	doc := map[string]any{"model": req.GetModel(), "turns": b.turns}
	if len(b.prompt) > 0 {
		doc["system"] = string(bytes.Join(b.prompt, []byte("\n")))
	}
	if req.GetStream() {
		doc["stream"] = true
	}
	if s := req.GetSampling(); s != nil {
		if s.MaxTokens != nil {
			doc["limit"] = s.GetMaxTokens()
		}
		if s.Temperature != nil || s.TopP != nil || s.TopK != nil || len(s.GetStop()) > 0 || s.Seed != nil {
			b.lose(irv1.Loss_CATEGORY_OTHER, "sampling")
		}
	}
	if len(req.GetTools()) > 0 {
		b.lose(irv1.Loss_CATEGORY_TOOL, "tools")
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return &converter.Built{Body: body, UpstreamStream: req.GetStream(), Losses: b.losses}, nil
}

// builder collects the turns of a request and what it leaves out.
type builder struct {
	prompt [][]byte
	turns  []map[string]string
	losses []*irv1.Loss
}

func (b *builder) lose(c irv1.Loss_Category, path string) {
	b.losses = append(b.losses, &irv1.Loss{Category: c, Path: path, Note: "talk.say carries text only"})
}

func (b *builder) system(p *irv1.Part, path string) {
	if t := p.GetText(); t != nil {
		b.prompt = append(b.prompt, []byte(t.GetText()))
		return
	}
	b.lose(irv1.Loss_CATEGORY_OTHER, path)
}

func (b *builder) part(role irv1.Message_Role, p *irv1.Part, path string) {
	text := p.GetText()
	switch {
	case role == irv1.Message_ROLE_SYSTEM || role == irv1.Message_ROLE_DEVELOPER:
		b.system(p, path)
	case p.GetToolCall() != nil || p.GetToolResult() != nil:
		b.lose(irv1.Loss_CATEGORY_TOOL, path)
	case p.GetImage() != nil:
		b.lose(irv1.Loss_CATEGORY_IMAGE, path)
	case p.GetThinking() != nil:
		b.lose(irv1.Loss_CATEGORY_REASONING, path)
	case text == nil:
		b.lose(irv1.Loss_CATEGORY_OTHER, path)
	case role == irv1.Message_ROLE_ASSISTANT:
		b.turns = append(b.turns, map[string]string{"who": "bot", "say": text.GetText()})
	default:
		b.turns = append(b.turns, map[string]string{"who": "user", "say": text.GetText()})
	}
}

func (Outbound) NewReader(_ *converter.Context, open converter.ReadOpen) (converter.Reader, error) {
	return &reader{stream: open.Stream, status: open.Status}, nil
}

// reader reads one reply: the events of a stream as their bytes arrive,
// however cut, or one body when the reply ends.
type reader struct {
	stream  bool
	status  int
	held    []byte
	seq     uint64
	started bool // the Start event was given
	open    bool // the text block is open
	ended   bool
}

func (r *reader) Feed(chunk []byte) ([]*irv1.Event, error) {
	r.held = append(r.held, chunk...)
	if !r.stream {
		return nil, nil
	}
	var out []*irv1.Event
	for {
		event, rest, ok := bytes.Cut(r.held, []byte("\n\n"))
		if !ok || r.ended {
			return out, nil
		}
		r.held = rest
		if data, ok := bytes.CutPrefix(event, []byte("data: ")); ok {
			out = r.read(out, gjson.ParseBytes(data))
		}
	}
}

func (r *reader) Close() ([]*irv1.Event, error) {
	if r.stream {
		if r.ended {
			return nil, nil
		}
		return nil, &converter.UpstreamError{Message: "the reply ended before its end event", Retryable: true}
	}
	doc := gjson.ParseBytes(r.held)
	if e := doc.Get("error"); e.Exists() || r.status >= 400 || !doc.IsObject() {
		return nil, &converter.UpstreamError{Status: r.status, Type: "upstream_error", Message: e.String()}
	}
	return r.read(nil, doc), nil
}

// read appends the events of one document of a reply: a piece of text, the
// end or an error. The body of a reply that is not a stream is all of them
// at once.
func (r *reader) read(out []*irv1.Event, doc gjson.Result) []*irv1.Event {
	add := func(ev *irv1.Event) {
		r.seq++
		ev.Seq = r.seq
		out = append(out, ev)
	}
	if !r.started {
		r.started = true
		add(&irv1.Event{Kind: &irv1.Event_Start{Start: &irv1.Start{Model: doc.Get("model").String()}}})
	}
	if e := doc.Get("error"); e.Exists() {
		r.ended = true
		add(&irv1.Event{Kind: &irv1.Event_Error{Error: &irv1.Error{Class: irv1.Error_CLASS_UPSTREAM, Type: "upstream_error", Message: e.String()}}})
		return out
	}
	if say := doc.Get("say").String(); say != "" {
		if !r.open {
			r.open = true
			add(&irv1.Event{Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Index: 0, Type: irv1.BlockStart_TYPE_TEXT}}})
		}
		add(&irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: 0, Content: &irv1.Delta_Text{Text: say}}}})
	}
	end := doc.Get("end")
	if !end.Exists() {
		return out
	}
	r.ended = true
	if r.open {
		r.open = false
		add(&irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: 0}}})
	}
	add(&irv1.Event{Kind: &irv1.Event_Usage{Usage: &irv1.Usage{InputTokens: doc.Get("used.in").Int(), OutputTokens: doc.Get("used.out").Int()}}})
	add(&irv1.Event{Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: finishes[end.String()], Raw: end.String()}}})
	return out
}

var finishes = map[string]irv1.Finish_Reason{"stop": irv1.Finish_REASON_STOP, "limit": irv1.Finish_REASON_LENGTH, "blocked": irv1.Finish_REASON_FILTER}
