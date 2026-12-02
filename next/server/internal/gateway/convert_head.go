package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// Holding a converted answer until it has content (CONVERT-MATRIX §9.5).
//
// A Gemini upstream may answer 200 and then end the reply without a usable
// answer: MALFORMED_FUNCTION_CALL and the other tool call finish reasons,
// or an empty reply. The converter makes these a retryable failure
// (convert.UpstreamError.Retryable). Relayed as it comes, the client would
// have its 200 before the failure, and the attempt could no longer move to
// another account. A converted answer from a Gemini upstream is therefore
// held until the converter has produced content (convert.HeadReporter;
// reasoning counts, so the first thinking delta is never delayed). A
// failure before that - retryable, an error the upstream sent in the
// stream, or a stream that ended - is an upstream error answer: the plugin
// classifies it and the failure policy tries another account or returns
// it (to an Anthropic client in Anthropic's envelope, preserveHTTPError).
// Once content is out, a failure ends the stream with the client
// protocol's error event and the request is recorded failed, as before
// (forward). A JSON answer is converted before anything is written, so its
// failure is held the same way.

// heldJSON is a converted JSON answer read before forward, for
// forwardJSONConverted to write.
type heldJSON struct {
	raw, out []byte
	err      error
}

// holdsConvertedHead reports whether the answers of route rt are held: a
// conversion whose upstream is Gemini, on an endpoint that is not a task
// submission (whose answer is the task, not content).
func (c *call) holdsConvertedHead(rt *typeRoute) bool {
	if c.ep.TaskSubmit() {
		return false
	}
	return rt.conv != nil && strings.HasPrefix(rt.upstream, manifest.PlatformGemini+".")
}

// holdConvertedHead holds the answer of a converting route until it has
// content (see above). failed reports an attempt that ended there;
// otherwise the answer is left for forward.
func (c *call) holdConvertedHead(ctx, uctx context.Context, x *execution, resp *http.Response) (attemptResult, bool) {
	c.heldJSON = nil
	if !c.holdsConvertedHead(x.rt) {
		return attemptResult{}, false
	}
	if !isSSE(resp.Header.Get("Content-Type")) {
		return c.holdConvertedJSON(ctx, x, resp)
	}
	probe, ok := x.rt.conv.NewStream().(convertedProbe)
	if !ok {
		return attemptResult{}, false
	}
	c.drain.arm()
	r := newSSEReader(resp.Body, headBufferSize, true)
	fail, err := readConvertedHead(r, probe)
	if err != nil {
		return c.failStream(ctx, uctx, x, resp, streamFailure{broken: err})
	}
	if fail != nil {
		return c.failConverted(ctx, x, resp, fail), true
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{r.rest(), resp.Body}
	return attemptResult{}, false
}

// convertedProbe is a stream converter that reports its head: the held
// events go through one that is then dropped, and forward converts them
// again with its own.
type convertedProbe interface {
	convert.StreamConverter
	convert.HeadReporter
}

// readConvertedHead feeds r's events to probe until it has content or
// failed; fail is that failure. err is a read error other than the
// stream's end; at the end the probe is flushed, which reports a stream cut
// before content as a failure. A conversion error ends the hold with
// neither: forward meets the rest as before. The hold has no fixed time or
// size limit (CONTRACTS §112.16); only the stream idle timeout and the
// upstream deadline bound it.
func readConvertedHead(r *sseReader, probe convertedProbe) (fail *convert.UpstreamError, err error) {
	for {
		event, data, rerr := r.next()
		var cerr error
		switch {
		case rerr == io.EOF:
			_, cerr = probe.Flush()
		case rerr != nil:
			return nil, rerr
		default:
			_, cerr = probe.Event(convert.Event{Name: event, Data: data})
		}
		if f := headVerdict(probe, cerr); f != nil || probe.Answered() || cerr != nil || rerr != nil {
			return f, nil
		}
	}
}

// headVerdict is the failure a probe reports before content, nil when it
// has none or answered first. A *convert.StreamError from Flush is such a
// failure; any other conversion error is left to forward.
func headVerdict(probe convertedProbe, cerr error) *convert.UpstreamError {
	if probe.Answered() {
		return nil
	}
	if f := probe.Failed(); f != nil {
		return f
	}
	var se *convert.StreamError
	if errors.As(cerr, &se) {
		return &se.UpstreamError
	}
	return nil
}

// holdConvertedJSON converts a JSON answer before anything is written: a
// retryable failure is the attempt's upstream error answer; anything else
// is kept for forwardJSONConverted. The read is armed like forward's: a
// client that leaves meanwhile does not cancel an answer its disconnect
// policy reads on for the upstream's usage.
func (c *call) holdConvertedJSON(ctx context.Context, x *execution, resp *http.Response) (attemptResult, bool) {
	c.drain.arm()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		// forward reads the rest and meets the error again.
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(raw), resp.Body), resp.Body}
		return attemptResult{}, false
	}
	out, cerr := x.rt.conv.Response(raw)
	var re *convert.RetryableError
	if errors.As(cerr, &re) {
		return c.failConverted(ctx, x, resp, &re.UpstreamError), true
	}
	c.heldJSON = &heldJSON{raw: raw, out: out, err: cerr}
	return attemptResult{}, false
}

// failConverted makes the failure f of a held answer the attempt's
// upstream error answer (failedAnswer).
func (c *call) failConverted(ctx context.Context, x *execution, resp *http.Response, f *convert.UpstreamError) attemptResult {
	status, body := failedAnswer(f)
	return c.upstreamFailure(ctx, x, status, jsonHeader(resp.Header), &upstreamErrorBody{prefix: body})
}

// failedAnswer is the HTTP status and Google style error body of a failure
// a Gemini answer held before content amounts to. A retryable failure is a
// 502 UNAVAILABLE (an Anthropic client gets overloaded_error, as in the
// stream); an upstream error keeps its status, 500 when it has none.
func failedAnswer(f *convert.UpstreamError) (int, []byte) {
	status, name := f.Status, f.Type
	switch {
	case f.Retryable:
		status, name = http.StatusBadGateway, "UNAVAILABLE"
	case status < 400 || status > 599:
		status = http.StatusInternalServerError
	}
	detail := map[string]any{"code": status, "message": f.Message}
	if googleStatusRe.MatchString(name) {
		detail["status"] = name
	}
	body, _ := json.Marshal(map[string]any{"error": detail})
	return status, body
}
