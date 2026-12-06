package pluginsdktest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// The fake host calls a plugin's converters (ConverterService) the way the
// core does and checks what the core checks: the order of the frames of the
// two reply streams (an ack for every input frame) and the invariants of the events read. Harness has the
// four calls; Converters also reads every reply with the plugin served
// batched and fails a test whose events differ.

// convertTimeout bounds one converter call: a plugin that stops answering
// fails the test instead of hanging it.
const convertTimeout = 30 * time.Second

// UpstreamReply is an upstream's reply as the host hands it to an outbound
// side: its head, its bytes in the pieces they arrived in and how it ended.
type UpstreamReply struct {
	Status  int
	Headers map[string]string // lower-cased names
	Stream  bool
	Chunks  [][]byte
	// TransportError, when set, cut the reply after Chunks.
	TransportError string
}

// ReadResult is what an outbound side read of a reply.
type ReadResult struct {
	// Events are the reply's events in order; Frames the same events as
	// the frames carried them.
	Events []*irv1.Event
	Frames [][]*irv1.Event
	Losses []*irv1.Loss
	// Acks counts the data frames the plugin acknowledged: all of them.
	Acks int
}

// ClientReply is a reply in the IR as the host hands it to an inbound
// side: Batches are its events as the reader gave them.
type ClientReply struct {
	Stream       bool
	ClientModel  string
	ClientTokens map[string]string
	Batches      [][]*irv1.Event
}

// WriteResult is what an inbound side wrote of a reply.
type WriteResult struct {
	Head *pluginv1.WriteHead
	// Body is the reply's bytes; Chunks the same bytes as the frames
	// carried them.
	Body   []byte
	Chunks [][]byte
	Losses []*irv1.Loss
	// Acks counts the events frames the plugin acknowledged: all of them.
	Acks int
}

// ParseRequest calls the inbound side of ctx.Protocol with a client
// request.
func (h *Harness) ParseRequest(ctx *pluginv1.ConvertContext, body []byte) (*pluginv1.ParseRequestOut, error) {
	c, cancel := context.WithTimeout(context.Background(), convertTimeout)
	defer cancel()
	return h.Converter.ParseRequest(c, &pluginv1.ParseRequestIn{Ctx: ctx, Body: body})
}

// BuildRequest calls the outbound side of in.Ctx.Protocol with a request
// in the IR.
func (h *Harness) BuildRequest(in *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	c, cancel := context.WithTimeout(context.Background(), convertTimeout)
	defer cancel()
	return h.Converter.BuildRequest(c, in)
}

