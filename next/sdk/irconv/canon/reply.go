package canon

import (
	"bytes"
	"strconv"
	"strings"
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
	signer Signer
	custom customStream
}

func (r *replyReader) Feed(chunk []byte) ([]Delta, error) {
	if !r.stream {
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
	if r.stream {
		ds, err := r.r.End()
		if err != nil {
			return nil, err
		}
		return r.finish(ds), nil
	}
	m, err := r.r.JSON(r.body)
	if err != nil {
		return nil, err
	}
	return r.finish(msgDeltas(m)), nil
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
	return r.custom.apply(ds)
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

// Answered implements HeadReporter for a protocol that reports its
// content; one that does not is taken as answered, so it is never held.
func (w *replyWriter) Answered() bool {
	a, ok := w.w.(answerer)
	return !ok || a.answered()
}

// Failed implements HeadReporter.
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
