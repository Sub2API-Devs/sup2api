package convert

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The two reply streams of a plugin's converter (ConverterService
// ReadResponse and WriteResponse) as a Reader and a Writer. A stream
// advances with the reply: every input frame is answered with an ack once
// the plugin handled it, so a Feed or a Write returns what its input gave.

// errCut is what a reply that ended before its end is told the plugin's
// reader as: it ends such a reply with a retryable error event.
const errCut = "upstream stream ended unexpectedly"

// remoteReader reads one reply with a plugin's outbound side.
type remoteReader struct {
	r    *remote
	open ReadOpen

	// stream is opened with the first bytes: a reader nothing is fed costs
	// the plugin nothing.
	stream core.ConverterReadStream
	cancel context.CancelFunc

	check irconv.EventChecker
	dec   irwire.Decoder
	// by signs what the reader gives: the account the request went to.
	by canon.Signer
	// tools: a tool call block came, so a reply that stops stopped to call
	// tools, whatever the plugin's word (IR v1, the finish invariant).
	tools  bool
	losses []Loss
	// err is the failure the reading ended with; closed that it ended.
	err    error
	closed bool
}

// Feed implements Reader: the events the plugin gave for chunk. Bytes that
// follow the end of the reply are not read.
func (rd *remoteReader) Feed(chunk []byte) ([]Delta, error) {
	if rd.err != nil || rd.closed || rd.check.Ended() || len(chunk) == 0 {
		return nil, rd.err
	}
	if err := rd.start(); err != nil {
		return nil, rd.fail(err)
	}
	if err := rd.stream.Send(&pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_Data{Data: chunk}}); err != nil {
		return nil, rd.fail(rd.sendError(err))
	}
	return rd.until(false)
}

// Close implements Reader: the reply ended. A reply the reader did not end
// was cut, and the plugin ends it with an error event.
func (rd *remoteReader) Close() ([]Delta, error) {
	if rd.err != nil || rd.closed {
		return nil, rd.err
	}
	rd.closed = true
	if err := rd.start(); err != nil {
		return nil, rd.fail(err)
	}
	defer rd.cancel()
	err := rd.stream.Send(&pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_End{End: &pluginv1.ReadEnd{TransportError: errCut}}})
	if err == nil {
		err = rd.stream.CloseSend()
	}
	if err != nil {
		return nil, rd.fail(rd.sendError(err))
	}
	ds, err := rd.until(true)
	if err != nil {
		return nil, err
	}
	rd.r.Health.note(rd.r.provider(SideOutbound), false, 0)
	return ds, nil
}

// start opens the stream of the reply.
func (rd *remoteReader) start() error {
	if rd.stream != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(cmp.Or(rd.open.Ctx, context.Background()))
	rd.cancel = cancel
	stream, err := rd.r.Client.ReadResponse(ctx)
	if err != nil {
		return err
	}
	rd.stream = stream
	return stream.Send(&pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_Open{Open: &pluginv1.ReadOpen{
		Ctx: rd.r.callContext(ctx, ""), Status: int32(cmp.Or(rd.open.Status, http.StatusOK)), Stream: rd.open.Stream,
	}}})
}

// sendError is the error of a send that failed: the stream's own error,
// which a send only hints at.
func (rd *remoteReader) sendError(err error) error {
	if _, rerr := rd.stream.Recv(); rerr != nil && !errors.Is(rerr, io.EOF) {
		return rerr
	}
	return err
}

// until reads frames up to the ack of the last data frame, or up to done
// when the input ended (last).
func (rd *remoteReader) until(last bool) ([]Delta, error) {
	var out []Delta
	for {
		frame, err := rd.stream.Recv()
		if err != nil {
			return nil, rd.fail(err)
		}
		switch k := frame.GetKind().(type) {
		case *pluginv1.ReadResponseOut_Events:
			ds, err := rd.events(k.Events.GetEvents())
			if err != nil {
				return nil, rd.fail(err)
			}
			out = append(out, ds...)
		case *pluginv1.ReadResponseOut_Ack:
			if !last {
				return out, nil
			}
		case *pluginv1.ReadResponseOut_Done:
			if !last {
				return nil, rd.fail(errors.New("done before the reply's end"))
			}
			if err := rd.check.End(); err != nil {
				return nil, rd.fail(err)
			}
			rd.losses = irwire.DecodeLosses(k.Done.GetLosses())
			return out, nil
		default:
			return nil, rd.fail(errors.New("a frame is events, ack or done"))
		}
	}
}

