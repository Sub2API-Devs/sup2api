package gateway

import (
	"bytes"
	"cmp"
	"context"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// Converting a reply through the IR (stage 4 of the reply pipeline,
// answer.go): the Reader of the upstream's protocol gives IR events from
// the answer's bytes as they come, the Writer of the client's protocol
// writes them. The gateway drives the two itself, so the events are where
// it judges a reply: whether it has content yet, and how it ended.

// errCutReply is the failure of a reply the upstream ended before its
// finish: another attempt may succeed.
var errCutReply = convert.UpstreamError{Message: "upstream stream ended unexpectedly", Retryable: true}

// replyState follows the IR events of one reply.
type replyState struct {
	// content: a block of any kind (text, reasoning, a tool call, an
	// image) or the reply's finish has come. The opening event and usage
	// are no content; reasoning is, so holding a head never delays the
	// first thinking delta.
	content bool
	// ended: the reply finished, or failed.
	ended bool
	// failure is the error the reply ended with, nil when it finished or
	// has not ended.
	failure *convert.UpstreamError
}

// note reads the events a reader gave. What follows the end of a reply
// counts for nothing: the writer drops it too.
func (s *replyState) note(ds []convert.Delta) {
	for _, d := range ds {
		if s.ended {
			return
		}
		switch d.Op {
		case convert.DeltaBlockStart:
			s.content = true
		case convert.DeltaFinish:
			s.content, s.ended = true, true
		case convert.DeltaError:
			s.ended, s.failure = true, d.Err
			if s.failure == nil {
				s.failure = &convert.UpstreamError{Message: "upstream error"}
			}
		}
	}
}

// cut ends a reply the upstream ended without a finish.
func (s *replyState) cut() {
	if !s.ended {
		e := errCutReply
		s.ended, s.failure = true, &e
	}
}

// headFailure is the failure of a reply that ended before any content, nil
// when it has content or has not failed.
func (s *replyState) headFailure() *convert.UpstreamError {
	if s.content {
		return nil
	}
	return s.failure
}

// replyContext is the context a reply is converted under: the attempt's
// (send). It outlives a client that left while the answer is read to its
// end for billing (disconnect.go) and an upstream exchange a timeout cut,
// whose reply still ends in the client's protocol; it ends with the
// attempt, or when the exchange is given up because nobody reads on. A
// plugin's converter holds a stream for the reply under it. Outside an
// exchange it is one that never ends.
func (c *call) replyContext() context.Context {
	return cmp.Or(c.replying, context.Background())
}

// abandoned is the reason the reply was given up (the client's hang-up,
// the server closing), nil while it is converted. A conversion that fails
// after it did not fail: its stream went with the reply.
func (c *call) abandoned() error {
	if c.replying == nil || c.replying.Err() == nil {
		return nil
	}
	return context.Cause(c.replying)
}

// irReply converts one reply through the IR.
type irReply struct {
	replyState
	r convert.Reader
	w convert.Writer
}

// newIRReply starts converting one reply of conv under the context of its
// upstream exchange; status is the HTTP status of an upstream error answer,
// else 0.
func newIRReply(ctx context.Context, conv convert.Replier, stream bool, status int) (*irReply, error) {
	r, w, err := conv.Reply(ctx, stream, status)
	if err != nil {
		return nil, err
	}
	return &irReply{r: r, w: w}, nil
}

// feed converts the next bytes of the answer, cut anywhere.
func (t *irReply) feed(chunk []byte) ([]byte, error) {
	ds, err := t.r.Feed(chunk)
	if err != nil {
		return nil, err
	}
	return t.write(ds)
}

func (t *irReply) write(ds []convert.Delta) ([]byte, error) {
	if len(ds) == 0 {
		return nil, nil
	}
	t.note(ds)
	return t.w.Write(ds)
}

// read gives the events of the whole answer in body without writing them:
// the reply's state is known before anything is written (a JSON answer).
func (t *irReply) read(body []byte) ([]convert.Delta, error) {
	if _, err := t.r.Feed(body); err != nil {
		return nil, err
	}
	ds, err := t.r.Close()
	if err != nil {
		return nil, err
	}
	t.note(ds)
	t.cut()
	return ds, nil
}

// finish writes the events read gave and ends the reply.
func (t *irReply) finish(ds []convert.Delta) ([]byte, error) {
	if _, err := t.w.Write(ds); err != nil {
		return nil, err
	}
	return t.w.Close()
}

// close ends the reply when the answer ended: what the reader held, then
// the writer's end. A reply without a finish was cut: it ends with the
// error event of the client's protocol, as the reader of a plugin's
// converter ends one (convert errCut), and the failure is the upstream's,
// not the conversion's.
func (t *irReply) close() ([]byte, error) {
	ds, err := t.r.Close()
	if err != nil {
		return nil, err
	}
	out, err := t.write(ds)
	if err != nil {
		return nil, err
	}
	cut := !t.ended
	if cut {
		e := errCutReply
		// A writer that cannot say it leaves the client's stream to stop.
		said, _ := t.write([]convert.Delta{{Op: convert.DeltaError, Err: &e}})
		out = append(out, said...)
		t.cut()
	}
	end, err := t.w.Close()
	if cut {
		err = nil
	}
	return append(out, end...), err
}

// losses are what the reply's conversion left out.
func (t *irReply) losses() []convert.Loss {
	return append(convert.Losses(t.r), convert.Losses(t.w)...)
}

// sseEvents calls emit with each event of the SSE bytes b.
func sseEvents(b []byte, emit func(convert.Event)) {
	r := newSSEReader(bytes.NewReader(b), len(b)+1, false)
	for {
		name, data, err := r.next()
		if err != nil {
			return
		}
		emit(convert.Event{Name: name, Data: data})
	}
}
