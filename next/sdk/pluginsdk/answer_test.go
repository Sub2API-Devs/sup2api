package pluginsdk_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

const answerManifest = `{
  "apiVersion": 1, "key": "plat", "version": "0.1.0", "publisher": "test", "runtime": "grpc",
  "capabilities": [{"id": "platform.adapter.v1"}, {"id": "platform.answer.v1"}],
  "externalServices": ["up.example.com"]
}`

// answering is a platform responsible for its answers; a test scripts its
// Answer.
type answering struct {
	minimalPlatform
	build  func(context.Context, *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error)
	answer func(context.Context, *pluginv1.ExecuteRequest, *pluginsdk.UpstreamResponse, pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error)
}

func (p *answering) BuildUpstream(ctx context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	if p.build != nil {
		return p.build(ctx, in)
	}
	return upstreamOf(in)
}

func (p *answering) Answer(ctx context.Context, in *pluginv1.ExecuteRequest, up *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	return p.answer(ctx, in, up, w)
}

func startAnswering(t *testing.T, p *answering) *pluginsdktest.Harness {
	t.Helper()
	return pluginsdktest.Start(t, p, pluginsdktest.Options{Manifest: []byte(answerManifest)})
}

func streamRequest(stream bool) *pluginv1.ExecuteRequest {
	in := executeRequest()
	in.Meta.Protocol, in.Meta.Stream = "anthropic.messages", stream
	return in
}

func sse(event, data string) string { return "event: " + event + "\ndata: " + data + "\n\n" }

var (
	sseStart = sse("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`)
	sseText  = sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		sse("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`) +
		sse("content_block_stop", `{"type":"content_block_stop","index":0}`)
	sseEnd = sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`) +
		sse("message_stop", `{"type":"message_stop"}`)
	sseError = sse("error", `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)

	sseAnswer = sseStart + sseText + sseEnd
)

// cuts are the ways a test cuts an upstream answer into the host's frames:
// byte by byte, at random, and whole.
func cuts(body string) map[string][][]byte {
	rnd := rand.New(rand.NewPCG(7, 11))
	var random [][]byte
	for rest := []byte(body); len(rest) > 0; {
		n := min(1+rnd.IntN(40), len(rest))
		random, rest = append(random, rest[:n]), rest[n:]
	}
	return map[string][][]byte{
		"bytes":  pluginsdktest.Chunked([]byte(body), 1),
		"random": random,
		"whole":  {[]byte(body)},
	}
}

// held answers a stream through HoldUntilContent, as a plugin does.
func held(ctx context.Context, in *pluginv1.ExecuteRequest, up *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	hold := pluginsdk.HoldUntilContent(in.GetMeta().GetProtocol(), w)
	if _, err := io.Copy(hold, up.Body); err != nil {
		return nil, err
	}
	if e := hold.Err(); e != nil {
		return nil, pluginsdk.ClassifiedWithAnswer(&pluginv1.ClassifyErrorResponse{Reason: e.Type}, e.Status, e.Body)
	}
	return &pluginsdk.AnswerDone{UpstreamModel: "up-m"}, hold.Close()
}

// A streamed answer comes back byte for byte however the upstream's bytes
// were cut, committed with the head of an event stream, and ends with the
// host reading the usage.
func TestAnswerStreamedAnyCut(t *testing.T) {
	h := startAnswering(t, &answering{answer: held})
	if !slices.Contains(h.Info.GetCapabilities(), manifest.CapPlatformAnswer) {
		t.Fatalf("capabilities %v lack %s", h.Info.GetCapabilities(), manifest.CapPlatformAnswer)
	}
	for name, chunks := range cuts(sseAnswer) {
		e := h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{Status: 200, Chunks: chunks})
		switch {
		case e.Err != nil || e.Failed != nil:
			t.Fatalf("%s: %v %v", name, e.Err, e.Failed)
		case !e.Committed || e.Head.GetStatus() != 200 || e.Head.GetContentType() != "text/event-stream":
			t.Errorf("%s: head %v", name, e.Head)
		case string(e.Body) != sseAnswer:
			t.Errorf("%s: answer differs:\n%s", name, e.Body)
		case e.Done.GetUpstreamModel() != "up-m" || e.Done.GetHostUsage() == nil:
			t.Errorf("%s: done %v", name, e.Done)
		case e.Request.GetUrl() != "https://up.example.com/v1/x" || !bytes.Equal(e.Request.GetBody(), streamRequest(true).GetBody()):
			t.Errorf("%s: upstream request %v", name, e.Request)
		}
	}
}