// events checks the events of one frame and gives them in the IR.
func (rd *remoteReader) events(events []*irv1.Event) ([]Delta, error) {
	if err := rd.check.Check(events); err != nil {
		return nil, err
	}
	ds, err := rd.dec.Decode(events)
	if err != nil {
		return nil, err
	}
	for i := range ds {
		rd.own(&ds[i])
	}
	return ds, nil
}

// own makes d say what only the core may say: who issued a signature, and
// that a reply with tool calls stopped for them.
func (rd *remoteReader) own(d *Delta) {
	switch d.Op {
	case canon.DeltaBlockStart:
		rd.tools = rd.tools || d.Block.Kind == canon.BlockToolCall
		if d.Block.Signature != "" {
			d.Block.SignedBy = rd.by
		}
		if len(d.Block.Sealed) > 0 {
			d.Block.SealedBy = cmp.Or(d.Block.SealedBy, rd.by.Family)
		}
	case canon.DeltaReasoningState:
		d.SignedBy = rd.by
	case canon.DeltaSealed:
		d.SealedBy = cmp.Or(d.SealedBy, rd.by.Family)
	case canon.DeltaFinish:
		if rd.tools && d.Finish.Reason == canon.FinishStop {
			f := *d.Finish
			f.Reason = canon.FinishToolUse
			d.Finish = &f
		}
	}
}

// fail ends the reading with the converter's failure.
func (rd *remoteReader) fail(err error) error {
	if rd.cancel != nil {
		rd.cancel()
	}
	rd.err = rd.r.failed(SideOutbound, "read", err)
	return rd.err
}

// Losses implements LossReporter.
func (rd *remoteReader) Losses() []Loss { return rd.losses }

// remoteWriter writes one reply with a plugin's inbound side.
type remoteWriter struct {
	r    *remote
	open WriteOpen

	stream core.ConverterWriteStream
	cancel context.CancelFunc
	enc    irwire.Encoder
	head   *pluginv1.WriteHead
	// tokens are the tokens of the reply (WriteOpen.client_tokens); blocks
	// the kind and tool call id of each block so far.
	tokens map[string]string
	blocks map[int]writtenBlock
	losses []Loss
	err    error
	closed bool
}

type writtenBlock struct {
	kind canon.BlockKind
	id   string
}

// Head implements Writer: the head the plugin gave, before that the head of
// a reply that went well.
func (w *remoteWriter) Head() WriteHead {
	if w.head != nil {
		return WriteHead{Status: int(w.head.GetStatus()), ContentType: w.head.GetContentType()}
	}
	if w.open.Stream {
		return WriteHead{Status: http.StatusOK, ContentType: "text/event-stream"}
	}
	return WriteHead{Status: http.StatusOK, ContentType: "application/json"}
}

// Write implements Writer: the bytes the plugin wrote for events.
func (w *remoteWriter) Write(events []Delta) ([]byte, error) {
	if w.err != nil || w.closed || len(events) == 0 {
		return nil, w.err
	}
	if err := w.start(events); err != nil {
		return nil, w.fail(err)
	}
	w.unplaced(events)
	batch := &irv1.EventBatch{Events: w.enc.Encode(events)}
	if err := w.stream.Send(&pluginv1.WriteResponseIn{Kind: &pluginv1.WriteResponseIn_Events{Events: batch}}); err != nil {
		return nil, w.fail(w.sendError(err))
	}
	return w.until(false)
}

// Close implements Writer.
func (w *remoteWriter) Close() ([]byte, error) {
	if w.err != nil || w.closed {
		return nil, w.err
	}
	w.closed = true
	if err := w.start(nil); err != nil {
		return nil, w.fail(err)
	}
	defer w.cancel()
	if err := w.stream.CloseSend(); err != nil {
		return nil, w.fail(w.sendError(err))
	}
	out, err := w.until(true)
	if err != nil {
		return nil, err
	}
	w.r.Health.note(w.r.provider(SideInbound), false, 0)
	return out, nil
}

