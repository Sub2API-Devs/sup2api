// Package convserver serves ConverterService from the two sides of protocol
// converters (irconv.Inbound, irconv.Outbound). It is the implementation
// behind pluginsdk.WithConverter and sdk/pluginsdk/converter.
package convserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
)

// Side is the converter of one protocol: either side may be nil.
type Side struct {
	In  irconv.Inbound
	Out irconv.Outbound
}

// Server is a ConverterService over the converters of a plugin.
type Server struct {
	pluginv1.UnimplementedConverterServiceServer
	sides    map[string]Side
	batching *Batching
}

// New serves sides, by protocol. batching nil sends every event of a reply
// read in a frame of its own.
func New(sides map[string]Side, batching *Batching) *Server {
	return &Server{sides: sides, batching: batching}
}

// inbound is the inbound side the call is for, with its context.
func (s *Server) inbound(ctx context.Context, c *pluginv1.ConvertContext) (irconv.Inbound, *irconv.Context, error) {
	side := s.sides[c.GetProtocol()]
	if side.In == nil {
		return nil, nil, status.Errorf(codes.Unimplemented, "no inbound converter for protocol %q", c.GetProtocol())
	}
	return side.In, convContext(ctx, c), nil
}

// outbound is the outbound side the call is for, with its context.
func (s *Server) outbound(ctx context.Context, c *pluginv1.ConvertContext) (irconv.Outbound, *irconv.Context, error) {
	side := s.sides[c.GetProtocol()]
	if side.Out == nil {
		return nil, nil, status.Errorf(codes.Unimplemented, "no outbound converter for protocol %q", c.GetProtocol())
	}
	return side.Out, convContext(ctx, c), nil
}

func convContext(ctx context.Context, c *pluginv1.ConvertContext) *irconv.Context {
	return &irconv.Context{
		Context: ctx, Protocol: c.GetProtocol(), EndpointID: c.GetEndpointId(), RequestID: c.GetRequestId(),
		PathParams: c.GetPathParams(), Headers: c.GetHeaders(), IRVersion: c.GetIrVersion(),
	}
}

// ParseRequest implements ConverterService. A request the converter
// rejects (*irconv.Reject) is an answer, not an error.
func (s *Server) ParseRequest(ctx context.Context, in *pluginv1.ParseRequestIn) (*pluginv1.ParseRequestOut, error) {
	side, cctx, err := s.inbound(ctx, in.GetCtx())
	if err != nil {
		return nil, err
	}
	req, losses, err := side.Parse(cctx, in.GetBody())
	var reject *irconv.Reject
	switch {
	case errors.As(err, &reject):
		return &pluginv1.ParseRequestOut{RejectReason: reasonOf(reject)}, nil
	case err != nil:
		return nil, failure(cctx, "parse", err)
	}
	return &pluginv1.ParseRequestOut{Request: req, Losses: losses}, nil
}

// BuildRequest implements ConverterService. A request the protocol cannot
// express (*irconv.Reject) fails with INVALID_ARGUMENT: the host skips the
// account.
func (s *Server) BuildRequest(ctx context.Context, in *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	side, cctx, err := s.outbound(ctx, in.GetCtx())
	if err != nil {
		return nil, err
	}
	built, err := side.Build(cctx, in.GetRequest(), irconv.BuildOptions{NoSignatureReplay: in.GetNoSignatureReplay(), Options: in.GetOptions()})
	if err != nil {
		return nil, failure(cctx, "build", err)
	}
	return &pluginv1.BuildRequestOut{
		Body: built.Body, PathSuffix: built.PathSuffix, Headers: built.Headers,
		Losses: built.Losses, UpstreamStream: built.UpstreamStream,
	}, nil
}

