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

// answersInForm reports whether the answers of the endpoint are replies
// the gateway reshapes to the client's form: not a WebSocket's, not a task
// submission's (whose answer is the task).
func (c *call) answersInForm() bool { return !c.ep.WebSocket() && !c.ep.TaskSubmit() }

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
		if err := expandWhole(uctx, reg, x.rt.upstream, ans); err != nil {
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

// A protocol with a form sibling (core.FormSibling: the two Gemini
// protocols, CONTRACTS §155) answers one reply whole or as a stream whose
// every event is a piece of that reply in the same shape, the usage so far
// at chunkUsagePath. Its whole reply is then a stream of one event, and the
// usage of a stream is that of its last event carrying it: the gateway
// reshapes such a reply without losing what the IR has no place for (the
// usage by modality the image tokens are billed by, CONTRACTS §154.6;
// grounding, safety ratings).
const chunkUsagePath = "usageMetadata"

// chunked reports a protocol whose whole reply is one event of its stream.
func chunked(protocol string) bool { return core.FormSibling(protocol) != "" }

// expandWhole turns the JSON answer to a streaming request into the event
// stream of its protocol: the stream an upstream answering the reply at
// once would have sent, with its usage. err is a read error of the body;
// an answer the protocol cannot read as a reply is left as it is. The
// whole reply of a chunked protocol is its one event, as it is.
func expandWhole(ctx context.Context, reg *convert.Registry, protocol string, ans *answer) error {
	out, _, readable := reg.Outbound(protocol)
	in, _, writable := reg.Inbound(protocol)
	if !readable || !writable {
		return nil
	}
	raw, err := io.ReadAll(ans.Body)
	if err != nil {
		return err
	}
	keep := func() error { ans.unread(bytes.NewReader(raw)); return nil }
	if chunked(protocol) {
		var one bytes.Buffer
		if json.Compact(&one, raw) != nil || !bytes.HasPrefix(one.Bytes(), []byte("{")) {
			return keep()
		}
		ans.setSSE(convert.AppendSSE(nil, convert.Event{Data: one.Bytes()}))
		return nil
	}
	r, err := out.NewReader(convert.ReadOpen{Ctx: ctx})
	if err != nil {
		return keep()
	}
	// The usage goes in the stream as the gateway asks it of every
	// streaming upstream (CONVERT-MATRIX §9.1).
	w, err := in.NewWriter(convert.WriteOpen{Ctx: ctx, Stream: true,
		Request: &convert.Request{Reply: canon.ReplyOptions{IncludeUsage: true}}})
	if err != nil {
		return keep()
	}
	ds, err := r.Feed(raw)
	if err != nil {
		return keep()
	}
	end, err := r.Close()
	if err != nil {
		return keep()
	}
	stream, err := convert.WriteAll(w, append(ds, end...))
	if err != nil {
		return keep()
	}
	ans.setSSE(stream)
	return nil
}
