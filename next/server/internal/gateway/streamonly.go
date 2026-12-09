package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/usagerules"
)

// Upstreams that only accept streaming requests (CONTRACTS §83; stage 3 of
// the reply pipeline, answer.go).
//
// An account type lists such upstream protocols in
// AccountPlatform.streamOnly. A non-streaming request routed to one of them is
// sent upstream with the endpoint's streamPath set to true (upstreamBody,
// before the plugin's Execute; the plugin hands the flag back unchanged).
// The SSE answer is read here, before anything reaches the client, and turned
// back into what a non-streaming upstream would have answered: the Reader of
// the upstream's protocol reads the stream, and the reply it adds up to
// becomes the JSON body (collectReply). The attempt then goes on through the
// ordinary non-streaming path (JSON usage rules, conversion to the client
// protocol, the record with stream=false, billing). Error events are
// upstream errors and go to the plugin's ClassifyError like an HTTP error,
// as the upstream sent them.

// forcesStream reports whether this request goes upstream as a stream
// although the client did not ask for one.
func (c *call) forcesStream(rt *typeRoute) bool {
	return rt != nil && rt.streamOnly && !c.stream && !c.ep.WebSocket() && !c.ep.TaskSubmit()
}

// forceStreamPath sets the stream flag of body at path to true.
func forceStreamPath(body []byte, path string) ([]byte, error) {
	if gjson.GetBytes(body, path).Type == gjson.True {
		return body, nil
	}
	return sjson.SetBytes(body, path, true)
}

// streamOnlyAnswer is what an SSE answer of a stream-only upstream amounts to:
// a JSON response body, or the failure the stream is instead.
type streamOnlyAnswer struct {
	streamFailure
	body []byte
}

var errStreamOnlyUnfinished = errors.New("upstream stream ended before response.completed")

// replyCollector collects the stream of one reply of a protocol into the
// JSON body the protocol answers without streaming: its Reader reads the
// stream, and the body is the reply as the upstream gave it whole
// (convert.Verbatim), else the one the protocol's Writer writes from the
// reader's events.
type replyCollector struct {
	r convert.Reader
	w convert.Writer
	replyState
	// blocks: the reader gave a block of the reply.
	blocks bool
	// written is what the writer gave so far: a writer of one body may
	// write it with the finish, not at its close.
	written []byte
	// usage is the last usage object an event of a chunked protocol
	// carried (chunkUsagePath, formfit.go): the reply's usage as the
	// upstream counted it, which body puts in place of the writer's.
	chunked bool
	usage   []byte
}

// newReplyCollector is the collector of a protocol, of a chunked endpoint
// (typeRoute.chunked) or not; ok is false for a protocol the registry does
// not read and write.
func (g *Gateway) newReplyCollector(ctx context.Context, protocol string, chunked bool) (*replyCollector, bool) {
	out, _, readable := g.conv.Registry().Outbound(protocol)
	in, _, writable := g.conv.Registry().Inbound(protocol)
	if !readable || !writable {
		return nil, false
	}
	r, err := out.NewReader(convert.ReadOpen{Ctx: ctx, Stream: true})
	if err != nil {
		return nil, false
	}
	w, err := in.NewWriter(convert.WriteOpen{Ctx: ctx})
	return &replyCollector{r: r, w: w, chunked: chunked}, err == nil
}

// see notes the usage an event of a chunked protocol carries.
func (k *replyCollector) see(data []byte) {
	if !k.chunked {
		return
	}
	if u := gjson.GetBytes(data, chunkUsagePath); u.IsObject() {
		k.usage = append(k.usage[:0], u.Raw...)
	}
}

// add takes the events a step of the reader gave.
func (k *replyCollector) add(ds []convert.Delta, err error) error {
	if err != nil {
		return err
	}
	k.note(ds)
	k.blocks = k.blocks || slices.ContainsFunc(ds, func(d convert.Delta) bool { return d.Op == convert.DeltaBlockStart })
	out, err := k.w.Write(ds)
	k.written = append(k.written, out...)
	return err
}

// errNoReply is a reply whose upstream gives it whole at the end of the
// stream (convert.Verbatim) and gave neither that nor a single block: there
// is nothing to answer, and an empty 200 would be paid for.
var errNoReply = errors.New("upstream terminal event carries no response object")

// body is the JSON reply, once the reply finished: the upstream's own, else
// the one the writer writes from the blocks the stream gave, errNoReply
// when a Verbatim upstream gave neither.
func (k *replyCollector) body() ([]byte, error) {
	if v, ok := k.r.(convert.Verbatim); ok {
		if body := v.Reply(); body != nil {
			return body, nil
		}
		if !k.blocks {
			return nil, errNoReply
		}
	}
	end, err := k.w.Close()
	body := append(k.written, end...)
	if err == nil && k.usage != nil {
		if out, serr := sjson.SetRawBytes(body, chunkUsagePath, k.usage); serr == nil {
			body = out
		}
	}
	return body, err
}