// ReadResponse implements ConverterService: open, the reply's bytes as
// they arrive, end. The events leave as the reader gives them, checked
// against the invariants of a reply first (irconv.EventChecker): a reader
// that breaks one fails here, where its author sees which.
func (s *Server) ReadResponse(stream pluginv1.ConverterService_ReadResponseServer) (err error) {
	defer recoverStream("ReadResponse", &err)
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	open := first.GetOpen()
	if open == nil {
		return status.Error(codes.InvalidArgument, "ReadResponse: the first frame must be open")
	}
	side, cctx, err := s.outbound(stream.Context(), open.GetCtx())
	if err != nil {
		return err
	}
	r, err := side.NewReader(cctx, irconv.ReadOpen{Stream: open.GetStream(), Status: int(open.GetStatus()), Headers: open.GetHeaders()})
	if err != nil {
		return failure(cctx, "open the reader", err)
	}
	rd := &reading{r: r, out: newSender(s.batching, func(events []*irv1.Event) error {
		return stream.Send(&pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Events{Events: &irv1.EventBatch{Events: events}}})
	})}
	defer rd.out.stop()
	for {
		frame, err := stream.Recv()
		if err != nil {
			return ended(err, "ReadResponse: the reply was not ended (end)")
		}
		switch k := frame.GetKind().(type) {
		case *pluginv1.ReadResponseIn_Data:
			if err = rd.feed(k.Data); err == nil {
				err = rd.out.also(func() error { return stream.Send(readAck) })
			}
		case *pluginv1.ReadResponseIn_End:
			if err = rd.end(k.End.GetTransportError()); err == nil {
				return stream.Send(&pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Done{Done: doneOf(r)}})
			}
		default:
			return status.Error(codes.InvalidArgument, "ReadResponse: a frame after open is data or end")
		}
		if err != nil {
			return failure(cctx, "read", err)
		}
	}
}

// The acks of the two reply streams: the input frame before was handled.
var (
	readAck  = &pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Ack{Ack: &pluginv1.ConvertAck{}}}
	writeAck = &pluginv1.WriteResponseOut{Kind: &pluginv1.WriteResponseOut_Ack{Ack: &pluginv1.ConvertAck{}}}
)

// reading is one reply being read: the reader, the invariants of what it
// gave so far and the frames it leaves in.
type reading struct {
	r     irconv.Reader
	check irconv.EventChecker
	out   *sender
	// failed: the reader returned the reply's error; it is not called again.
	failed bool
}

// feed reads the next bytes; what comes after the reply ended is not read.
func (rd *reading) feed(chunk []byte) error {
	if rd.check.Ended() {
		return nil
	}
	return rd.emit(rd.r.Feed(chunk))
}

// end closes the reader and sends what is held. A reader that ended the
// reply in a Feed is closed all the same: events it still gives break the
// invariants. A reply cut by a transport failure that the reader did not
// end is ended with that error.
func (rd *reading) end(transportError string) error {
	if !rd.failed {
		if err := rd.emit(rd.r.Close()); err != nil {
			return err
		}
	}
	if transportError != "" && !rd.check.Ended() {
		cut := &irconv.UpstreamError{Message: transportError, Retryable: true}
		if err := rd.emit(nil, cut); err != nil {
			return err
		}
	}
	if err := rd.check.End(); err != nil {
		return err
	}
	return rd.out.flush()
}

// emit sends the events of one Feed or Close. The reader's
// *irconv.UpstreamError is the reply's error event; any other error is the
// converter's failure.
func (rd *reading) emit(events []*irv1.Event, err error) error {
	var ue *irconv.UpstreamError
	if err != nil && !errors.As(err, &ue) {
		return err
	}
	if cerr := rd.check.Check(events); cerr != nil {
		return cerr
	}
	if ue != nil {
		rd.failed = true
		if rd.check.Ended() {
			return fmt.Errorf("the reader failed after it ended the reply: %w", err)
		}
		last := errorEvent(rd.check.Seq()+1, ue)
		if cerr := rd.check.Check([]*irv1.Event{last}); cerr != nil {
			return cerr
		}
		events = append(events[:len(events):len(events)], last)
	}
	return rd.out.add(events)
}

// errorEvent is the event of a reply's error.
func errorEvent(seq uint64, e *irconv.UpstreamError) *irv1.Event {
	class := irwire.ErrorClass(&canon.UpstreamError{Status: e.Status, Type: e.Type, Code: e.Code, Retryable: e.Retryable})
	return &irv1.Event{Seq: seq, Kind: &irv1.Event_Error{Error: &irv1.Error{
		Class: class, Status: int32(e.Status), Type: e.Type, Code: e.Code, Message: e.Message, Retryable: e.Retryable,
	}}}
}

