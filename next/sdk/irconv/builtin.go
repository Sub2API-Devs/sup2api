package irconv

import (
	"errors"
	"net/http"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
)

// ProtocolInfo describes a built-in protocol.
type ProtocolInfo struct {
	// Name is the protocol, e.g. "anthropic.messages".
	Name string
	// Family is the platform of the protocol ("openai", "anthropic",
	// "gemini"): signatures and sealed reasoning only go back to their
	// family.
	Family string
	// API names what the protocol is a protocol of when several are
	// (gemini.embed and gemini.batch_embed); protocols of one API are no
	// conversion.
	API string
	// Task is what the protocol's requests ask for: a reply, embeddings, a
	// count. Sides only convert within one task.
	Task canon.Task
	// InboundOnly: the protocol has no outbound side (gemini.embed: an
	// embedding request to Gemini goes to batchEmbedContents).
	InboundOnly bool
	// Needs are the capabilities (canon.CapImageOutput) the inbound side
	// needs of an outbound side, Offers those the outbound side offers:
	// an image request only converts to an upstream answering images.
	Needs, Offers []string
}

// Protocols lists the built-in protocols, by name.
func Protocols() []ProtocolInfo {
	var out []ProtocolInfo
	for _, p := range canon.Builtins() {
		out = append(out, ProtocolInfo{Name: p.Name, Family: canon.PlatformOf(p.Name), API: p.API, Task: p.Task, InboundOnly: p.Outbound == nil,
			Needs: p.Needs, Offers: p.Offers})
	}
	return out
}

// BuiltinInbound returns the inbound side of a built-in protocol
// (Protocols).
func BuiltinInbound(protocol string) (Inbound, bool) {
	p, ok := canon.Builtin(protocol)
	if !ok {
		return nil, false
	}
	return inbound{p.Inbound}, true
}

// BuiltinOutbound returns the outbound side of a built-in protocol; false
// for one that has none.
func BuiltinOutbound(protocol string) (Outbound, bool) {
	p, ok := canon.Builtin(protocol)
	if !ok || p.Outbound == nil {
		return nil, false
	}
	return outbound{p.Outbound}, true
}

// inbound is a built-in inbound side on the wire format.
type inbound struct{ side canon.Inbound }

func (in inbound) Parse(ctx *Context, body []byte) (*irv1.Request, []*irv1.Loss, error) {
	header := http.Header{}
	for k, v := range ctx.Headers {
		header.Set(k, v)
	}
	req, lost, err := in.side.Parse(ctx, canon.ParseInput{Body: body, EndpointID: ctx.EndpointID, PathParams: ctx.PathParams, Headers: header})
	if err != nil {
		return nil, nil, wireError(err)
	}
	return irwire.EncodeRequest(req, irwire.Envelope{Version: ctx.IRVersion}), irwire.EncodeLosses(lost), nil
}

func (in inbound) NewWriter(ctx *Context, open WriteOpen) (Writer, error) {
	o := canon.WriteOpen{Stream: open.Stream, EndpointID: ctx.EndpointID}
	if open.Request != nil {
		req, _, err := irwire.DecodeRequest(open.Request)
		if err != nil {
			return nil, err
		}
		o.Request = req
	}
	if open.ClientModel != "" {
		// The model the reply names, also for a writer opened without the
		// request (a converter served to the host).
		if o.Request == nil {
			o.Request = &canon.Request{}
		}
		o.Request.Model = open.ClientModel
	}
	w, err := in.side.NewWriter(o)
	if err != nil {
		return nil, err
	}
	return &writer{w: w}, nil
}

// outbound is a built-in outbound side on the wire format.
type outbound struct{ side canon.Outbound }

func (out outbound) Build(ctx *Context, req *irv1.Request, opt BuildOptions) (*Built, error) {
	c, env, err := irwire.DecodeRequest(req)
	if err != nil {
		return nil, err
	}
	built, err := out.side.Build(ctx, c, canon.BuildOptions{
		EndpointID: ctx.EndpointID, UpstreamModel: env.UpstreamModel, NoSignatureReplay: opt.NoSignatureReplay,
		Fetch: canon.MediaFetcher(opt.Fetch), ClaudeDefaultMaxTokens: opt.DefaultMaxTokens,
	})
	if err != nil {
		return nil, wireError(err)
	}
	// The parsed request's stream when the endpoint says nothing.
	stream := canon.EndpointStream(ctx.Protocol, ctx.EndpointID, c.Stream)
	return &Built{Body: built.Body, Losses: irwire.EncodeLosses(built.Losses), UpstreamStream: stream, state: built}, nil
}

func (out outbound) NewReader(_ *Context, open ReadOpen) (Reader, error) {
	o := canon.ReadOpen{Stream: open.Stream}
	if open.Built != nil {
		o.Built, _ = open.Built.state.(*canon.Built)
	}
	r, err := out.side.NewReader(o)
	if err != nil {
		return nil, err
	}
	return &reader{r: r}, nil
}

type reader struct {
	r   canon.Reader
	enc irwire.Encoder
}

func (r *reader) Feed(chunk []byte) ([]*irv1.Event, error) {
	ds, err := r.r.Feed(chunk)
	return r.enc.Encode(ds), wireError(err)
}

func (r *reader) Close() ([]*irv1.Event, error) {
	ds, err := r.r.Close()
	return r.enc.Encode(ds), wireError(err)
}

// Losses implements LossReporter.
func (r *reader) Losses() []*irv1.Loss { return lossesOf(r.r) }

// lossesOf is what a built-in reader or writer reports lost.
func lossesOf(side any) []*irv1.Loss {
	lr, ok := side.(canon.LossReporter)
	if !ok {
		return nil
	}
	return irwire.EncodeLosses(lr.Losses())
}

type writer struct {
	w   canon.Writer
	dec irwire.Decoder
}

func (w *writer) Head() WriteHead {
	h := w.w.Head()
	return WriteHead{Status: h.Status, ContentType: h.ContentType}
}

func (w *writer) Write(events []*irv1.Event) ([]byte, error) {
	ds, err := w.dec.Decode(events)
	if err != nil {
		return nil, err
	}
	out, err := w.w.Write(ds)
	return out, wireError(err)
}

func (w *writer) Close() ([]byte, error) {
	out, err := w.w.Close()
	return out, wireError(err)
}

// Losses implements LossReporter.
func (w *writer) Losses() []*irv1.Loss { return lossesOf(w.w) }

// wireError is an error of the built-in units as this package's: the
// errors of canon are not part of the stable API.
func wireError(err error) error {
	var re *canon.RequestError
	var ue *canon.UpstreamError
	switch {
	case errors.As(err, &re):
		return &Reject{Reason: re.Error()}
	case errors.As(err, &ue):
		return &UpstreamError{Status: ue.Status, Type: ue.Type, Message: ue.Message, Code: ue.Code, Retryable: ue.Retryable}
	}
	return err
}