// readStreamOnly reads the SSE answer of a stream-only upstream into k. An
// error event ends it as the failure the event names (an error only the
// reader knows is answered in errorFormat, the upstream's); a stream that
// ends before the reply finished, or cannot be read as the protocol, is
// broken; a terminal event with neither a response object nor a block
// before it is a 502 (errNoReply).
func readStreamOnly(rd io.Reader, k *replyCollector, errorFormat string) streamOnlyAnswer {
	r := newSSEReader(rd, 64<<10, false)
	broken := func(err error) streamOnlyAnswer {
		return streamOnlyAnswer{streamFailure: streamFailure{broken: err}}
	}
	var frame []byte
	for !k.ended {
		event, data, err := r.next()
		if err == io.EOF {
			if err = k.add(k.r.Close()); err == nil && !k.ended {
				err = errStreamOnlyUnfinished
			}
			if err != nil {
				return broken(err)
			}
			break
		}
		if err != nil {
			return broken(err)
		}
		if name := usagerules.EventName(event, data); streamErrorEvent(name, data) {
			return streamOnlyAnswer{streamFailure: errorEventFailure(name, data)}
		}
		k.see(data)
		frame = convert.AppendSSE(frame[:0], convert.Event{Name: event, Data: data})
		if err := k.add(k.r.Feed(frame)); err != nil {
			return broken(err)
		}
	}
	if f := k.failure; f != nil {
		status, body := failedAnswer(errorFormat, f)
		return streamOnlyAnswer{streamFailure: streamFailure{status: status, errBody: body}}
	}
	body, err := k.body()
	if err == errNoReply {
		errBody, _ := json.Marshal(map[string]any{"error": map[string]any{"message": err.Error()}})
		return streamOnlyAnswer{streamFailure: streamFailure{status: http.StatusBadGateway, errBody: errBody}}
	}
	if err != nil {
		return broken(err)
	}
	return streamOnlyAnswer{body: body}
}

// streamOnlyError turns an error event into the HTTP status it carries and
// the body a non-streaming upstream would have answered with:
// {"error": <the event's error object>}. Without a status the event is a 502,
// unless it is a request error (streamOnlyRequestError): a 400.
func streamOnlyError(name string, data []byte) (int, []byte) {
	path := "error"
	if name == "response.failed" {
		path = "response.error"
	}
	detail := gjson.GetBytes(data, path)
	status := http.StatusBadGateway
	if s := gjson.GetBytes(data, "status"); s.Type == gjson.Number && s.Int() >= 400 && s.Int() <= 599 {
		status = int(s.Int())
	} else if streamOnlyRequestError(data, detail) {
		status = http.StatusBadRequest
	}
	switch {
	case detail.IsObject():
		return status, append(append([]byte(`{"error":`), detail.Raw...), '}')
	case detail.Type == gjson.String:
		out, _ := sjson.SetBytes([]byte(`{}`), "error.message", detail.Str)
		return status, out
	}
	// A Responses "error" event names code, message and param at the top.
	out := []byte(`{"error":{}}`)
	for _, k := range []string{"type", "code", "message", "param"} {
		v := gjson.GetBytes(data, k)
		if !v.Exists() || (k == "type" && v.Str == name) {
			continue
		}
		out, _ = sjson.SetRawBytes(out, "error."+k, []byte(v.Raw))
	}
	if !gjson.GetBytes(out, "error.message").Exists() {
		msg := "upstream stream error"
		if name == "response.failed" {
			msg = "upstream response failed"
		}
		out, _ = sjson.SetBytes(out, "error.message", msg)
	}
	return status, out
}

// streamOnlyRequestError reports whether an error event without a status
// rejects the request itself: its type (error.type, response.error.type or
// the event's own type) is invalid_request_error and its code does not name
// the account (canon.AccountErrorCode: over HTTP such a code comes with a 401
// or 403, so the event stays a 502 and the attempt moves to another
// account). Upstreams answer such a request the same way on every account
// (for example text.format json_object without the word "json" in the
// input), so it goes back to the client as a 400 instead of failing over.
func streamOnlyRequestError(data []byte, detail gjson.Result) bool {
	typ, code := gjson.GetBytes(data, "type"), gjson.GetBytes(data, "code")
	if detail.IsObject() {
		typ, code = detail.Get("type"), detail.Get("code")
	}
	return typ.Str == "invalid_request_error" && !canon.AccountErrorCode(code.Str)
}

// collectStreamOnly reads the SSE answer of a stream-only upstream and either
// makes the JSON reply the answer for the non-streaming path (failed false)
// or returns the attempt's result (failed true). An upstream that answered
// JSON after all is left untouched.
//
// The upstream answered and is producing while it is read, so a client that
// leaves meanwhile is a hang-up of an answered request (CONTRACTS §25.8):
// under "continue" the stream is read on to its end and the JSON answer
// billed, otherwise the request pays the estimate.
func (c *call) collectStreamOnly(ctx, uctx context.Context, x *execution, ans *answer) (res attemptResult, failed bool) {
	if !ans.sse() {
		return attemptResult{}, false
	}
	c.drain.arm()
	k, ok := c.g.newReplyCollector(uctx, x.rt.upstream, x.rt.chunked)
	if !ok {
		return c.failStream(ctx, uctx, x, ans, streamFailure{broken: fmt.Errorf("no converter reads and writes %s: its stream cannot be collected", x.rt.upstream)})
	}
	collected := readStreamOnly(ans.Body, k, x.rt.errorFormat)
	if res, failed := c.failStream(ctx, uctx, x, ans, collected.streamFailure); failed {
		return res, true
	}
	ans.setJSON(collected.body)
	return attemptResult{}, false
}