// An answer that is one body: the plugin reads the upstream to its end,
// then commits with its own head, or lets the first Write commit with the
// default one. The usage it read goes in the last frame.
func TestAnswerJSON(t *testing.T) {
	usage := &pluginv1.UsageReport{Tokens: &pluginv1.UsageTokens{OutputTokens: 3}}
	p := &answering{}
	h := startAnswering(t, p)
	upstream := pluginsdktest.Upstream{Status: 200, Headers: map[string]string{"x-up": "1"}, Chunks: cuts(`{"private":"hi"}`)["bytes"]}

	p.answer = func(_ context.Context, _ *pluginv1.ExecuteRequest, up *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
		raw, err := io.ReadAll(up.Body)
		if err != nil || up.Status != 200 || up.Header.Get("X-Up") != "1" || string(raw) != `{"private":"hi"}` {
			return nil, errors.New("upstream answer not as fed")
		}
		if w.Committed() {
			return nil, errors.New("committed before anything was written")
		}
		if err := w.Commit(pluginsdk.AnswerHead{Status: 201, Header: http.Header{"X-Request-Id": {"r1"}}}); err != nil {
			return nil, err
		}
		_, err = w.Write([]byte(`{"content":"hi"}`))
		return &pluginsdk.AnswerDone{Detail: []byte(`{"k":1}`), Usage: usage}, err
	}
	e := h.ExecuteStream(context.Background(), streamRequest(false), upstream)
	if e.Err != nil || string(e.Body) != `{"content":"hi"}` || e.Head.GetStatus() != 201 || e.Head.GetContentType() != "application/json" ||
		e.Head.GetHeaders()["x-request-id"] != "r1" || e.Done.GetUsage().GetTokens().GetOutputTokens() != 3 || string(e.Done.GetDetailJson()) != `{"k":1}` {
		t.Fatalf("committed answer: %v head %v body %s done %v", e.Err, e.Head, e.Body, e.Done)
	}

	// A large body goes in frames; the first Write commits.
	large := bytes.Repeat([]byte("a"), 100<<10)
	p.answer = func(_ context.Context, _ *pluginv1.ExecuteRequest, up *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
		_, err := w.Write(large)
		return nil, err
	}
	e = h.ExecuteStream(context.Background(), streamRequest(false), upstream)
	if e.Err != nil || !bytes.Equal(e.Body, large) || e.Head.GetStatus() != 200 || e.Head.GetContentType() != "application/json" || e.Done.GetHostUsage() == nil {
		t.Fatalf("default head: %v head %v, %d bytes, done %v", e.Err, e.Head, len(e.Body), e.Done)
	}
}

// Before the commit point a classification ends the attempt for the host
// to move on: from Answer (with what the client gets when no account is
// left) and from BuildUpstream (nothing was sent).
func TestAnswerFailsBeforeCommit(t *testing.T) {
	cls := &pluginv1.ClassifyErrorResponse{Reason: "rate limited"}
	p := &answering{}
	h := startAnswering(t, p)

	p.answer = func(_ context.Context, _ *pluginv1.ExecuteRequest, up *pluginsdk.UpstreamResponse, _ pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
		// The host stops the exchange on the verdict: the answer need not
		// be read to its end.
		return nil, pluginsdk.ClassifiedWithAnswer(cls, up.Status, []byte(`{"type":"error"}`))
	}
	e := h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{Status: 429, Chunks: cuts(strings.Repeat("x", 1<<20))["whole"]})
	if e.Err != nil || e.Committed || e.Done != nil || e.Failed.GetClassification().GetReason() != "rate limited" ||
		e.Failed.GetStatus() != 429 || string(e.Failed.GetBody()) != `{"type":"error"}` {
		t.Fatalf("failed attempt: %v committed=%v failed=%v", e.Err, e.Committed, e.Failed)
	}

	p.build = func(context.Context, *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
		return nil, pluginsdk.Classified(cls)
	}
	e = h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{Status: 200})
	if e.Err != nil || e.Request != nil || e.Failed.GetClassification().GetReason() != "rate limited" || e.Failed.GetStatus() != 0 {
		t.Fatalf("failed build: %v request=%v failed=%v", e.Err, e.Request, e.Failed)
	}
}

