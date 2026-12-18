package convert

import (
	"cmp"
	"context"
	"errors"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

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
	ctx      context.Context // of the request: a reply given no other is converted under it
	endpoint string          // the client's (Options.ClientEndpoint)
	req      *Request
	built    *Built
	reqLost  []Loss
	estimate func(context.Context, *Request) int64 // Options.InputEstimate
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
		ctx: opt.Ctx, endpoint: opt.ClientEndpoint, req: req, built: built, reqLost: lost, estimate: opt.InputEstimate}, built.Body, nil
}

// request takes a client request through the two sides; the losses are
// those of both.
func (p *pairConverter) request(body []byte, opt Options) (*Request, *Built, []Loss, error) {
	ctx := opt.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	req, parsed, err := p.in.Parse(ctx, ParseInput{Body: body, EndpointID: opt.ClientEndpoint, Headers: opt.Headers,
		PathParams: map[string]string{canon.ParamModel: opt.Model}, Signature: Signatures})
	if err != nil {
		return nil, nil, nil, err
	}
	req.SetSessionCacheKey(opt.SessionKey)
	built, err := p.out.Build(ctx, req, BuildOptions{
		EndpointID: opt.UpstreamEndpoint, Options: opt.ConversionOptions,
		UpstreamModel: opt.UpstreamModel, SignatureBinding: opt.SignatureBinding, NoSignatureReplay: opt.NoSignatureReplay,
		Fetch: opt.Fetch, ClaudeDefaultMaxTokens: opt.ClaudeDefaultMaxTokens,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return req, built, canon.SortLosses(append(parsed, built.Losses...)), nil
}

// Reply implements Replier.
func (p *pairConverter) Reply(ctx context.Context, stream bool, status int) (Reader, Writer, error) {
	if p.built == nil {
		return nil, nil, errUnbound
	}
	ctx = cmp.Or(ctx, p.ctx)
	r, err := p.out.NewReader(ReadOpen{Ctx: ctx, Stream: stream, Status: status, Built: p.built})
	if err != nil {
		return nil, nil, err
	}
	open := WriteOpen{Ctx: ctx, Stream: stream, EndpointID: p.endpoint, Request: p.req, Signature: Signatures}
	if stream && p.estimate != nil {
		estimate, req := p.estimate, p.req
		open.InputEstimate = func() int64 { return estimate(ctx, req) }
	}
	w, err := p.in.NewWriter(open)
	return r, w, err
}

// Response reads the complete upstream body and writes the client's.
func (p *pairConverter) Response(body []byte) ([]byte, error) {
	r, w, err := p.Reply(nil, false, 0)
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
	return WriteAll(w, ds)
}

// NewStream starts a new reader and writer.
func (p *pairConverter) NewStream() StreamConverter {
	r, w, err := p.Reply(nil, true, 0)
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
	return canon.SortLosses(append(append([]Loss(nil), p.reqLost...), p.respLost...))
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
	return canon.ParseSSE(out), nil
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
	evs := canon.ParseSSE(append(out, end...))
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
	if f, ok := s.w.(interface{ Failed() *UpstreamError }); ok {
		return f.Failed()
	}
	return nil
}