// start opens the stream before the first events of the reply, with the
// tokens those events need.
func (w *remoteWriter) start(first []Delta) error {
	if w.stream != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(cmp.Or(w.open.Ctx, context.Background()))
	w.cancel = cancel
	stream, err := w.r.Client.WriteResponse(ctx)
	if err != nil {
		return err
	}
	w.stream, w.blocks = stream, map[int]writtenBlock{}
	w.tokens = w.tokensOf(first)
	open := &pluginv1.WriteOpen{Ctx: w.r.callContext(ctx, ""), Stream: w.open.Stream, ClientTokens: w.tokens}
	if w.open.Request != nil {
		open.ClientModel = w.open.Request.Model
	}
	return stream.Send(&pluginv1.WriteResponseIn{Kind: &pluginv1.WriteResponseIn_Open{Open: open}})
}

// signed lists, in order, the values of events the signature codec would
// carry through the client: a signed tool call's id, a signed thinking
// block's signature, each with the token that stands for it.
func (w *remoteWriter) signed(events []Delta, each func(index int, value, token string)) {
	codec := w.open.Signature
	if codec == nil {
		return
	}
	for _, d := range events {
		signature, by := "", canon.Signer{}
		switch d.Op {
		case canon.DeltaBlockStart:
			w.blocks[d.Index] = writtenBlock{d.Block.Kind, d.Block.ToolID}
			signature, by = d.Block.Signature, d.Block.SignedBy
		case canon.DeltaReasoningState:
			signature, by = d.Text, d.SignedBy
		}
		if signature == "" {
			continue
		}
		if b := w.blocks[d.Index]; b.kind == canon.BlockToolCall {
			if token := codec.WrapToolID(b.id, by, signature); b.id != "" && token != b.id {
				each(d.Index, b.id, token)
			}
			continue
		}
		if token := codec.WrapThinking(by, signature); token != "" {
			each(d.Index, signature, token)
		}
	}
}

// tokensOf are the tokens of the first events of a reply: what the plugin
// is opened with. A reply that is one body comes as one batch, so these are
// all of its tokens.
func (w *remoteWriter) tokensOf(first []Delta) map[string]string {
	var tokens map[string]string
	w.signed(first, func(_ int, value, token string) {
		if tokens == nil {
			tokens = map[string]string{}
		}
		tokens[value] = token
	})
	return tokens
}

// unplaced records the signatures of later events: the plugin was opened
// before they came, so nothing carries them through the client. Each is a
// reasoning loss.
func (w *remoteWriter) unplaced(events []Delta) {
	w.signed(events, func(index int, value, _ string) {
		if _, placed := w.tokens[value]; !placed {
			w.losses = append(w.losses, Loss{Category: LossReasoning, Path: fmt.Sprintf("response.blocks[%d]", index),
				Note: "signature after the reply opened"})
		}
	})
}

func (w *remoteWriter) sendError(err error) error {
	if _, rerr := w.stream.Recv(); rerr != nil && !errors.Is(rerr, io.EOF) {
		return rerr
	}
	return err
}

// until reads frames up to the ack of the last events frame, or up to done
// when the input ended (last): one head before any data.
func (w *remoteWriter) until(last bool) ([]byte, error) {
	var out []byte
	for {
		frame, err := w.stream.Recv()
		if err != nil {
			return nil, w.fail(err)
		}
		switch k := frame.GetKind().(type) {
		case *pluginv1.WriteResponseOut_Head:
			if w.head != nil {
				return nil, w.fail(errors.New("a second head frame"))
			}
			w.head = k.Head
		case *pluginv1.WriteResponseOut_Data:
			if w.head == nil {
				return nil, w.fail(errors.New("data before the head frame"))
			}
			out = append(out, k.Data...)
		case *pluginv1.WriteResponseOut_Ack:
			if !last {
				return out, nil
			}
		case *pluginv1.WriteResponseOut_Done:
			switch {
			case !last:
				return nil, w.fail(errors.New("done before the reply's end"))
			case w.head == nil:
				return nil, w.fail(errors.New("done without a head frame"))
			}
			w.losses = append(w.losses, irwire.DecodeLosses(k.Done.GetLosses())...)
			return out, nil
		default:
			return nil, w.fail(errors.New("a frame is head, data, ack or done"))
		}
	}
}

// fail ends the writing with the converter's failure.
func (w *remoteWriter) fail(err error) error {
	if w.cancel != nil {
		w.cancel()
	}
	w.err = w.r.failed(SideInbound, "write", err)
	return w.err
}

// Losses implements LossReporter.
func (w *remoteWriter) Losses() []Loss { return canon.SortLosses(w.losses) }
