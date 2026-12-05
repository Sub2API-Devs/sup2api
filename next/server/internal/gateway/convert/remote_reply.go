package convert

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The two reply streams of a plugin's converter (ConverterService
// ReadResponse and WriteResponse) as a Reader and a Writer. A stream
// advances with the reply: every data frame and every events frame is
// answered with one ack once the plugin handled it, so a Feed or a Write
// returns what its input gave. An ack no frame asked for, or a frame left
// without one, is the converter's failure (acks).
//
// A stream lives under the context its reply was opened with (ReadOpen.Ctx,
// WriteOpen.Ctx: the attempt's): a reply read on after the client
// left is converted to its end, and a reader or writer that is dropped
// unfinished (the probe of a held answer) is released when that context
// ends.

// errCut is what a reply that ended before its end is told the plugin's
// reader as: it ends such a reply with a retryable error event.
const errCut = "upstream stream ended unexpectedly"

// acks counts the frames of a stream that ask for an ack and the acks that
// came. A step waits for the ack of its frame, so an ack too many shows as
// one no frame asked for, by the end of the stream at the latest.
type acks struct{ asked, came int }

// ack takes one ack and reports whether every frame so far has its own.
func (a *acks) ack() (all bool, err error) {
	if a.came++; a.came > a.asked {
		return false, errors.New("an ack no frame asked for")
	}
	return a.came == a.asked, nil
}

// given is the error of a reply given up: the context it is converted
// under ended. A step after that sends the plugin nothing, rather than
// racing the stream's cancel, which gRPC applies asynchronously (a frame
// sent meanwhile could still be answered). It is no failure of the
// converter (remote.failed).
func given(ctx context.Context) error {
	if ctx.Err() == nil {
		return nil
	}
	return context.Cause(ctx)
}

// remoteReader reads one reply with a plugin's outbound side.
type remoteReader struct {
	r    *remote
	open ReadOpen

	// stream is opened with the first bytes: a reader nothing is fed costs
	// the plugin nothing.
	stream core.ConverterReadStream
	limit  streamLimit
	acks   acks

	check irconv.EventChecker
	dec   irwire.Decoder
	// by signs what the reader gives: the account the request went to.
	by canon.Signer
	// endpoint is the upstream endpoint the request was built for
	// (Built.EndpointID), told the plugin when the stream opens.
	endpoint string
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
	if err := given(rd.under()); err != nil {
		return nil, rd.fail(err)
	}
	if err := rd.start(); err != nil {
		return nil, rd.fail(err)
	}
	rd.acks.asked++
	if err := sent(&rd.limit, rd.stream.Send, &pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_Data{Data: chunk}}); err != nil {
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
	defer rd.limit.end()
	err := sent(&rd.limit, rd.stream.Send, &pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_End{End: &pluginv1.ReadEnd{TransportError: errCut}}})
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
	ctx := rd.limit.open(rd.r, rd.under())
	stream, err := rd.r.Client.ReadResponse(ctx)
	if err != nil {
		return err
	}
	rd.stream = stream
	return sent(&rd.limit, stream.Send, &pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_Open{Open: &pluginv1.ReadOpen{
		Ctx: rd.r.callContext(ctx, rd.endpoint), Status: int32(cmp.Or(rd.open.Status, http.StatusOK)), Stream: rd.open.Stream,
	}}})
}

