package gateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/observation"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/usagerules"
)

// convertError is a failure converting the upstream response to the client
// protocol.
type convertError struct{ err error }

func (e *convertError) Error() string { return "response conversion failed: " + e.err.Error() }
func (e *convertError) Unwrap() error { return e.err }

// forward relays a successful answer (answer.go: stages 1, 2, 4 and 6 of
// the reply pipeline). From here on bytes reach the client, so the attempt
// is final whatever happens. On a converting route the answer is converted
// to the endpoint protocol; usage is always read from the answer itself
// with the upstream protocol's rules.
//
// The declarative rules run here in every case. A relay that waits passes
// a capture (newUsageCapture; nil when the endpoint's usage is the core's)
// that keeps what its observation shows the plugin; the plugin reads it in
// the answer to its RelayUpstream call once forward has returned
// (waited.go) - never before. A relay that does not wait passes nil: no
// plugin reads its answer. upBody is the request as it went upstream; only
// its declared usageRequestFields are read from it, at the end, and the
// body itself is not kept.
func (c *call) forward(ctx context.Context, rt *typeRoute, acct *pluginv1.Account, ans *answer, upBody []byte, cap *usageCapture) attemptResult {
	core.ApplyProviderHeaders(c.c.Writer.Header(), ans.Header)
	for name, values := range ans.Extra {
		c.c.Writer.Header()[name] = values
	}
	u := newUsageAcc(rt.usage).WithLog("request_id", c.rid, "plugin", rt.binding.Plugin.Key,
		"platform", rt.platform, "protocol", rt.upstream)
	u.WithPrimaryModel(c.upstreamPrimaryModel)
	u.WithAttemptAccounting(hasRequestedAttemptUsage(rt, upBody))
	c.upstreamResponded = true
	c.rec.StatusCode = ans.Status
	c.rec.Success = true
	c.rec.ErrorType = ""
	c.rec.ErrorMessage = ""
	var err error
	sse := ans.sse()
	// The shape checked is the upstream's, before the gateway gave the
	// answer the client's form (formfit.go).
	c.checkResponseShape(ctx, rt, ans, ans.upstreamSSE())
	c.drain.arm()
	switch {
	case sse:
		err = c.forwardSSE(ctx, ans, u, rt.conv, cap)
	case rt.conv != nil:
		err = c.forwardJSONConverted(ans, u, cap, rt.conv)
	default:
		err = c.forwardJSON(ans, u, cap)
	}
	switch {
	case c.drain.served() && (err == nil || clientGone(ctx, err) || errors.Is(ans.cause(), errStreamIdleTimeout)):
		// The client had the final usage before it left, or before an
		// upstream that kept the stream open went idle: whatever it missed
		// after that, it was served.
		err = nil
	case err == nil && c.drain.outputDropped():
		// Nobody received the end of it. An upstream that finished has
		// reported its usage in full, which is billed as it stands
		// (settleCanceled); one that ended on an error event has not, and the
		// request falls back to the estimate like any other hang-up.
		c.drained = u.StreamError == ""
		err = errClientGone
	case err == nil && u.StreamError != "" && ctx.Err() != nil:
		// The client left and nobody read on: the exchange was cut for it.
		// A plugin writing the answer ends such a stream with the
		// protocol's error event, where an upstream's ends in a read error;
		// either way it ended for the client.
		err = errClientGone
	}
	c.rec.Tokens = u.Tokens()
	c.recordSegments(ctx, u)
	if len(u.Metrics) > 0 {
		c.rec.Metrics = u.Metrics
	}
	if u.Model != "" && (rt.echoModel || c.rec.UpstreamModel == "" && u.Model != c.model) {
		c.rec.UpstreamModel = u.Model
	}
	var cerr *convertError
	var serr *convert.StreamError
	switch {
	case err == nil:
		if u.StreamError != "" {
			c.rec.Success = false
			c.rec.ErrorType = errTypeUpstream
			c.rec.ErrorMessage = truncateUTF8(u.StreamError, 1000)
		}
	case errors.As(err, &cerr):
		c.rec.Success = false
		c.rec.ErrorType = errTypeUpstream
		c.rec.ErrorMessage = truncateUTF8(err.Error(), 1000)
		slog.WarnContext(ctx, "gateway: response conversion failed", "request_id", c.rid,
			"from", rt.upstream, "to", c.ep.Protocol, "err", cerr.err)
		if !c.c.Writer.Written() {
			c.rec.StatusCode = http.StatusBadGateway
			writeError(c.c, c.format, &gwError{Status: http.StatusBadGateway, Code: "upstream_error",
				Message: "upstream response could not be converted"})
		}
	case errors.As(err, &serr):
		// The converted stream ended with an error event it wrote: an
		// upstream error, a reply that failed retryably, or a cut stream.
		c.rec.Success = false
		c.rec.ErrorType = errTypeUpstream
		msg := u.StreamError
		if msg == "" {
			msg = serr.Message
		}
		c.rec.ErrorMessage = truncateUTF8(msg, 1000)
		slog.WarnContext(ctx, "gateway: converted stream ended with an error", "request_id", c.rid,
			"from", rt.upstream, "to", c.ep.Protocol, "status", serr.Status, "type", serr.Type,
			"retryable", serr.Retryable, "err", serr.Message)
	case errors.Is(err, errSpool):
		c.rec.Success = false
		c.rec.ErrorType = errTypeInternal
		c.rec.ErrorMessage = truncateUTF8(err.Error(), 1000)
	case clientGone(ctx, err):
		c.rec.Success = false
		c.rec.ErrorType = errTypeClientCanceled
		c.rec.StatusCode = statusClientClosed
		c.rec.ErrorMessage = "client canceled"
	default:
		// The client is still here: the answer was cut by a timeout, by the
		// upstream, or by the plugin writing it.
		cut := interruptionOf(ans, err)
		c.rec.Success = false
		c.rec.ErrorType = cut.errorType
		c.rec.ErrorMessage = truncateUTF8(cut.what+": "+cut.err.Error(), 1000)
		slog.WarnContext(ctx, "gateway: response interrupted", "request_id", c.rid, "reason", cut.reason, "source", ans.Source.String(), "err", cut.err)
		if !c.c.Writer.Written() {
			// Nothing reached the client: an answer, not the router's
			// 404 for a handler that wrote none.
			c.rec.StatusCode = http.StatusBadGateway
			writeError(c.c, c.format, &gwError{Status: http.StatusBadGateway, Code: "upstream_error",
				Message: "upstream response interrupted"})
		}
	}
	// The answer is written (or, for a relay that waits, held back until
	// its facts commit: waited.go). The plugin reading the usage is handed
	// the observation armed below only after forward returned.
	if u.StreamErrorEvent != "" {
		c.warnStreamError(ctx, rt, acct.GetId(), u.StreamErrorEvent, u.StreamErrorData)
	}
	if u.StreamError != "" {
		c.recordStreamFailure(ctx, acct.GetId(), u.StreamError)
	}
	c.armUsageExtraction(rt, acct, ans, cap, upBody)
	return attemptResult{kind: attemptDone}
}

