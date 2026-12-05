package pluginsdktest

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// Upstream is a recorded upstream answer the fake host feeds an
// ExecuteStream call.
type Upstream struct {
	// Status and Headers are the answer's head; Status 0 with a
	// TransportError is an exchange that broke before any answer.
	Status  int32
	Headers map[string]string
	// Chunks are the answer's bytes as the host read them, a frame each.
	Chunks [][]byte
	// TransportError breaks the exchange after Chunks.
	TransportError string
	// Cancel is sent before chunk CancelAt (after the last one when
	// CancelAt is len(Chunks)); nil sends none. Without keep_reading the
	// host stops feeding and cancels the stream's context, as it does.
	Cancel   *pluginv1.ExecCancel
	CancelAt int
}

// Chunked cuts body into chunks of at most size bytes.
func Chunked(body []byte, size int) [][]byte {
	var out [][]byte
	for len(body) > size {
		out, body = append(out, body[:size]), body[size:]
	}
	return append(out, body)
}

// StreamExecution is one ExecuteStream call as the host sees it: what the
// plugin sent, in the order the protocol allows. A frame the protocol does
// not allow (data before the head, a second upstream request, anything
// after the last frame) ends the call and is reported in Err.
type StreamExecution struct {
	*Execution
	// Request is the upstream request the plugin built, nil when it failed
	// before.
	Request *pluginv1.UpstreamRequest
	// Committed: the plugin sent the head of an answer. Head and Body are
	// the answer in the declared protocol.
	Committed bool
	Head      *pluginv1.AnswerHead
	Body      []byte
	// Failed is the plugin's verdict of an attempt it failed before the
	// commit point.
	Failed *pluginv1.AttemptFailed
	// Done is the last frame of an answered call.
	Done *pluginv1.ExecDone
}

// ExecuteStream makes one PlatformService.ExecuteStream call the way the
// host does: it issues the execution token, opens the stream with in,
// checks the upstream request the plugin sends as a relay's is checked,
// feeds upstream and collects the plugin's answer until the stream ends. It
// does not fail the test.
func (h *Harness) ExecuteStream(ctx context.Context, in *pluginv1.ExecuteRequest, upstream Upstream) *StreamExecution {
	in = proto.Clone(in).(*pluginv1.ExecuteRequest)
	e := &StreamExecution{Execution: h.Host.Begin(in)}
	defer e.End()
	in.ExecutionToken = e.token
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := h.Platform.ExecuteStream(ctx, largeMessages)
	if err != nil {
		e.Err = err
		return e
	}
	if err := stream.Send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_Open{Open: in}}); err != nil {
		e.Err = sendEnded(stream, err)
		return e
	}
	fed := make(chan struct{})
	feeding := false
	for {
		frame, err := stream.Recv()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				e.Err = err
			}
			break
		}
		if e.Failed != nil || e.Done != nil {
			e.Err = status.Error(codes.Internal, "the plugin sent a frame after the last one of the stream")
			break
		}
		switch k := frame.GetKind().(type) {
		case *pluginv1.ExecPluginFrame_Upstream:
			if e.Err = h.Host.admitUpstream(e, k.Upstream); e.Err != nil {
				break
			}
			feeding = true
			go func() {
				defer close(fed)
				feed(stream, upstream, cancel)
			}()
		case *pluginv1.ExecPluginFrame_Head:
			if e.Committed {
				e.Err = status.Error(codes.Internal, "the plugin committed the answer twice")
				break
			}
			e.Committed, e.Head = true, k.Head
		case *pluginv1.ExecPluginFrame_Data:
			if !e.Committed {
				e.Err = status.Error(codes.Internal, "the plugin sent bytes of the answer before its head")
				break
			}
			e.Body = append(e.Body, k.Data...)
		case *pluginv1.ExecPluginFrame_Failed:
			if e.Committed {
				e.Err = status.Error(codes.Internal, "the plugin failed the attempt after the commit point")
				break
			}
			e.Failed = k.Failed
			// The host stops the upstream exchange and closes the stream.
			cancel()
		case *pluginv1.ExecPluginFrame_Done:
			if !e.Committed {
				e.Err = status.Error(codes.Internal, "the plugin ended the stream without an answer")
				break
			}
			e.Done = k.Done
		}
		if e.Err != nil {
			break
		}
	}
	cancel()
	if feeding {
		<-fed
	}
	if e.Failed != nil && status.Code(e.Err) == codes.Canceled {
		// The call ended as the host ends a failed attempt: cancelled. Any
		// other error stands - a frame after failed is the plugin's fault.
		e.Err = nil
	}
	return e
}

// sendEnded is why a Send failed. A plugin may end the call before reading
// the open frame (a platform without Answerer returns Unimplemented at
// once); gRPC then reports io.EOF from Send and keeps the call's status for
// Recv, as the host's answerStream.ended reads it.
func sendEnded(stream pluginv1.PlatformService_ExecuteStreamClient, err error) error {
	if !errors.Is(err, io.EOF) {
		return err
	}
	for {
		if _, rerr := stream.Recv(); rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return status.Error(codes.Internal, "the plugin ended the stream before the open frame was sent")
			}
			return rerr
		}
	}
}

// admitUpstream applies the host's checks of the upstream request of an
// ExecuteStream call and records it.
func (f *FakeHost) admitUpstream(e *StreamExecution, request *pluginv1.UpstreamRequest) error {
	if e.Request != nil {
		return status.Error(codes.FailedPrecondition, "the plugin sent a second upstream request")
	}
	if err := pluginsdk.ValidateUpstreamRequest(request); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	if u, _ := url.Parse(request.GetUrl()); !f.upstreamHostAllowed(strings.ToLower(u.Hostname()), e.account) {
		return status.Errorf(codes.InvalidArgument, "upstream host %q is neither one of the manifest's externalServices nor of the account's upstream addresses", u.Hostname())
	}
	e.Request = request
	return nil
}

// cancelGrace is how long after a cancel frame the fake host cancels the
// stream's context.
const cancelGrace = 200 * time.Millisecond

// feed sends the host's frames of a recorded upstream answer. A send that
// fails ends it: the call is over.
func feed(stream pluginv1.PlatformService_ExecuteStreamClient, up Upstream, cancel context.CancelFunc) {
	send := func(f *pluginv1.ExecHostFrame) bool { return stream.Send(f) == nil }
	interrupt := func(at int) bool {
		if up.Cancel == nil || up.CancelAt != at {
			return true
		}
		if !send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_Cancel{Cancel: up.Cancel}}) {
			return false
		}
		if !up.Cancel.GetKeepReading() {
			// The plugin's side ends the call on the frame; the stream's
			// context is cancelled a moment later, as the host's is, so a
			// plugin that ignored the frame still sees the call end.
			time.AfterFunc(cancelGrace, cancel)
			return false
		}
		return true
	}
	if !send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_Accepted{Accepted: &pluginv1.UpstreamAccepted{}}}) {
		return
	}
	if up.Status != 0 && !send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_UpstreamHead{
		UpstreamHead: &pluginv1.UpstreamHead{Status: up.Status, Headers: up.Headers}}}) {
		return
	}
	var read int64
	for i, chunk := range up.Chunks {
		if !interrupt(i) || !send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_UpstreamData{UpstreamData: chunk}}) {
			return
		}
		read += int64(len(chunk))
	}
	if !interrupt(len(up.Chunks)) {
		return
	}
	send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_UpstreamEnd{
		UpstreamEnd: &pluginv1.UpstreamEnd{TransportError: up.TransportError, BytesRead: read}}})
}
