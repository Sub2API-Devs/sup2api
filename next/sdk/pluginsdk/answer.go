package pluginsdk

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// Answerer is implemented by a Platform that is responsible for the answer
// of its routes (manifest answer "plugin", capability platform.answer.v1):
// its upstream does not answer in the declared protocol of the endpoint, so
// the plugin turns the answer into it. Such a platform is an
// UpstreamBuilder as well. For every attempt
// (PlatformService.ExecuteStream) the SDK calls BuildUpstream, hands the
// request to the host, which sends it, and gives the upstream's answer to
// Answer as it arrives.
//
// Answer writes the answer in the declared protocol to w. The first Commit
// or Write is the commit point: before it nothing reached the client, and
// returning Classified or ClassifiedWithAnswer ends the attempt so that the
// host moves to another account by the classification. After it an error
// ends the stream; the client has part of an answer, so a failure belongs
// in the answer as an error of the declared protocol. Any other error
// before the commit point is a failure of the plugin, not of the account.
//
// in is the request of the attempt, ctx the context of the call: Fetch
// works in it, Relay does not. ctx ends when the host gives the attempt
// up; while a client that left is still billed the host keeps the call
// running and Answer reads the upstream to its end as usual.
type Answerer interface {
	Answer(ctx context.Context, in *pluginv1.ExecuteRequest, up *UpstreamResponse, w AnswerWriter) (*AnswerDone, error)
}

// UpstreamResponse is the upstream's answer to the request BuildUpstream
// built, uninterpreted: the host does not look at its content type, decode
// it or read usage from it, and a non-2xx answer arrives like any other.
type UpstreamResponse struct {
	Status int
	Header http.Header
	// Body is the answer's bytes as the host reads them; io.EOF is the end
	// of the answer, a *TransportError an exchange that broke.
	Body io.Reader
}

// TransportError is the error of UpstreamResponse.Body when the exchange
// with the upstream failed in transport after its head arrived.
type TransportError struct{ Reason string }

func (e *TransportError) Error() string { return "upstream transport error: " + e.Reason }

// AnswerHead is the head of the answer to the client.
type AnswerHead struct {
	// Status is a 2xx status; 0 means 200.
	Status int
	// ContentType is text/event-stream or application/json, as the
	// endpoint declares; empty takes the one of the request (meta.stream).
	ContentType string
	// Header holds only names the manifest lists in answerHeaders.
	Header http.Header
}

// AnswerWriter writes the answer of one attempt.
type AnswerWriter interface {
	// Commit is the commit point: it sends the head of the answer. Once.
	Commit(head AnswerHead) error
	// Write sends bytes of the answer in the declared protocol. The first
	// Write of an answer not committed yet commits it with the default
	// head.
	Write(p []byte) (int, error)
	// Committed reports whether the commit point has passed.
	Committed() bool
}

// AnswerDone is what the plugin states of a finished answer.
type AnswerDone struct {
	// UpstreamModel is recorded in the usage log (optional).
	UpstreamModel string
	// Detail is JSON for the usage log's detail (optional).
	Detail []byte
	// Usage is not used yet: leave it nil. The host reads the usage of
	// every answer from the bytes the plugin wrote, by the declared
	// rules, ignores a usage returned here and logs a warning (endpoints
	// of usageSource "plugin" are not served through Answer).
	Usage *pluginv1.UsageReport
}

// ClassifiedWithAnswer is Classified with what the client gets when no
// other account is left: the status and an error body in the shape of the
// declared protocol.
func ClassifiedWithAnswer(c *pluginv1.ClassifyErrorResponse, status int, body []byte) error {
	return &classifiedError{classification: c, status: status, body: body}
}

// maxAnswerFrame is the most bytes of the answer one frame carries, as the
// host's frames of the upstream's answer.
const maxAnswerFrame = 32 << 10

// kindAnswer is the execution of an ExecuteStream call.
const kindAnswer = "ExecuteStream"

// answerStream is the plugin's side of one ExecuteStream call.
type answerStream struct {
	stream pluginv1.PlatformService_ExecuteStreamServer
	in     *pluginv1.ExecuteRequest

	mu        sync.Mutex // serializes Send
	committed bool
}

var _ AnswerWriter = (*answerStream)(nil)

func (a *answerStream) send(f *pluginv1.ExecPluginFrame) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stream.Send(f)
}

func (a *answerStream) Committed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.committed
}

func (a *answerStream) Commit(head AnswerHead) error {
	if head.Status == 0 {
		head.Status = http.StatusOK
	}
	if head.Status/100 != 2 {
		return status.Errorf(codes.InvalidArgument, "the head of an answer has a 2xx status, not %d: a failure before the commit point is returned as Classified", head.Status)
	}
	if head.ContentType == "" {
		head.ContentType = "application/json"
		if a.in.GetMeta().GetStream() {
			head.ContentType = "text/event-stream"
		}
	}
	out := &pluginv1.AnswerHead{Status: int32(head.Status), ContentType: head.ContentType}
	for name, values := range head.Header {
		if len(values) == 0 {
			continue
		}
		if out.Headers == nil {
			out.Headers = map[string]string{}
		}
		out.Headers[strings.ToLower(name)] = strings.Join(values, ", ")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.committed {
		return status.Error(codes.FailedPrecondition, "an answer is committed once: this one already is")
	}
	if err := a.stream.Send(&pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Head{Head: out}}); err != nil {
		return err
	}
	a.committed = true
	return nil
}

func (a *answerStream) Write(p []byte) (int, error) {
	if !a.Committed() {
		if err := a.Commit(AnswerHead{}); err != nil {
			return 0, err
		}
	}
	for n := 0; n < len(p); {
		end := min(n+maxAnswerFrame, len(p))
		if err := a.send(&pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Data{Data: p[n:end]}}); err != nil {
			return n, err
		}
		n = end
	}
	return len(p), nil
}