var errClientGone = errors.New("client connection closed")

// interruption is why an answer the client was still reading ended early.
type interruption struct {
	// reason is the cause in a word, for the log: idle_timeout,
	// relay_timeout, plugin, upstream.
	reason string
	// errorType and what are the record's error type and the head of its
	// message.
	errorType, what string
	err             error
}

// interruptionOf names what cut ans when reading it failed with err: a
// timeout that canceled the exchange names itself (its cause), a plugin
// writing the answer is not the upstream, and anything else is the upstream
// breaking the stream.
func interruptionOf(ans *answer, err error) interruption {
	cut := interruption{reason: "upstream", errorType: errTypeUpstream, what: "upstream stream interrupted", err: err}
	var plugin *pluginAnswerError
	switch cause := ans.cause(); {
	case errors.Is(cause, errStreamIdleTimeout):
		cut.reason, cut.err = "idle_timeout", cause
	case errors.Is(cause, errRelayTimeout):
		cut.reason, cut.err = "relay_timeout", cause
	case errors.Is(cause, errExecutionAborted):
		cut.reason, cut.err = "plugin", cause
	case errors.As(err, &plugin):
		cut.reason, cut.errorType, cut.what = "plugin", errTypePluginUnavailable, "plugin answer interrupted"
		cut.err = plugin.Err
	}
	return cut
}