// A streamed answer whose first event is an error is not committed: the
// Hold gives the error in the declared protocol's shape and the attempt
// fails where the host can still move on. After content the same event is
// part of the answer.
func TestAnswerHoldsBackAnErrorFirst(t *testing.T) {
	h := startAnswering(t, &answering{answer: held})
	for name, chunks := range cuts(sseStart + sseError + sseText) {
		e := h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{Status: 200, Chunks: chunks})
		if e.Err != nil || e.Committed || e.Failed.GetStatus() != 529 || e.Failed.GetClassification().GetReason() != "overloaded_error" ||
			string(e.Failed.GetBody()) != `{"error":{"message":"busy","type":"overloaded_error"},"type":"error"}` {
			t.Fatalf("%s: %v committed=%v failed=%v", name, e.Err, e.Committed, e.Failed)
		}
	}
	late := sseStart + sseText + sseError
	e := h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{Status: 200, Chunks: cuts(late)["random"]})
	if e.Err != nil || e.Failed != nil || string(e.Body) != late || e.Done == nil {
		t.Fatalf("error after content: %v failed=%v\n%s", e.Err, e.Failed, e.Body)
	}
}

// An error that is no classification is the plugin's failure: the stream
// ends with it, before the commit point (the host moves on without
// touching the account) or after (the answer is cut). An Answer that
// returns with no answer at all is one too.
func TestAnswerPluginFailures(t *testing.T) {
	p := &answering{}
	h := startAnswering(t, p)
	up := pluginsdktest.Upstream{Status: 200, Chunks: cuts(sseAnswer)["whole"]}

	p.answer = func(context.Context, *pluginv1.ExecuteRequest, *pluginsdk.UpstreamResponse, pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
		return nil, status.Error(codes.DataLoss, "cannot decode")
	}
	if e := h.ExecuteStream(context.Background(), streamRequest(true), up); status.Code(e.Err) != codes.DataLoss || e.Committed || e.Failed != nil || e.Done != nil {
		t.Fatalf("before the commit point: %v %v %v", e.Err, e.Failed, e.Done)
	}
	p.answer = func(_ context.Context, _ *pluginv1.ExecuteRequest, _ *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
		if _, err := w.Write([]byte(sseStart)); err != nil {
			return nil, err
		}
		// A classification after the commit point is no verdict any more.
		return nil, pluginsdk.Classified(&pluginv1.ClassifyErrorResponse{Reason: "too late"})
	}
	if e := h.ExecuteStream(context.Background(), streamRequest(true), up); e.Err == nil || !e.Committed || string(e.Body) != sseStart || e.Failed != nil || e.Done != nil {
		t.Fatalf("after the commit point: %v %v %v", e.Err, e.Failed, e.Done)
	}
	p.answer = func(context.Context, *pluginv1.ExecuteRequest, *pluginsdk.UpstreamResponse, pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
		return &pluginsdk.AnswerDone{}, nil
	}
	if e := h.ExecuteStream(context.Background(), streamRequest(true), up); status.Code(e.Err) != codes.Internal || e.Done != nil {
		t.Fatalf("no answer: %v %v", e.Err, e.Done)
	}
}

// An exchange that broke before any answer never reaches Answer: the
// attempt fails with the host's default classification. One that breaks
// later ends the body with a TransportError.
func TestAnswerTransportErrors(t *testing.T) {
	p := &answering{}
	h := startAnswering(t, p)
	called := false
	p.answer = func(_ context.Context, _ *pluginv1.ExecuteRequest, up *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
		called = true
		_, err := io.Copy(w, up.Body)
		var broken *pluginsdk.TransportError
		if !errors.As(err, &broken) || broken.Reason != "connection reset" {
			return nil, errors.New("the body did not end with the transport error")
		}
		_, err = w.Write([]byte(sseError))
		return nil, err
	}
	e := h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{TransportError: "dial tcp: timeout"})
	if e.Err != nil || called || e.Failed == nil || e.Failed.GetClassification() != nil || e.Committed {
		t.Fatalf("no answer arrived: %v called=%v failed=%v", e.Err, called, e.Failed)
	}
	e = h.ExecuteStream(context.Background(), streamRequest(true),
		pluginsdktest.Upstream{Status: 200, Chunks: cuts(sseStart + sseText)["random"], TransportError: "connection reset"})
	if e.Err != nil || string(e.Body) != sseStart+sseText+sseError || e.Done == nil {
		t.Fatalf("broken in the answer: %v\n%s", e.Err, e.Body)
	}
}