// under is the context the reply is read under.
func (rd *remoteReader) under() context.Context {
	return cmp.Or(rd.open.Ctx, context.Background())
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
		frame, err := awaited(&rd.limit, rd.stream.Recv)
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
			all, err := rd.acks.ack()
			if err != nil {
				return nil, rd.fail(err)
			}
			if all && !last {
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

// own makes d say what only the core may say: who issued a signature, that
// no token stands for it yet, and that a reply with tool calls stopped for
// them.
func (rd *remoteReader) own(d *Delta) {
	d.GTS1 = ""
	switch d.Op {
	case canon.DeltaBlockStart:
		rd.tools = rd.tools || d.Block.Kind == canon.BlockToolCall
		d.Block.GTS1 = ""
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
	rd.err = rd.r.failed(rd.under(), SideOutbound, "read", rd.limit.fail(err))
	return rd.err
}

// Losses implements LossReporter.
func (rd *remoteReader) Losses() []Loss { return rd.losses }

// remoteWriter writes one reply with a plugin's inbound side.
type remoteWriter struct {
	r    *remote
	open WriteOpen

	stream core.ConverterWriteStream
	limit  streamLimit
	acks   acks
	enc    irwire.Encoder
	head   *pluginv1.WriteHead
	// blocks are the kind and tool call id of each block so far: what a
	// signature that comes after its block's start is the signature of.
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
	if err := given(w.under()); err != nil {
		return nil, w.fail(err)
	}
	events, tokens := w.tokened(events)
	if err := w.start(tokens); err != nil {
		return nil, w.fail(err)
	}
	w.acks.asked++
	batch := &irv1.EventBatch{Events: w.enc.Encode(events)}
	if err := sent(&w.limit, w.stream.Send, &pluginv1.WriteResponseIn{Kind: &pluginv1.WriteResponseIn_Events{Events: batch}}); err != nil {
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
	defer w.limit.end()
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

// under is the context the reply is written under.
func (w *remoteWriter) under() context.Context {
	return cmp.Or(w.open.Ctx, context.Background())
}

// start opens the stream before the first events of the reply, with their
// tokens: a reply that is one body comes as one batch, so a writer of one
// has all of its tokens when it opens.
func (w *remoteWriter) start(tokens map[string]string) error {
	if w.stream != nil {
		return nil
	}
	ctx := w.limit.open(w.r, w.under())
	stream, err := w.r.Client.WriteResponse(ctx)
	if err != nil {
		return err
	}
	w.stream = stream
	open := &pluginv1.WriteOpen{Ctx: w.r.callContext(ctx, w.open.EndpointID), Stream: w.open.Stream, ClientTokens: tokens}
	if w.open.Request != nil {
		open.ClientModel = w.open.Request.Model
	}
	return sent(&w.limit, stream.Send, &pluginv1.WriteResponseIn{Kind: &pluginv1.WriteResponseIn_Open{Open: open}})
}

// tokened gives events as the plugin gets them: each one that brings a
// signature carries the token the signature codec makes for it (IR v1
// client_token), which the plugin's writer places where its protocol
// carries the value. A signed tool call's token is the id the client gets,
// a signed block's of another kind stands for its signature. tokens are
// the same by the value each stands for (WriteOpen.client_tokens). The
// plugin never sees how a token is made; events itself is left as it is.
func (w *remoteWriter) tokened(events []Delta) (out []Delta, tokens map[string]string) {
	codec := w.open.Signature
	if codec == nil {
		return events, nil
	}
	if w.blocks == nil {
		w.blocks = map[int]writtenBlock{}
	}
	out = events
	for i, d := range events {
		signature, by := "", canon.Signer{}
		switch {
		case d.Op == canon.DeltaBlockStart && d.Block != nil:
			w.blocks[d.Index] = writtenBlock{d.Block.Kind, d.Block.ToolID}
			signature, by = d.Block.Signature, d.Block.SignedBy
		case d.Op == canon.DeltaReasoningState:
			signature, by = d.Text, d.SignedBy
		}
		if signature == "" {
			continue
		}
		value, token := signature, ""
		if b := w.blocks[d.Index]; b.kind != canon.BlockToolCall {
			token = codec.WrapThinking(by, signature)
		} else if token = codec.WrapToolID(b.id, by, signature); token != b.id {
			value = b.id
		}
		if token == "" || token == value {
			continue
		}
		if tokens == nil {
			out, tokens = slices.Clone(events), map[string]string{}
		}
		tokens[value] = token
		if d.Op == canon.DeltaReasoningState {
			out[i].GTS1 = token
			continue
		}
		block := *d.Block
		block.GTS1 = token
		out[i].Block = &block
	}
	return out, tokens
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
		frame, err := awaited(&w.limit, w.stream.Recv)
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
			all, err := w.acks.ack()
			if err != nil {
				return nil, w.fail(err)
			}
			if all && !last {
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
	w.err = w.r.failed(w.under(), SideInbound, "write", w.limit.fail(err))
	return w.err
}

// Losses implements LossReporter.
func (w *remoteWriter) Losses() []Loss { return canon.SortLosses(w.losses) }