// WriteResponse implements ConverterService: open, then the reply's events
// batch by batch, each written as it comes. The head leaves with the first
// bytes: an error event that comes before any content decides the status.
func (s *Server) WriteResponse(stream pluginv1.ConverterService_WriteResponseServer) (err error) {
	defer recoverStream("WriteResponse", &err)
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	open := first.GetOpen()
	if open == nil {
		return status.Error(codes.InvalidArgument, "WriteResponse: the first frame must be open")
	}
	side, cctx, err := s.inbound(stream.Context(), open.GetCtx())
	if err != nil {
		return err
	}
	w, err := side.NewWriter(cctx, irconv.WriteOpen{Stream: open.GetStream(), ClientModel: open.GetClientModel(), ClientTokens: open.GetClientTokens()})
	if err != nil {
		return failure(cctx, "open the writer", err)
	}
	wr := &writing{w: w, stream: stream}
	for {
		frame, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		batch := frame.GetEvents()
		if batch == nil {
			return status.Error(codes.InvalidArgument, "WriteResponse: a frame after open is events")
		}
		if err := wr.data(w.Write(batch.GetEvents())); err != nil {
			return failure(cctx, "write", err)
		}
		if err := stream.Send(writeAck); err != nil {
			return err
		}
	}
	if err := wr.close(); err != nil {
		return failure(cctx, "write", err)
	}
	return stream.Send(&pluginv1.WriteResponseOut{Kind: &pluginv1.WriteResponseOut_Done{Done: doneOf(w)}})
}

// writing is one reply being written.
type writing struct {
	w        irconv.Writer
	stream   pluginv1.ConverterService_WriteResponseServer
	headSent bool
}

// data sends the bytes of one Write or Close, after the head when they are
// the first. Bytes that come with an error are sent all the same.
func (wr *writing) data(b []byte, werr error) error {
	if len(b) > 0 {
		if err := wr.head(); err != nil {
			return err
		}
		if err := wr.stream.Send(&pluginv1.WriteResponseOut{Kind: &pluginv1.WriteResponseOut_Data{Data: b}}); err != nil {
			return err
		}
	}
	return werr
}

func (wr *writing) head() error {
	if wr.headSent {
		return nil
	}
	wr.headSent = true
	h := wr.w.Head()
	return wr.stream.Send(&pluginv1.WriteResponseOut{Kind: &pluginv1.WriteResponseOut_Head{Head: &pluginv1.WriteHead{Status: int32(h.Status), ContentType: h.ContentType}}})
}

// close ends the reply; one without bytes still has its head.
func (wr *writing) close() error {
	if err := wr.data(wr.w.Close()); err != nil {
		return err
	}
	return wr.head()
}

// doneOf is the last frame of a reply read or written by side.
func doneOf(side any) *pluginv1.ConvertDone {
	lr, ok := side.(irconv.LossReporter)
	if !ok {
		return &pluginv1.ConvertDone{}
	}
	return &pluginv1.ConvertDone{Losses: lr.Losses()}
}

// ended is the error of a stream whose input stopped at err before its
// last frame: the host going away is the host's error, a clean end a broken
// frame order.
func ended(err error, msg string) error {
	if errors.Is(err, io.EOF) {
		return status.Error(codes.InvalidArgument, msg)
	}
	return err
}

func reasonOf(r *irconv.Reject) string {
	if r.Reason == "" {
		return "invalid request"
	}
	return r.Reason
}

// failure is err of a converter step as a gRPC status: a rejection is
// INVALID_ARGUMENT, anything else the converter's failure (INTERNAL).
func failure(ctx *irconv.Context, step string, err error) error {
	if _, ok := status.FromError(err); ok {
		return err
	}
	var reject *irconv.Reject
	if errors.As(err, &reject) {
		return status.Error(codes.InvalidArgument, reasonOf(reject))
	}
	return status.Errorf(codes.Internal, "converter %s: %s: %v", ctx.Protocol, step, err)
}

// recoverStream turns a panic of a converter in a stream call into the
// call's error, as the SDK's unary interceptor does for the other calls.
func recoverStream(method string, err *error) {
	r := recover()
	if r == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "pluginsdk: panic in ConverterService.%s: %v\n%s", method, r, debug.Stack())
	*err = status.Errorf(codes.Internal, "plugin panic: %v", r)
}
