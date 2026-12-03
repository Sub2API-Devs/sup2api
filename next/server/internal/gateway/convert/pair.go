package convert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
)

// respOpts is what the reply to a request needs from the request: the
// parser of the client's protocol notes what its writer reads, the builder
// of the upstream's what its reader undoes (Built).
type respOpts struct {
	// model is the client model, echoed when the upstream reply lacks one.
	model string
	// includeUsage: a chat client asked for stream_options.include_usage.
	includeUsage bool
	// legacyFunctions: a chat client used functions/function_call, so the
	// reply carries message.function_call instead of tool_calls.
	legacyFunctions bool
	// customTools names the client's custom (free-form) tools that went
	// upstream wrapped as functions taking {"input": string}; their calls
	// are unwrapped before the writer sees them.
	customTools map[string]bool
}

var errUnbound = errors.New("convert: response requires a prepared request")

// pairConverter serves a pair with the Inbound of its client protocol and
// the Outbound of its upstream protocol as a Converter, the form a route of
// the gateway holds a conversion in, whether it goes through the IR or not.
// The gateway converts the request with Prepare and drives the two sides of
// the reply itself (Replier); Response and NewStream drive them for a
// caller that does not.
type pairConverter struct {
	from, to string
	grade    Grade
	in       Inbound
	out      Outbound

	// Set on the bound converter returned by Prepare.
	req      *Request
	built    *Built
	reqLost  []Loss
	mu       sync.Mutex
	respLost []Loss // of the latest response or stream
}

func (p *pairConverter) From() string { return p.from }
func (p *pairConverter) To() string   { return p.to }
func (p *pairConverter) Grade() Grade { return p.grade }

// Prepare parses and builds the request and returns a copy bound to it.
func (p *pairConverter) Prepare(body []byte, opt Options) (Converter, []byte, error) {
	req, built, lost, err := p.request(body, opt)
	if err != nil {
		return nil, nil, err
	}
	return &pairConverter{from: p.from, to: p.to, grade: p.grade, in: p.in, out: p.out,
		req: req, built: built, reqLost: lost}, built.Body, nil
}

