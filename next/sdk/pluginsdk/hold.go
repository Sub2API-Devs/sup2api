package pluginsdk

import (
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// StreamError is an error event of the declared protocol that a Hold saw
// before any content.
type StreamError struct {
	// Status is the HTTP status the error answers with: the event's own
	// when it has one, else the one its type names, else 502.
	Status int
	// Body is the error in the shape of the declared protocol's error
	// answer, as ClassifiedWithAnswer takes it.
	Body []byte
	// Type and Message are the event's, for the plugin's classification.
	Type    string
	Message string
}

func (e *StreamError) Error() string { return "upstream stream error: " + e.Message }

// Hold delays the commit point of a streamed answer until its first
// content event (HoldUntilContent).
type Hold struct {
	w        AnswerWriter
	protocol string
	reader   canon.Reader // nil once the answer is let through
	held     []byte
	err      *StreamError
}

// HoldUntilContent wraps w for an answer that is an event stream (SSE) of
// the built-in protocol: the bytes written to the Hold are kept back until
// the first content event of the answer, and only then committed and let
// through. An upstream that answers 200 and then fails in its first event
// is so still failed before the commit point, where the host can move to
// another account:
//
//	hold := pluginsdk.HoldUntilContent(in.GetMeta().GetProtocol(), w)
//	// ... write the answer's SSE to hold ...
//	if e := hold.Err(); e != nil {
//		return nil, pluginsdk.ClassifiedWithAnswer(classify(e), e.Status, e.Body)
//	}
//	return done, hold.Close()
//
// It is not for an answer that is one JSON body: read the upstream to its
// end, decide, then Commit and Write once. A protocol that is not built in
// has no events the SDK knows: its answer is let through from the first
// byte, and the plugin decides when to commit.
func HoldUntilContent(protocol string, w AnswerWriter) *Hold {
	h := &Hold{w: w, protocol: protocol}
	p, ok := canon.Builtin(protocol)
	if !ok || p.Outbound == nil {
		return h
	}
	// A reader that cannot be opened lets the answer through as well.
	h.reader, _ = p.Outbound.NewReader(canon.ReadOpen{Stream: true})
	return h
}

// Write implements io.Writer. Bytes may be cut anywhere. Once Err is set
// they are dropped.
func (h *Hold) Write(p []byte) (int, error) {
	switch {
	case h.err != nil:
		return len(p), nil
	case h.reader == nil:
		return h.w.Write(p)
	}
	h.held = append(h.held, p...)
	events, err := h.reader.Feed(p)
	if err != nil {
		// Not an answer the reader understands: the plugin's to answer
		// for, as it wrote it.
		return len(p), h.release()
	}
	for _, ev := range events {
		switch ev.Op {
		case canon.DeltaStart, canon.DeltaUsage:
			continue
		case canon.DeltaError:
			h.fail(ev.Err)
			return len(p), nil
		}
		return len(p), h.release()
	}
	return len(p), nil
}

// fail keeps the error event back for Err.
func (h *Hold) fail(e *canon.UpstreamError) {
	if e == nil {
		e = &canon.UpstreamError{Message: "upstream error"}
	}
	status, body, _ := canon.ErrorBody(h.protocol, e)
	h.err = &StreamError{Status: status, Body: body, Type: e.Type, Message: e.Message}
	h.reader, h.held = nil, nil
}

// release commits the answer and lets through what was held.
func (h *Hold) release() error {
	held := h.held
	h.reader, h.held = nil, nil
	_, err := h.w.Write(held)
	return err
}

// Err is the error event the answer began with, before any content: the
// answer was not committed and what is written from then on is dropped.
// nil when there was none.
func (h *Hold) Err() *StreamError { return h.err }

// Close ends the answer: one that ended before any content event (an empty
// reply) is committed and written as it is. It does nothing when the
// answer was let through already or Err is set.
func (h *Hold) Close() error {
	if h.err != nil || h.reader == nil {
		return nil
	}
	return h.release()
}