// ReadResponse has the outbound side of ctx.Protocol read reply. The
// result is checked as the core checks it: frames of events, then one done
// frame and nothing after it; the events keep the invariants of a reply
// (irconv.EventChecker). A broken rule is the returned error.
func (h *Harness) ReadResponse(ctx *pluginv1.ConvertContext, reply UpstreamReply) (*ReadResult, error) {
	c, cancel := context.WithTimeout(context.Background(), convertTimeout)
	defer cancel()
	stream, err := h.Converter.ReadResponse(c)
	if err != nil {
		return nil, err
	}
	frames := []*pluginv1.ReadResponseIn{{Kind: &pluginv1.ReadResponseIn_Open{Open: &pluginv1.ReadOpen{
		Ctx: ctx, Status: int32(reply.Status), Headers: reply.Headers, Stream: reply.Stream,
	}}}}
	for _, chunk := range reply.Chunks {
		frames = append(frames, &pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_Data{Data: chunk}})
	}
	frames = append(frames, &pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_End{End: &pluginv1.ReadEnd{TransportError: reply.TransportError}}})
	go sendAll(stream.Send, stream.CloseSend, frames)

	out := &ReadResult{}
	var check irconv.EventChecker
	err = receive(stream.Recv, func(f *pluginv1.ReadResponseOut) (bool, error) {
		switch k := f.GetKind().(type) {
		case *pluginv1.ReadResponseOut_Events:
			events := k.Events.GetEvents()
			out.Events, out.Frames = append(out.Events, events...), append(out.Frames, events)
			return false, check.Check(events)
		case *pluginv1.ReadResponseOut_Ack:
			out.Acks++
			return false, nil
		case *pluginv1.ReadResponseOut_Done:
			out.Losses = k.Done.GetLosses()
			if out.Acks != len(reply.Chunks) {
				return true, fmt.Errorf("%d acks for %d data frames", out.Acks, len(reply.Chunks))
			}
			return true, check.End()
		}
		return false, errors.New("a frame is events, ack or done")
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// WriteResponse has the inbound side of ctx.Protocol write reply. The
// result is checked as the core checks it: one head frame before any data,
// then one done frame and nothing after it. A broken rule is the returned
// error.
func (h *Harness) WriteResponse(ctx *pluginv1.ConvertContext, reply ClientReply) (*WriteResult, error) {
	c, cancel := context.WithTimeout(context.Background(), convertTimeout)
	defer cancel()
	stream, err := h.Converter.WriteResponse(c)
	if err != nil {
		return nil, err
	}
	frames := []*pluginv1.WriteResponseIn{{Kind: &pluginv1.WriteResponseIn_Open{Open: &pluginv1.WriteOpen{
		Ctx: ctx, Stream: reply.Stream, ClientModel: reply.ClientModel, ClientTokens: reply.ClientTokens,
	}}}}
	for _, batch := range reply.Batches {
		frames = append(frames, &pluginv1.WriteResponseIn{Kind: &pluginv1.WriteResponseIn_Events{Events: &irv1.EventBatch{Events: batch}}})
	}
	go sendAll(stream.Send, stream.CloseSend, frames)

	out := &WriteResult{}
	err = receive(stream.Recv, func(f *pluginv1.WriteResponseOut) (bool, error) {
		switch k := f.GetKind().(type) {
		case *pluginv1.WriteResponseOut_Head:
			if out.Head != nil {
				return false, errors.New("a second head frame")
			}
			out.Head = k.Head
			return false, nil
		case *pluginv1.WriteResponseOut_Data:
			if out.Head == nil {
				return false, errors.New("data before the head frame")
			}
			out.Body, out.Chunks = append(out.Body, k.Data...), append(out.Chunks, k.Data)
			return false, nil
		case *pluginv1.WriteResponseOut_Ack:
			out.Acks++
			return false, nil
		case *pluginv1.WriteResponseOut_Done:
			out.Losses = k.Done.GetLosses()
			switch {
			case out.Head == nil:
				return true, errors.New("done without a head frame")
			case out.Acks != len(reply.Batches):
				return true, fmt.Errorf("%d acks for %d events frames", out.Acks, len(reply.Batches))
			}
			return true, nil
		}
		return false, errors.New("a frame is head, data, ack or done")
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// sendAll sends the frames of one call and ends its input. A send that
// fails shows in what the call answers.
func sendAll[F any](send func(F) error, closeSend func() error, frames []F) {
	for _, f := range frames {
		if send(f) != nil {
			return
		}
	}
	_ = closeSend()
}

// receive reads the answer of one stream call frame by frame. take reports
// the done frame; the stream must end right after it and not before.
func receive[F any](recv func() (F, error), take func(F) (done bool, err error)) error {
	done := false
	for {
		f, err := recv()
		switch {
		case errors.Is(err, io.EOF) && done:
			return nil
		case errors.Is(err, io.EOF):
			return errors.New("pluginsdktest: the stream ended without a done frame")
		case err != nil:
			return err
		case done:
			return errors.New("pluginsdktest: a frame after the done frame")
		}
		if done, err = take(f); err != nil {
			return fmt.Errorf("pluginsdktest: %w", err)
		}
	}
}

// Converters is a plugin's converters served twice: every event the
// outbound side reads in a frame of its own, as the SDK sends by default
// (the embedded Harness), and batched (pluginsdk.WithConverterBatching).
// ReadResponse runs both ways and fails the test when the two disagree:
// batching is how events travel, never what they are. The other calls are
// the embedded Harness's.
type Converters struct {
	*Harness
	Batched *Harness
}

// StartConverters serves p both ways; opts are those of Start. The batched
// run takes the plugin's own batching when opts.SDK sets one; the other
// run sends event by event whatever opts.SDK says.
func StartConverters(t testing.TB, p any, opts Options) *Converters {
	t.Helper()
	single, batched := opts, opts
	single.SDK = append(opts.SDK[:len(opts.SDK):len(opts.SDK)], pluginsdk.WithConverterBatching(1, 0, 0))
	batched.SDK = append([]pluginsdk.Option{pluginsdk.WithConverterBatching(8, 0, 0)}, opts.SDK...)
	return &Converters{Harness: Start(t, p, single), Batched: Start(t, p, batched)}
}

// ReadResponse reads reply both ways: the events and the losses must be
// the same, and the call fail or not the same way.
func (c *Converters) ReadResponse(ctx *pluginv1.ConvertContext, reply UpstreamReply) (*ReadResult, error) {
	c.T.Helper()
	one, err := c.Harness.ReadResponse(ctx, reply)
	all, berr := c.Batched.ReadResponse(ctx, reply)
	if code(err) != code(berr) {
		c.T.Fatalf("pluginsdktest: ReadResponse: event by event and batched differ: %v / %v", err, berr)
	}
	if err != nil {
		return nil, err
	}
	if !sameMessages(one.Events, all.Events) || !sameMessages(one.Losses, all.Losses) {
		c.T.Fatalf("pluginsdktest: ReadResponse: event by event and batched differ\nevent by event: %v %v\nbatched:        %v %v", one.Events, one.Losses, all.Events, all.Losses)
	}
	return one, nil
}

func code(err error) codes.Code {
	if s, ok := status.FromError(err); ok {
		return s.Code()
	}
	return codes.Unknown
}

func sameMessages[M proto.Message](a, b []M) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !proto.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}
