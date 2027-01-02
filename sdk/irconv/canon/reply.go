package canon

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// replyReader is the Reader of a built-in protocol: it frames the bytes of
// an upstream reply for the protocol's eventReader (the events of an SSE
// stream, or the one JSON body), and gives the events as the build of the
// request left them to be read (Built).
type replyReader struct {
	r      eventReader
	stream bool
	sse    sseFramer
	body   []byte // of a JSON reply, until Close
	status int    // of an error answer (ReadOpen.Status), else 0
	signer Signer
	custom customStream
	// toolNames give renamed tools the client's names back.
	toolNames map[string]string
}

func (r *replyReader) Feed(chunk []byte) ([]Delta, error) {
	if !r.stream || r.status != 0 {
		r.body = append(r.body, chunk...)
		return nil, nil
	}
	var out []Delta
	err := r.sse.feed(chunk, func(ev Event) error {
		ds, err := r.r.Event(ev)
		out = append(out, ds...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return r.finish(out), nil
}

func (r *replyReader) Close() ([]Delta, error) {
	switch {
	case r.status != 0:
		return []Delta{{Op: DeltaError, Err: ErrorAnswer(r.status, r.body)}}, nil
	case r.stream:
		return r.closeStream()
	}
	m, err := r.r.JSON(r.body)
	if ue := (*UpstreamError)(nil); errors.As(err, &ue) {
		// The upstream answered an error, or without a usable answer: an
		// event of the reply like in a stream, not a failure to read it.
		return []Delta{{Op: DeltaError, Err: ue}}, nil
	}
	if err != nil {
		return nil, err
	}
	return r.finish(msgDeltas(m)), nil
}

// closeStream gives the event the stream ended within (an upstream that
// closed without the blank line after its last event), then the reader's
// end.
func (r *replyReader) closeStream() ([]Delta, error) {
	var out []Delta
	err := r.sse.end(func(ev Event) error {
		ds, err := r.r.Event(ev)
		out = ds
		return err
	})
	if err != nil {
		return nil, err
	}
	ds, err := r.r.End()
	if err != nil {
		return nil, err
	}
	return r.finish(append(out, ds...)), nil
}

// Reply implements Verbatim for a protocol whose reader keeps the reply.
func (r *replyReader) Reply() []byte {
	if v, ok := r.r.(Verbatim); ok && r.stream {
		return v.Reply()
	}
	return nil
}

// ErrorAnswer reads the body of an upstream answer with an HTTP error
// status as the error it is. It knows the error objects of the four
// built-in protocols ({"error": {message, type, code}}, Google's {"error":
// {code, message, status, details}} or a list of them, as
// streamGenerateContent answers), a bare {"message"} or {"error": "..."},
// and takes any other body as the message. Status is the answer's; Type is
// the upstream's own word (an OpenAI or Anthropic error type, a Google
// status name).
func ErrorAnswer(status int, body []byte) *UpstreamError {
	raw := bytes.TrimSpace(body)
	var e UpstreamError
	if v := gjson.ParseBytes(raw); gjson.ValidBytes(raw) {
		if list := v.Array(); v.IsArray() && len(list) > 0 {
			v = list[0]
		}
		switch detail := v.Get("error"); {
		case v.Type == gjson.String:
			e.Message = v.Str
		case detail.IsObject():
			var d upstreamErrorJSON
			_ = json.Unmarshal([]byte(detail.Raw), &d)
			e = UpstreamError{Type: cmp.Or(d.Type, d.Status), Message: d.Message, RetryAfter: googleRetryDelay(detail)}
		case detail.Type == gjson.String:
			e.Message = detail.Str
		default:
			e.Message = v.Get("message").Str
		}
	}
	if e.Message == "" {
		e.Message = strings.ToValidUTF8(string(raw), "\uFFFD")
	}
	if e.Message == "" {
		e.Message = "upstream returned HTTP " + strconv.Itoa(status)
	}
	e.Status = status
	return &e
}

// googleRetryDelay is the delay of the RetryInfo among a Google error's
// details, 0 when it has none.
func googleRetryDelay(detail gjson.Result) time.Duration {
	for _, d := range detail.Get("details").Array() {
		if !strings.HasSuffix(d.Get("@type").Str, "google.rpc.RetryInfo") {
			continue
		}
		if delay, err := time.ParseDuration(d.Get("retryDelay").Str); err == nil && delay > 0 {
			return delay
		}
	}
	return 0
}

// finish names the account that issued the signatures in ds (Block.SignedBy:
// the one the request went to) and turns the wrapped calls of the client's
// custom tools back into custom calls.
func (r *replyReader) finish(ds []Delta) []Delta {
	for i := range ds {
		switch d := &ds[i]; {
		case d.Op == DeltaReasoningState:
			d.SignedBy = r.signer
		case d.Op == DeltaBlockStart && d.Block != nil:
			d.Block.signBy(r.signer)
		}
	}
	ds = r.custom.apply(ds)
	clientToolNames(ds, r.toolNames)
	return ds
}

// Losses implements LossReporter.
func (r *replyReader) Losses() []Loss {
	if lr, ok := r.r.(LossReporter); ok {
		return lr.Losses()
	}
	return nil
}

// msgDeltas returns a complete reply as the events of a stream of it.
func msgDeltas(m *Msg) []Delta {
	var r readerBase
	r.start(m.ID, m.Model, m.Created)
	for i, b := range m.Blocks {
		r.emitBlock(strconv.Itoa(i), b)
	}
	usage, finish := m.Usage, m.Finish
	r.emit(Delta{Op: DeltaUsage, Usage: &usage})
	r.emit(Delta{Op: DeltaFinish, Finish: &finish})
	return r.take()
}

// replyWriter is the Writer of a built-in protocol: the SSE events of the
// protocol's eventWriter as bytes, or the one JSON body of the reply the
// events add up to.
type replyWriter struct {
	w      eventWriter
	stream bool
	held   []Delta // of a JSON reply, until Close
}

func (w *replyWriter) Head() WriteHead {
	if w.stream {
		return WriteHead{Status: 200, ContentType: "text/event-stream"}
	}
	return WriteHead{Status: 200, ContentType: "application/json"}
}

func (w *replyWriter) Write(events []Delta) ([]byte, error) {
	if !w.stream {
		w.held = append(w.held, events...)
		return nil, nil
	}
	evs, err := w.w.Write(events)
	return appendEvents(nil, evs), err
}

func (w *replyWriter) Close() ([]byte, error) {
	if w.stream {
		evs, err := w.w.End()
		return appendEvents(nil, evs), err
	}
	m, err := collect(w.held)
	if err != nil {
		return nil, err
	}
	return w.w.JSON(m)
}

// Losses implements LossReporter.
func (w *replyWriter) Losses() []Loss { return w.w.Losses() }

// Failed is the error the reply ended with, nil when none.
func (w *replyWriter) Failed() *UpstreamError {
	if f, ok := w.w.(failer); ok {
		return f.failed()
	}
	return nil
}

func appendEvents(dst []byte, evs []Event) []byte {
	for _, ev := range evs {
		dst = AppendSSE(dst, ev)
	}
	return dst
}

// sseFramer cuts a byte stream into server-sent events: "event:" and
// "data:" fields (several data lines join with a newline), ended by a blank
// line; other fields and comments are skipped.
type sseFramer struct {
	line []byte // the line a chunk ended within
	ev   Event
	has  bool
}

// feed gives emit every event chunk completes. An event's Data is only
// valid during the call.
func (f *sseFramer) feed(chunk []byte, emit func(Event) error) error {
	for len(chunk) > 0 {
		i := bytes.IndexByte(chunk, '\n')
		if i < 0 {
			f.line = append(f.line, chunk...)
			return nil
		}
		line := chunk[:i]
		if len(f.line) > 0 {
			line = append(f.line, line...)
		}
		chunk = chunk[i+1:]
		err := f.field(bytes.TrimSuffix(line, []byte("\r")), emit)
		f.line = f.line[:0]
		if err != nil {
			return err
		}
	}
	return nil
}

// end gives emit the event the stream ended within, if any: its last line
// may lack the newline, and the event its blank line.
func (f *sseFramer) end(emit func(Event) error) error {
	if len(f.line) > 0 {
		line := f.line
		f.line = nil
		if err := f.field(bytes.TrimSuffix(line, []byte("\r")), emit); err != nil {
			return err
		}
	}
	return f.field(nil, emit)
}

func (f *sseFramer) field(line []byte, emit func(Event) error) error {
	if len(line) == 0 {
		if !f.has {
			return nil
		}
		err := emit(f.ev)
		f.ev, f.has = Event{Data: f.ev.Data[:0]}, false
		return err
	}
	name, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch string(name) {
	case "event":
		f.ev.Name, f.has = strings.TrimSpace(string(value)), true
	case "data":
		if len(f.ev.Data) > 0 {
			f.ev.Data = append(f.ev.Data, '\n')
		}
		f.ev.Data, f.has = append(f.ev.Data, value...), true
	}
	return nil
}

// ParseSSE returns the events of an event stream's bytes; one cut short at
// the end is left out.
func ParseSSE(b []byte) []Event {
	var out []Event
	var f sseFramer
	_ = f.feed(b, func(ev Event) error {
		ev.Data = bytes.Clone(ev.Data)
		out = append(out, ev)
		return nil
	})
	return out
}
