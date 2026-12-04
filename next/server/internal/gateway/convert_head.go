package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// Holding a converted answer until it has content (stage 5 of the reply
// pipeline, answer.go; CONVERT-MATRIX §9.5).
//
// An upstream may answer 200 and then end the reply without a usable
// answer: an error it sends in the stream, a reply Gemini ends with
// MALFORMED_FUNCTION_CALL or empty (convert.UpstreamError.Retryable), a
// stream that just stops. Relayed as it comes, the client would have its
// 200 before the failure, and the attempt could no longer move to another
// account. The answer of every route converting through the IR is
// therefore held until its Reader gives content: a block of any kind or
// the reply's finish (replyState; reasoning counts, so the first thinking
// delta is never delayed). A failure before that is an upstream error
// answer: the plugin classifies it and the failure policy tries another
// account or returns it, rendered in the client's protocol
// (preserveHTTPError). Once content is out, a failure ends the stream with
// the client protocol's error event and the request is recorded failed
// (forward). A JSON answer is converted before anything is written, so its
// failure is held the same way.
//
// The judgment is made on IR events, so it is the same for every protocol
// with a Reader, a plugin's included. A transition converter gives no IR
// events: its answers are not held here (the Responses streams they read
// are held by holdStreamHead).

// heldJSON is a converted JSON answer read before forward, for
// forwardJSONConverted to write.
type heldJSON struct {
	raw, out []byte
	err      error
}

// holdsConvertedHead reports whether the answers of route rt are held, and
// gives the conversion they go through: one through the IR, on an endpoint
// that is not a task submission (whose answer is the task, not content).
func (c *call) holdsConvertedHead(rt *typeRoute) (convert.Replier, bool) {
	if c.ep.TaskSubmit() {
		return nil, false
	}
	conv, ok := rt.conv.(convert.Replier)
	return conv, ok
}

// holdConvertedHead holds the answer of a converting route until it has
// content (see above). failed reports an attempt that ended there;
// otherwise the answer is left for forward.
func (c *call) holdConvertedHead(ctx, uctx context.Context, x *execution, ans *answer) (attemptResult, bool) {
	c.heldJSON = nil
	conv, held := c.holdsConvertedHead(x.rt)
	if !held {
		return attemptResult{}, false
	}
	c.drain.arm()
	if !ans.sse() {
		return c.holdConvertedJSON(ctx, x, ans, conv)
	}
	// A reader of its own reads the head; forward reads it again, with the
	// rest, through the one it writes from.
	// What the probe holds (a plugin's reader: a stream) goes with the hold.
	pctx, release := context.WithCancel(uctx)
	defer release()
	probe, _, err := conv.Reply(pctx, true, 0)
	if err != nil {
		return attemptResult{}, false
	}
	head, state, err := readConvertedHead(ans.Body, probe)
	if err != nil {
		return c.failStream(ctx, uctx, x, ans, streamFailure{broken: err})
	}
	if f := state.headFailure(); f != nil {
		return c.failConverted(ctx, x, ans, f), true
	}
	ans.unread(bytes.NewReader(head))
	return attemptResult{}, false
}

// readConvertedHead feeds body to probe until the reply has content or
// ended, and returns the bytes read and the reply's state. A stream that
// ends before content was cut: a failure. err is a read error other than
// the stream's end. A conversion error ends the hold with neither: forward
// meets it again. The hold has no fixed time or size limit (CONTRACTS
// §112.16); only the stream idle timeout and the upstream deadline bound
// it.
func readConvertedHead(body io.Reader, probe convert.Reader) (head []byte, s replyState, err error) {
	buf := make([]byte, headBufferSize)
	for {
		n, rerr := body.Read(buf)
		head = append(head, buf[:n]...)
		ds, cerr := probe.Feed(buf[:n])
		s.note(ds)
		switch {
		case cerr != nil || s.content || s.ended:
			return head, s, nil
		case rerr == io.EOF:
			if ds, cerr = probe.Close(); cerr == nil {
				s.note(ds)
				s.cut()
			}
			return head, s, nil
		case rerr != nil:
			return head, s, rerr
		}
	}
}

// holdConvertedJSON converts a JSON answer before anything is written: a
// reply that failed is the attempt's upstream error answer; anything else
// is kept for forwardJSONConverted. A client that leaves meanwhile does not
// cancel an answer its disconnect policy reads on for the upstream's usage
// (the read is armed like forward's).
func (c *call) holdConvertedJSON(ctx context.Context, x *execution, ans *answer, conv convert.Replier) (attemptResult, bool) {
	raw, err := io.ReadAll(ans.Body)
	if err != nil {
		// forward reads the rest and meets the error again.
		ans.unread(bytes.NewReader(raw))
		return attemptResult{}, false
	}
	held := &heldJSON{raw: raw}
	c.heldJSON = held
	t, err := newIRReply(c.replyContext(), conv, false, 0)
	if err != nil {
		held.err = err
		return attemptResult{}, false
	}
	ds, err := t.read(raw)
	if err != nil {
		held.err = err
		return attemptResult{}, false
	}
	if f := t.failure; f != nil {
		c.heldJSON = nil
		return c.failConverted(ctx, x, ans, f), true
	}
	held.out, held.err = t.finish(ds)
	c.conversion.replyLost = t.losses()
	return attemptResult{}, false
}