// request takes a client request through the two sides; the losses are
// those of both.
func (p *pairConverter) request(body []byte, opt Options) (*Request, *Built, []Loss, error) {
	ctx := opt.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	req, parsed, err := p.in.Parse(ctx, ParseInput{Body: body, PathParams: map[string]string{ParamModel: opt.Model}})
	if err != nil {
		return nil, nil, nil, err
	}
	if req.resp.model == "" {
		req.resp.model = opt.Model
	}
	built, err := p.out.Build(ctx, req, BuildOptions{
		UpstreamModel: opt.UpstreamModel, SignatureBinding: opt.SignatureBinding, NoSignatureReplay: opt.NoSignatureReplay,
		Fetch: opt.Fetch, ClaudeDefaultMaxTokens: opt.ClaudeDefaultMaxTokens,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	l := losses{list: append(parsed, built.Losses...)}
	return req, built, l.sorted(), nil
}

// Reply implements Replier.
func (p *pairConverter) Reply(stream bool, status int) (Reader, Writer, error) {
	if p.built == nil {
		return nil, nil, errUnbound
	}
	r, err := p.out.NewReader(ReadOpen{Stream: stream, Status: status, Built: p.built})
	if err != nil {
		return nil, nil, err
	}
	w, err := p.in.NewWriter(WriteOpen{Stream: stream, Request: p.req})
	return r, w, err
}

// Response reads the complete upstream body and writes the client's.
func (p *pairConverter) Response(body []byte) ([]byte, error) {
	r, w, err := p.Reply(false, 0)
	if err != nil {
		return nil, err
	}
	if _, err := r.Feed(body); err != nil {
		return nil, err
	}
	ds, err := r.Close()
	if err != nil {
		return nil, err
	}
	defer p.setRespLosses(r, w)
	if _, err := w.Write(ds); err != nil {
		return nil, err
	}
	return w.Close()
}

// NewStream starts a new reader and writer.
func (p *pairConverter) NewStream() StreamConverter {
	r, w, err := p.Reply(true, 0)
	return &pairStream{p: p, r: r, w: w, err: err}
}

// Losses implements LossReporter: the request losses, then those of the
// latest response or stream.
func (p *pairConverter) Losses() []Loss {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.reqLost)+len(p.respLost) == 0 {
		return nil
	}
	l := losses{list: append(append([]Loss(nil), p.reqLost...), p.respLost...)}
	return l.sorted()
}

// setRespLosses records the response losses of a reader and writer.
func (p *pairConverter) setRespLosses(r Reader, w Writer) {
	list := append(Losses(r), Losses(w)...)
	p.mu.Lock()
	p.respLost = list
	p.mu.Unlock()
}

// pairStream feeds the upstream's events through a Reader into a Writer,
// as the bytes they are on the wire.
type pairStream struct {
	p   *pairConverter
	r   Reader
	w   Writer
	err error // of opening them
	buf []byte
}

func (s *pairStream) Event(ev Event) ([]Event, error) {
	if s.err != nil {
		return nil, s.err
	}
	s.buf = AppendSSE(s.buf[:0], ev)
	ds, err := s.r.Feed(s.buf)
	if err != nil {
		return nil, err
	}
	out, err := s.w.Write(ds)
	if err != nil {
		return nil, err
	}
	return sseEvents(out), nil
}

func (s *pairStream) Flush() ([]Event, error) {
	if s.err != nil {
		return nil, s.err
	}
	defer s.p.setRespLosses(s.r, s.w)
	ds, err := s.r.Close()
	if err != nil {
		return nil, err
	}
	out, err := s.w.Write(ds)
	if err != nil {
		return nil, err
	}
	end, err := s.w.Close()
	evs := sseEvents(append(out, end...))
	if err != nil {
		return evs, err
	}
	if f := s.Failed(); f != nil {
		return evs, &StreamError{UpstreamError: *f}
	}
	return evs, nil
}

// Failed is the error the writer ended the stream with, nil when none.
func (s *pairStream) Failed() *UpstreamError {
	if f, ok := s.w.(interface{ failed() *UpstreamError }); ok {
		return f.failed()
	}
	return nil
}

// sseEvents returns the events of a writer's bytes.
func sseEvents(b []byte) []Event {
	var out []Event
	var f sseFramer
	_ = f.feed(b, func(ev Event) error {
		ev.Data = bytes.Clone(ev.Data)
		out = append(out, ev)
		return nil
	})
	return out
}

// customInput returns the input of a custom tool call that went upstream
// as a function taking {"input": string}; other arguments stay as they are.
func customInput(args string) string {
	var v struct {
		Input *string `json:"input"`
	}
	if json.Unmarshal([]byte(args), &v) != nil || v.Input == nil {
		return args
	}
	return *v.Input
}

// isWrappedCustom reports whether b is a call of one of the custom tools.
func isWrappedCustom(b *Block, tools map[string]bool) bool {
	return b.Kind == BlockToolCall && b.ToolKind == ToolFunction && tools[b.ToolName]
}

// customStream turns the wrapped calls of the client's custom tools back
// into custom calls: the arguments of a wrapped call are held until its
// block stops.
type customStream struct {
	tools map[string]bool
	buf   map[int]*strings.Builder
}

func newCustomStream(tools map[string]bool) customStream {
	return customStream{tools: tools, buf: map[int]*strings.Builder{}}
}

func (c *customStream) apply(ds []Delta) []Delta {
	if len(c.tools) == 0 {
		return ds
	}
	out := make([]Delta, 0, len(ds))
	for _, d := range ds {
		sb, held := c.buf[d.Index]
		switch {
		case d.Op == DeltaBlockStart && isWrappedCustom(d.Block, c.tools):
			b := *d.Block
			b.ToolKind = ToolCustom
			d.Block = &b
			c.buf[d.Index] = &strings.Builder{}
		case d.Op == DeltaArgs && held:
			sb.WriteString(d.Text)
			continue
		case d.Op == DeltaBlockStop && held:
			delete(c.buf, d.Index)
			if in := customInput(sb.String()); in != "" {
				out = append(out, Delta{Op: DeltaArgs, Index: d.Index, Text: in})
			}
		}
		out = append(out, d)
	}
	return out
}