// clientGone reports whether err ended a relay because the client left.
func clientGone(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, errClientGone)
}

func isSSE(ct string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "text/event-stream")
}

// sseFields are the field names an event stream can open with (a ':' comment
// is checked apart). A JSON body never starts with one of them.
var sseFields = [][]byte{[]byte("data:"), []byte("event:"), []byte("id:"), []byte("retry:")}

// Verdicts of sseVerdict.
const (
	sseNo      = -1
	sseUnknown = 0
	sseYes     = 1
)

// maxSSESniff bounds how much of a mislabeled body sniffEventStream looks at.
const maxSSESniff = 16

// sseVerdict tells from the first bytes of a body whether it is an event
// stream, is not, or cannot tell yet.
func sseVerdict(b []byte) int {
	t := bytes.TrimLeft(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")), " \t\r\n")
	if len(t) == 0 {
		return sseUnknown
	}
	if t[0] == ':' {
		return sseYes
	}
	verdict := sseNo
	for _, f := range sseFields {
		switch {
		case bytes.HasPrefix(t, f):
			return sseYes
		case bytes.HasPrefix(f, t):
			verdict = sseUnknown
		}
	}
	return verdict
}

// checkResponseShape compares the shape the upstream actually answered with
// against the one the upstream endpoint promises in endpoint.response, and
// records the disagreement without acting on it.
//
// Two different things are declared per endpoint and they must not be
// conflated:
//
//   - request.stream / request.streamPath is what the *client* asks for - an
//     endpoint that always streams, or the body path carrying the client's
//     "stream": true. The gateway reads it before the request goes out
//     (checkModel) and records it as usage_logs.stream.
//   - response.stream / response.nonStream is the shape the endpoint
//     *promises* to answer with. Nothing forces the upstream to keep that
//     promise, so it is only ever a declaration to check against.
//
// The forwarding mode itself still follows the upstream Content-Type
// (forward): a client whose request works must not be cut off because a
// manifest is incomplete. But the declaration is what the usage rules are
// written for - an endpoint that never mentions response.stream almost never
// carries usage.sse rules either, so an unexpected SSE answer is billed by
// whatever facts happen to apply and its token counts are lost. Recording the
// mismatch is what makes that visible; correcting it (adding the missing
// usage.sse rules) stays with the plugin author.
//
// Nothing here blocks the response or changes the amount billed.
func (c *call) checkResponseShape(ctx context.Context, rt *typeRoute, ans *answer, sse bool) {
	if !rt.respDeclared || c.rec == nil {
		return
	}
	var mismatch string
	switch {
	case sse && rt.resp.Stream == "":
		mismatch = core.ResponseMismatchSSENotDeclared
	case !sse && rt.resp.NonStream == "" && rt.resp.Stream != "":
		mismatch = core.ResponseMismatchJSONWhileStream
	default:
		return
	}
	c.rec.ResponseMismatch = mismatch
	slog.WarnContext(ctx, "gateway: upstream response shape not declared by the endpoint",
		"request_id", c.rid, "plugin", rt.binding.Plugin.Key, "platform", rt.platform,
		"protocol", rt.upstream, "endpoint", c.ep.Path, "mismatch", mismatch,
		"content_type", ans.Header.Get("Content-Type"),
		"declared_stream", rt.resp.Stream, "declared_non_stream", rt.resp.NonStream)
}

// forwardJSON relays a JSON answer as it arrives and keeps all of it, so
// the usage is read from the whole answer whatever its size. The answer is
// held once, in buf, until the usage is read; the plugin's capture keeps a
// reference to it.
func (c *call) forwardJSON(ans *answer, u *usageAcc, cap *usageCapture) error {
	w := c.relayWriter()
	ct := ans.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(ans.Status)
	var buf bytes.Buffer
	chunk := make([]byte, 32<<10)
	for {
		n, rerr := ans.Body.Read(chunk)
		if n > 0 {
			if _, werr := w.Write(chunk[:n]); werr != nil {
				return relayWriteError(werr)
			}
			buf.Write(chunk[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if c.drain.outputDropped() {
				return errClientGone
			}
			return rerr
		}
	}
	w.Flush()
	u.ApplyJSON(buf.Bytes())
	cap.setBody(buf.Bytes())
	return nil
}

// forwardJSONConverted reads the whole upstream response, extracts usage
// from it (upstream rules) and writes the converted body. Nothing is written
// when reading or converting fails.
func (c *call) forwardJSONConverted(ans *answer, u *usageAcc, cap *usageCapture, conv convert.Converter) error {
	raw, out, err := c.convertJSON(ans, conv)
	if raw == nil && err != nil {
		return err
	}
	u.ApplyJSON(raw)
	cap.setBody(raw)
	if err != nil {
		return &convertError{err: err}
	}
	w := c.relayWriter()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(ans.Status)
	if _, err := w.Write(out); err != nil {
		return relayWriteError(err)
	}
	w.Flush()
	return nil
}

// convertJSON takes the JSON answer holdConvertedJSON converted through the
// IR, or reads one that was not held (a transition converter's, a task
// submission's) and converts it whole. raw is nil when reading failed (err).
func (c *call) convertJSON(ans *answer, conv convert.Converter) (raw, out []byte, err error) {
	if h := c.heldJSON; h != nil {
		c.heldJSON = nil
		return h.raw, h.out, h.err
	}
	if raw, err = io.ReadAll(ans.Body); err != nil {
		return nil, nil, err
	}
	out, err = conv.Response(raw)
	return raw, out, err
}

// forwardSSE relays the event stream, flushing at every event boundary and
// whenever the upstream has nothing buffered, and extracts usage from the
// upstream events on the way. How the stream becomes the client's is the
// route's (streamRelay): verbatim, converted through the IR, or by a
// transition converter; in which framing it is written is the client's
// (streamOut).
func (c *call) forwardSSE(ctx context.Context, ans *answer, u *usageAcc, conv convert.Converter, cap *usageCapture) error {
	out := &streamOut{w: c.relayWriter(), arr: c.jsonArrayStream()}
	relay, err := c.newStreamRelay(conv, out)
	if err != nil {
		return &convertError{err: err}
	}
	out.open(ans.Status)

	br := bufio.NewReaderSize(ans.Body, 64<<10)
	var event string
	var data []byte
	dispatch := func() error {
		if event == "" && len(data) == 0 {
			return nil
		}
		c.observeStreamEvent(u, cap, event, data)
		err := relay.event(event, data)
		event, data = "", data[:0]
		return err
	}
	for {
		line, rerr := readLine(br)
		if len(line) > 0 {
			t := bytes.TrimRight(line, "\r\n")
			switch {
			case len(t) == 0:
				if err := dispatch(); err != nil {
					return err
				}
			case bytes.HasPrefix(t, []byte("event:")):
				event = strings.TrimSpace(string(t[len("event:"):]))
			case bytes.HasPrefix(t, []byte("data:")):
				d := t[len("data:"):]
				if len(d) > 0 && d[0] == ' ' {
					d = d[1:]
				}
				if len(data) > 0 {
					data = append(data, '\n')
				}
				data = append(data, d...)
			}
			if err := relay.line(line, len(t) == 0 || br.Buffered() == 0); err != nil {
				return err
			}
			// An event ends at its blank line, and has been flushed by now
			// in every framing.
			if len(t) == 0 && u.Final() {
				c.drain.serve()
			}
		}
		if rerr == nil {
			continue
		}
		derr := dispatch()
		if derr == nil {
			derr = relay.end()
		}
		// The relay ended the client's stream with an error event it wrote.
		errorWritten := errors.As(derr, new(*convert.StreamError))
		if errorWritten || derr == nil && rerr == io.EOF {
			// A stream that ended, or that ended on an error event - a cut
			// one a conversion closed with the client protocol's error
			// included - is closed after it. An interrupted stream nothing
			// said so in leaves the array open, so the client notices the
			// truncation.
			if cerr := out.close(); cerr != nil {
				derr = cerr
			}
		}
		out.w.Flush()
		// A stream that was cut ends for what cut it - the client leaving, a
		// timeout, the upstream or the plugin writing it - and not for the
		// error event the relay closed the client's stream with.
		if rerr != io.EOF && (derr == nil || errorWritten) {
			if ctx.Err() != nil || c.drain.outputDropped() {
				return errClientGone
			}
			return rerr
		}
		return derr
	}
}

// streamOut writes a relayed stream to the client in the framing it asked
// for: server-sent events, or for a streaming Gemini endpoint without
// alt=sse the event data as the elements of one JSON array
// (jsonArrayStream).
type streamOut struct {
	w        *clientWriter
	arr      bool
	elements int
	buf      []byte
}

// open writes the head of the stream.
func (o *streamOut) open(status int) {
	h := o.w.Header()
	if o.arr {
		h.Set("Content-Type", "application/json; charset=utf-8")
	} else {
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
	}
	h.Set("X-Accel-Buffering", "no")
	o.w.WriteHeader(status)
	o.w.Flush()
}

// verbatim writes a line of an SSE stream as it came.
func (o *streamOut) verbatim(line []byte, flush bool) error {
	if _, err := o.w.Write(line); err != nil {
		return errClientGone
	}
	if flush {
		o.w.Flush()
	}
	return nil
}

// events writes events and flushes them.
func (o *streamOut) events(evs []convert.Event) error {
	o.buf = o.buf[:0]
	for _, ev := range evs {
		o.add(ev)
	}
	return o.write(o.buf)
}

// sse writes the bytes of an SSE stream, complete events, and flushes them.
func (o *streamOut) sse(b []byte) error {
	if !o.arr {
		return o.write(b)
	}
	o.buf = o.buf[:0]
	sseEvents(b, o.add)
	return o.write(o.buf)
}

// add frames one event into buf.
func (o *streamOut) add(ev convert.Event) {
	if !o.arr {
		o.buf = convert.AppendSSE(o.buf, ev)
		return
	}
	d := bytes.TrimSpace(ev.Data)
	if len(d) == 0 || string(d) == "[DONE]" {
		return
	}
	if o.elements == 0 {
		o.buf = append(o.buf, '[')
	} else {
		o.buf = append(o.buf, ",\r\n"...)
	}
	o.elements++
	o.buf = append(o.buf, d...)
}

func (o *streamOut) write(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if _, err := o.w.Write(b); err != nil {
		return errClientGone
	}
	o.w.Flush()
	return nil
}

// close ends the stream: the array is closed.
func (o *streamOut) close() error {
	if !o.arr {
		return nil
	}
	end := "]"
	if o.elements == 0 {
		end = "[]"
	}
	if _, err := o.w.Write([]byte(end)); err != nil {
		return errClientGone
	}
	return nil
}

// streamRelay is how an upstream event stream becomes the client's (stage
// 4 of the reply pipeline). forwardSSE gives it the stream both ways, and a
// relay takes the one it works on.
type streamRelay interface {
	// line takes every line as read; boundary reports the end of an event
	// or an upstream with nothing more buffered.
	line(raw []byte, boundary bool) error
	// event takes every event, after its usage was read.
	event(name string, data []byte) error
	// end is called once the stream ended, normally or not. A
	// *convert.StreamError says the client's stream ended with an error:
	// it was written, and the request is to be recorded failed.
	end() error
}

// newStreamRelay is the relay of a route converting with conv (nil: none).
func (c *call) newStreamRelay(conv convert.Converter, out *streamOut) (streamRelay, error) {
	switch conv := conv.(type) {
	case nil:
		if out.arr {
			return arrayRelay{out}, nil
		}
		return verbatimRelay{out}, nil
	case convert.Replier:
		t, err := newIRReply(c.replyContext(), conv, true, 0)
		return &irRelay{c: c, t: t, out: out}, err
	}
	return &legacyRelay{sc: conv.NewStream(), out: out}, nil
}

// verbatimRelay passes the stream through as it comes.
type verbatimRelay struct{ out *streamOut }

func (r verbatimRelay) line(raw []byte, boundary bool) error { return r.out.verbatim(raw, boundary) }
func (verbatimRelay) event(string, []byte) error             { return nil }
func (verbatimRelay) end() error                             { return nil }

// arrayRelay writes the events of the endpoint's own protocol in the
// client's array framing.
type arrayRelay struct{ out *streamOut }

func (arrayRelay) line([]byte, bool) error { return nil }
func (r arrayRelay) event(name string, data []byte) error {
	return r.out.events([]convert.Event{{Name: name, Data: data}})
}
func (arrayRelay) end() error { return nil }

// irRelay converts the stream through the IR, from the bytes as they come.
type irRelay struct {
	c   *call
	t   *irReply
	out *streamOut
}

func (r *irRelay) line(raw []byte, _ bool) error {
	b, err := r.t.feed(raw)
	if err != nil {
		return r.failed(err)
	}
	return r.out.sse(b)
}

func (*irRelay) event(string, []byte) error { return nil }

func (r *irRelay) end() error {
	b, err := r.t.close()
	r.c.conversion.replyLost = r.t.losses()
	if werr := r.out.sse(b); werr != nil {
		return werr
	}
	if err != nil {
		return r.failed(err)
	}
	if f := r.t.failure; f != nil {
		return &convert.StreamError{UpstreamError: *f}
	}
	return nil
}

// failed is the error a conversion ended the relay with: its own, or what
// gave the upstream exchange up, which took the conversion with it.
func (r *irRelay) failed(err error) error {
	if cause := r.c.abandoned(); cause != nil {
		return cause
	}
	return &convertError{err: err}
}

// legacyRelay converts the stream event by event with a transition
// converter. A *convert.StreamError comes with events to write (the client
// protocol's error event among them): they are written, then it is
// returned.
type legacyRelay struct {
	sc  convert.StreamConverter
	out *streamOut
}

func (*legacyRelay) line([]byte, bool) error { return nil }

func (r *legacyRelay) event(name string, data []byte) error {
	return r.write(r.sc.Event(convert.Event{Name: name, Data: data}))
}

func (r *legacyRelay) end() error { return r.write(r.sc.Flush()) }

func (r *legacyRelay) write(evs []convert.Event, err error) error {
	var streamErr *convert.StreamError
	if err != nil && !errors.As(err, &streamErr) {
		return &convertError{err: err}
	}
	if werr := r.out.events(evs); werr != nil {
		return werr
	}
	if streamErr != nil {
		return streamErr
	}
	return nil
}

// observeStreamEvent records one relayed event: the first-token time, the
// first stream observation, usage, and the plugin's usage capture.
func (c *call) observeStreamEvent(u *usageAcc, cap *usageCapture, event string, data []byte) {
	if c.rec.FirstTokenMs == 0 && len(data) > 0 {
		c.rec.FirstTokenMs = max(1, int(c.g.now().Sub(c.start)/time.Millisecond))
	}
	if c.g.d.Observations != nil && c.observationFirstStreamAt.IsZero() && len(data) > 0 {
		c.observeRequest(observation.FirstStreamEvent, c.rec)
	}
	u.ApplySSE(event, data)
	// Only the events the endpoint named are kept: the stream itself is
	// relayed and dropped, never accumulated (usageplugin.go).
	if cap != nil && gjson.ValidBytes(data) {
		cap.addEvent(usagerules.EventName(event, data), data)
	}
}

// jsonArrayStream reports whether the client of a streaming Gemini endpoint
// expects Google's default stream framing (one JSON array whose elements
// arrive progressively) rather than SSE (?alt=sse). Upstream events are
// re-framed accordingly.
func (c *call) jsonArrayStream() bool {
	return c.ep.Protocol == protocolGeminiStream && !strings.EqualFold(c.c.Query("alt"), "sse")
}

const protocolGeminiStream = manifest.PlatformGemini + ".stream_generate"

// readLine returns the next line including its '\n' (the last line may lack
// it), of any length: one longer than br's buffer is gathered into a slice
// that grows. The slice is only valid until the next read.
func readLine(br *bufio.Reader) ([]byte, error) {
	line, err := br.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		return line, err
	}
	buf := append([]byte(nil), line...)
	for {
		line, err = br.ReadSlice('\n')
		buf = append(buf, line...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

// ---------------------------------------------------------------- usage extraction

// usageAcc applies the platform's declarative usage rules. The extraction
// itself lives in usagerules, shared with the console "test account" action.
type usageAcc = usagerules.Acc

func newUsageAcc(rules manifest.UsageRules) *usageAcc { return usagerules.New(rules) }