// failConverted makes the failure f of a held answer the attempt's
// upstream error answer (failedAnswer), in the upstream's own error format:
// the plugin classifies it as if the upstream had answered it.
func (c *call) failConverted(ctx context.Context, x *execution, ans *answer, f *convert.UpstreamError) attemptResult {
	status, body := failedAnswer(x.rt.errorFormat, f)
	return c.upstreamFailure(ctx, x, status, jsonHeader(ans.Header), &upstreamErrorBody{prefix: body})
}

// failedAnswer is the HTTP status and error body, in an error format, of a
// failure an answer held before content amounts to: the error answer the
// upstream would have given over HTTP, so the plugin classifies it alike. A
// retryable failure is a 502 the format's word for "try again" names
// (Google's UNAVAILABLE, Anthropic's overloaded_error). An upstream error
// keeps its type and its status; an error event that carries no status
// (Anthropic's and OpenAI's never do) has the one its type stands for
// (errorTypeStatus: overloaded_error a 529, rate_limit_error a 429,
// invalid_request_error a 400), 500 when the type says nothing.
func failedAnswer(format string, f *convert.UpstreamError) (int, []byte) {
	status, typ := failedStatus(f), f.Type
	if f.Retryable {
		typ = ""
	}
	var body any
	switch strings.ToLower(format) {
	case FormatGemini:
		detail := map[string]any{"code": status, "message": f.Message}
		if name := failedGoogleStatus(f); name != "" {
			detail["status"] = name
		}
		body = map[string]any{"error": detail}
	case FormatAnthropic:
		if f.Retryable {
			typ = "overloaded_error"
		}
		body = map[string]any{"type": "error", "error": map[string]any{"type": firstNonEmpty(typ, anthropicType(status)), "message": f.Message}}
	case FormatOpenAI:
		body = map[string]any{"error": map[string]any{"message": f.Message, "type": firstNonEmpty(typ, openaiType(status)), "code": nil, "param": nil}}
	default:
		body = map[string]any{"error": map[string]any{"message": f.Message}}
	}
	raw, _ := json.Marshal(body)
	return status, raw
}

// failedStatus is the HTTP status of a failure: 502 for one to retry, its
// own, else the one its type stands for, else 500.
func failedStatus(f *convert.UpstreamError) int {
	switch {
	case f.Retryable:
		return http.StatusBadGateway
	case f.Status >= 400 && f.Status <= 599:
		return f.Status
	}
	if status, ok := errorTypeStatus[f.Type]; ok {
		return status
	}
	return http.StatusInternalServerError
}

// errorTypeStatus is the HTTP status an error type stands for, in the words
// of the three error formats: the status the API answers such an error with
// over HTTP, for the error events of a stream, which carry the type alone.
var errorTypeStatus = map[string]int{
	"invalid_request_error": http.StatusBadRequest,
	"authentication_error":  http.StatusUnauthorized,
	"invalid_api_key":       http.StatusUnauthorized,
	"billing_error":         http.StatusPaymentRequired,
	"permission_error":      http.StatusForbidden,
	"not_found_error":       http.StatusNotFound,
	"request_too_large":     http.StatusRequestEntityTooLarge,
	"rate_limit_error":      http.StatusTooManyRequests,
	"rate_limit_exceeded":   http.StatusTooManyRequests,
	"insufficient_quota":    http.StatusTooManyRequests,
	"api_error":             http.StatusInternalServerError,
	"server_error":          http.StatusInternalServerError,
	"timeout_error":         http.StatusGatewayTimeout,
	"overloaded_error":      statusOverloaded,

	"INVALID_ARGUMENT":    http.StatusBadRequest,
	"FAILED_PRECONDITION": http.StatusBadRequest,
	"OUT_OF_RANGE":        http.StatusBadRequest,
	"UNAUTHENTICATED":     http.StatusUnauthorized,
	"PERMISSION_DENIED":   http.StatusForbidden,
	"NOT_FOUND":           http.StatusNotFound,
	"RESOURCE_EXHAUSTED":  http.StatusTooManyRequests,
	"INTERNAL":            http.StatusInternalServerError,
	"UNAVAILABLE":         http.StatusServiceUnavailable,
	"DEADLINE_EXCEEDED":   http.StatusGatewayTimeout,
}

// failedGoogleStatus is the Google status name of a failure: UNAVAILABLE
// for one to retry, else the upstream's own when it is one.
func failedGoogleStatus(f *convert.UpstreamError) string {
	switch {
	case f.Retryable:
		return "UNAVAILABLE"
	case googleStatusRe.MatchString(f.Type):
		return f.Type
	}
	return ""
}
