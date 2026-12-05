package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// The form of an answer follows the client (stage 3 of the reply pipeline,
// answer.go): an upstream that answers a non-streaming request with an
// event stream, or a streaming one with a JSON body, is reshaped into what
// it should have answered, in its own protocol, before the rest of the
// pipeline (holding, conversion, usage rules) sees it. Without that the
// client would get a body of the form it did not ask for, and the usage
// rules of the other form would read nothing from it. A protocol the
// registry does not read and write is relayed as it came.
//
// The same reshaping serves a form conversion (CONTRACTS §155, §156): a
// client endpoint served by its form partner (core.ServesEndpoint,
// EndpointTarget.Form; routing.go addRoute), the endpoint of the same
// protocol taking the same request in the other stream mode. The request
// goes upstream as it is and the reply comes back in the upstream's form;
// nothing goes through the IR and nothing is lost. It is no conversion
// between two protocols: the core provides it, and the type's accounts
// serve it as they serve the protocol, with no extra protocol to open.

// answersInForm reports whether the answers of the endpoint are replies
// the gateway reshapes to the client's form: not a WebSocket's, not a task
// submission's (whose answer is the task).
func (c *call) answersInForm() bool { return core.AnswersInForm(c.ep) }

// fitAnswerForm reshapes an answer of the other form than the client's.
// failed reports an attempt that ended there (an event stream that failed
// or broke while it was collected); otherwise the answer goes on.
func (c *call) fitAnswerForm(ctx, uctx context.Context, x *execution, ans *answer) (attemptResult, bool) {
	if ans.Status < 200 || ans.Status > 299 {
		return attemptResult{}, false
	}
	switch reg := c.g.conv.Registry(); {
	case !c.stream && ans.sse():
		if !readsAndWrites(reg, x.rt.upstream) {
			return attemptResult{}, false
		}
		return c.collectStreamOnly(ctx, uctx, x, ans)
	case c.stream && !ans.sse():
		c.drain.arm()
		if err := expandWhole(uctx, reg, x.rt, ans); err != nil {
			return c.failStream(ctx, uctx, x, ans, streamFailure{broken: err})
		}
	}
	return attemptResult{}, false
}

// readsAndWrites reports whether the registry reads and writes replies of
// a protocol.
func readsAndWrites(reg *convert.Registry, protocol string) bool {
	_, _, readable := reg.Outbound(protocol)
	_, _, writable := reg.Inbound(protocol)
	return readable && writable
}

// An endpoint with a form partner (manifest.Endpoint.FormOf: the Gemini
// generation endpoints, CONTRACTS §155, §156) answers one reply whole or as
// a stream whose every event is a piece of that reply in the same shape,
// the usage so far at chunkUsagePath (typeRoute.chunked). Its whole reply
// is then a stream of one event, and the usage of a stream is that of its
// last event carrying it: the gateway reshapes such a reply without losing
// what the IR has no place for (the usage by modality the image tokens are
// billed by, CONTRACTS §154.6; grounding, safety ratings).
const chunkUsagePath = "usageMetadata"

// expandWhole turns the JSON answer to a streaming request on rt into the
// event stream of its upstream protocol: the stream an upstream answering
// the reply at once would have sent, with its usage. err is a read error of
// the body; an answer the protocol cannot read as a reply is left as it is.
func expandWhole(ctx context.Context, reg *convert.Registry, rt *typeRoute, ans *answer) error {
	out, _, readable := reg.Outbound(rt.upstream)
	in, _, writable := reg.Inbound(rt.upstream)
	if !readable || !writable {
		return nil
	}
	raw, err := io.ReadAll(ans.Body)
	if err != nil {
		return err
	}
	stream, ok := wholeAsStream(ctx, out, in, raw, rt.chunked)
	if !ok {
		ans.unread(bytes.NewReader(raw))
		return nil
	}
	ans.setSSE(stream)
	return nil
}

// wholeAsStream is the event stream of the whole reply raw, read by the
// outbound side of its protocol and written by the inbound side; false when
// the protocol cannot read raw as a reply. The whole reply of a chunked
// endpoint is its one event, as it is.
func wholeAsStream(ctx context.Context, out convert.Outbound, in convert.Inbound, raw []byte, chunked bool) ([]byte, bool) {
	if chunked {
		var one bytes.Buffer
		if json.Compact(&one, raw) != nil || !bytes.HasPrefix(one.Bytes(), []byte("{")) {
			return nil, false
		}
		return convert.AppendSSE(nil, convert.Event{Data: one.Bytes()}), true
	}
	r, err := out.NewReader(convert.ReadOpen{Ctx: ctx})
	if err != nil {
		return nil, false
	}
	// The usage goes in the stream as the gateway asks it of every
	// streaming upstream (CONVERT-MATRIX §9.1).
	w, err := in.NewWriter(convert.WriteOpen{Ctx: ctx, Stream: true,
		Request: &convert.Request{Reply: canon.ReplyOptions{IncludeUsage: true}}})
	if err != nil {
		return nil, false
	}
	ds, err := r.Feed(raw)
	if err != nil {
		return nil, false
	}
	end, err := r.Close()
	if err != nil {
		return nil, false
	}
	stream, err := convert.WriteAll(w, append(ds, end...))
	return stream, err == nil
}