// The host giving the attempt up ends the call's context, so Answer
// returns at once; while it only stopped writing to a client that left,
// Answer reads the upstream to its end as if nothing happened.
func TestAnswerCancel(t *testing.T) {
	p := &answering{}
	h := startAnswering(t, p)
	chunks := cuts(sseAnswer)["random"]

	returned := make(chan error, 1)
	p.answer = func(ctx context.Context, _ *pluginv1.ExecuteRequest, up *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
		_, err := io.Copy(w, up.Body)
		if err == nil {
			<-ctx.Done() // the answer is not at its end: wait for the host
			err = ctx.Err()
		}
		returned <- err
		return nil, err
	}
	e := h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{Status: 200, Chunks: chunks,
		Cancel: &pluginv1.ExecCancel{Reason: pluginv1.ExecCancel_REASON_HOST_ABORT}, CancelAt: 2})
	select {
	case err := <-returned:
		if err == nil {
			t.Fatal("Answer ended without an error after the host gave up")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Answer did not return after the host gave up")
	}
	if e.Done != nil {
		t.Fatalf("a cancelled call was done: %v", e.Done)
	}

	p.answer = held
	e = h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{Status: 200, Chunks: chunks,
		Cancel: &pluginv1.ExecCancel{Reason: pluginv1.ExecCancel_REASON_CLIENT_GONE, KeepReading: true}, CancelAt: 2})
	if e.Err != nil || string(e.Body) != sseAnswer || e.Done == nil {
		t.Fatalf("keep reading: %v done=%v\n%s", e.Err, e.Done, e.Body)
	}
}

// What an Answer may not do names itself: a second commit, a head that is
// no success, a relay. Fetch stays available.
func TestAnswerRules(t *testing.T) {
	p := &answering{}
	h := startAnswering(t, p)
	h.Host.ExecuteHTTPFunc = func(context.Context, *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte("token")}, nil
	}
	var codesSeen []codes.Code
	p.answer = func(ctx context.Context, in *pluginv1.ExecuteRequest, _ *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
		fetched, err := pluginsdk.Fetch(ctx, &pluginv1.ExecutionHTTPRequest{Method: "GET", Url: "https://up.example.com/token"})
		if err != nil || string(fetched.GetBody()) != "token" {
			return nil, errors.New("Fetch does not work in Answer")
		}
		request, _ := upstreamOf(in)
		codesSeen = append(codesSeen, status.Code(pluginsdk.Relay(ctx, request)),
			status.Code(w.Commit(pluginsdk.AnswerHead{Status: 500})))
		if w.Committed() {
			return nil, errors.New("a refused head committed the answer")
		}
		if err := w.Commit(pluginsdk.AnswerHead{}); err != nil {
			return nil, err
		}
		codesSeen = append(codesSeen, status.Code(w.Commit(pluginsdk.AnswerHead{})))
		return nil, nil
	}
	e := h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{Status: 200})
	want := []codes.Code{codes.FailedPrecondition, codes.InvalidArgument, codes.FailedPrecondition}
	if e.Err != nil || !slices.Equal(codesSeen, want) || e.Head.GetContentType() != "text/event-stream" || len(e.Fetches()) != 1 || len(e.Relays()) != 0 {
		t.Fatalf("rules: %v codes %v head %v", e.Err, codesSeen, e.Head)
	}

	// A request the host would refuse is not sent.
	p.build = func(context.Context, *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
		return &pluginv1.UpstreamRequest{Url: "not a url"}, nil
	}
	if e := h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{Status: 200}); status.Code(e.Err) != codes.InvalidArgument || e.Request != nil {
		t.Fatalf("invalid upstream request: %v %v", e.Err, e.Request)
	}
}

// A platform that does not answer has no ExecuteStream and does not report
// the capability.
func TestAnswerNeedsAnAnswerer(t *testing.T) {
	if slices.Contains(pluginsdk.Capabilities(minimalPlatform{}), manifest.CapPlatformAnswer) ||
		!slices.Contains(pluginsdk.Capabilities(&answering{}), manifest.CapPlatformAnswer) {
		t.Fatal("platform.answer.v1 is reported by whether the platform is an Answerer")
	}
	h := pluginsdktest.Start(t, minimalPlatform{}, pluginsdktest.Options{Manifest: []byte(platformManifest)})
	if e := h.ExecuteStream(context.Background(), streamRequest(true), pluginsdktest.Upstream{Status: 200}); status.Code(e.Err) != codes.Unimplemented {
		t.Fatalf("ExecuteStream of a platform without Answerer: %v", e.Err)
	}
}