// upstreamFeed turns the host's frames of the upstream's answer into an
// UpstreamResponse. The body is a pipe: a frame is taken from the stream
// only when the plugin reads, so the stream's flow control is the only
// buffer.
type upstreamFeed struct {
	head chan *UpstreamResponse // one value, or closed without one
	pr   *io.PipeReader
	pw   *io.PipeWriter
}

func newUpstreamFeed() *upstreamFeed {
	pr, pw := io.Pipe()
	return &upstreamFeed{head: make(chan *UpstreamResponse, 1), pr: pr, pw: pw}
}

// run reads the host's frames until the stream ends. cancel ends the call's
// context when the host gives the attempt up.
func (f *upstreamFeed) run(stream pluginv1.PlatformService_ExecuteStreamServer, cancel context.CancelFunc) {
	headed := false
	end := func(err error) {
		if !headed {
			close(f.head)
			headed = true
		}
		f.pw.CloseWithError(err)
	}
	for {
		frame, err := stream.Recv()
		if err != nil {
			// The host left the stream: the attempt is over, whatever the
			// plugin was doing.
			cancel()
			end(io.ErrUnexpectedEOF)
			return
		}
		switch k := frame.GetKind().(type) {
		case *pluginv1.ExecHostFrame_UpstreamHead:
			if headed {
				continue
			}
			headed = true
			header := http.Header{}
			for name, value := range k.UpstreamHead.GetHeaders() {
				header.Set(name, value)
			}
			f.head <- &UpstreamResponse{Status: int(k.UpstreamHead.GetStatus()), Header: header, Body: f.pr}
		case *pluginv1.ExecHostFrame_UpstreamData:
			if _, err := f.pw.Write(k.UpstreamData); err != nil {
				continue // the plugin stopped reading; frames are dropped
			}
		case *pluginv1.ExecHostFrame_UpstreamEnd:
			if reason := k.UpstreamEnd.GetTransportError(); reason != "" {
				end(&TransportError{Reason: reason})
				continue
			}
			end(io.EOF)
		case *pluginv1.ExecHostFrame_Cancel:
			// keep_reading: the host still feeds the answer and reads the
			// plugin's, to bill it; the plugin goes on as before.
			if !k.Cancel.GetKeepReading() {
				cancel()
			}
		}
	}
}

// ExecuteStream implements PlatformService.ExecuteStream over the
// platform's UpstreamBuilder and Answerer.
func (s platformServer) ExecuteStream(stream pluginv1.PlatformService_ExecuteStreamServer) error {
	answerer, ok := s.impl.(Answerer)
	builder, builds := s.impl.(UpstreamBuilder)
	if !ok || !builds {
		return status.Error(codes.Unimplemented, "this platform does not implement Answerer")
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	in := first.GetOpen()
	if in == nil {
		return status.Error(codes.InvalidArgument, "the first frame of an ExecuteStream is open")
	}
	ctx, cancel, err := s.runtime.bindExecution(stream.Context(), &execution{token: in.GetExecutionToken(), kind: kindAnswer})
	if err != nil {
		return err
	}
	defer cancel()

	a := &answerStream{stream: stream, in: in}
	request, err := builder.BuildUpstream(ctx, in)
	if err != nil {
		return a.failed(err)
	}
	if err := ValidateUpstreamRequest(request); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	if err := a.send(&pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Upstream{Upstream: request}}); err != nil {
		return err
	}

	feed := newUpstreamFeed()
	go feed.run(stream, cancel)
	// Whatever ends the call, the feed must not stay blocked on a body
	// nobody reads any more.
	defer feed.pr.CloseWithError(io.ErrClosedPipe)
	stop := context.AfterFunc(ctx, func() { feed.pr.CloseWithError(context.Cause(ctx)) })
	defer stop()

	var up *UpstreamResponse
	select {
	case up = <-feed.head:
	case <-ctx.Done():
		return status.FromContextError(ctx.Err()).Err()
	}
	if up == nil && ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	if up == nil {
		// The exchange ended without an answer's head: nothing to turn into
		// an answer. The host applies its default classification.
		return a.send(&pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Failed{Failed: &pluginv1.AttemptFailed{}}})
	}
	done, err := answerer.Answer(ctx, in, up, a)
	if err != nil {
		return a.failed(err)
	}
	if !a.Committed() {
		return status.Error(codes.Internal, "Answer returned without an answer: it neither committed one nor returned Classified")
	}
	return a.send(&pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Done{Done: execDone(done)}})
}

// failed ends the attempt with err: before the commit point a
// classification becomes AttemptFailed, the last frame of the stream; any
// other error, and every error after the commit point, ends the stream as
// it is.
func (a *answerStream) failed(err error) error {
	c := (*classifiedError)(nil)
	if a.Committed() || !errors.As(err, &c) {
		return err
	}
	return a.send(&pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Failed{Failed: &pluginv1.AttemptFailed{
		Classification: c.classification, Status: int32(c.status), Body: c.body,
	}}})
}

// execDone is done on the wire: the usage the plugin read, else the host's
// reading of the answer.
func execDone(done *AnswerDone) *pluginv1.ExecDone {
	if done == nil {
		done = &AnswerDone{}
	}
	out := &pluginv1.ExecDone{UpstreamModel: done.UpstreamModel, DetailJson: done.Detail}
	if done.Usage != nil {
		out.Report = &pluginv1.ExecDone_Usage{Usage: done.Usage}
		return out
	}
	out.Report = &pluginv1.ExecDone_HostUsage{HostUsage: &pluginv1.HostUsage{}}
	return out
}
