package gateway

import (
	"bufio"
	"bytes"
	"context"
	"hash"
	"io"
	"net/http"
)

// The reply pipeline (ARCHITECTURE 6.6).
//
// An attempt's reply enters the core in one shape, an answer: the bytes of
// the protocol the account type declares (Q), whether the upstream sent
// them (answerPassthrough) or the account type's plugin wrote them
// (answerPlugin). From there every reply goes the same way, whoever
// produced it:
//
//  1. shape: an event stream or one JSON body, as the endpoint promises
//     (sniffEventStream, checkResponseShape);
//  2. usage: read from the answer with Q's rules, before anything converts
//     it (usageAcc, observeStreamEvent) - what is billed never depends on a
//     converter;
//  3. collecting: a Q that only streams answers a client that asked for
//     JSON with the reply its stream adds up to (streamonly.go);
//  4. conversion: on a converting route the Reader of Q gives IR events and
//     the Writer of the client's protocol P writes them (transcode.go); a
//     transition converter converts bytes to bytes;
//  5. the head: on a converting route nothing reaches the client before the
//     first content event, so a reply that failed before it can still move
//     to another account (convert_head.go);
//  6. the client: P's bytes in the framing the client asked for, the
//     disconnect policy (forward.go, disconnect.go).
//
// Stages 3 and 5 run before forward, while the attempt can still fail
// over; forward runs the rest and is final.

// answerSource says who produced an answer; it changes nothing in the
// pipeline and is kept for logs and audits.
type answerSource uint8

const (
	// answerPassthrough: the upstream's answer, as the core received it.
	answerPassthrough answerSource = iota
	// answerPlugin: written by the account type's plugin.
	answerPlugin
)

func (s answerSource) String() string {
	if s == answerPlugin {
		return "plugin"
	}
	return "passthrough"
}

// answer is the reply of one attempt in the account type's protocol.
type answer struct {
	Status int
	// Header holds the answer's Content-Type and the headers the core
	// relays or reads (provider headers, quota headers).
	Header http.Header
	// Body is an event stream or one JSON body.
	Body   io.ReadCloser
	Source answerSource
	// Extra are the response headers the plugin set on an answer it wrote,
	// of those its manifest lists (answerHeaders); nil otherwise.
	Extra http.Header
	// ctx is the context of the exchange that produces the answer: its
	// cause says why a read of Body failed.
	ctx context.Context
	// reshaped: the gateway turned the answer into the other form
	// (setJSON, setSSE): the upstream answered in the form sse() is not.
	reshaped bool
}

// upstreamSSE reports whether the upstream answered with an event stream,
// whatever form the gateway reshaped the answer into since.
func (a *answer) upstreamSSE() bool { return a.sse() != a.reshaped }

// meter counts the bytes read through it and, with sum, digests them.
type meter struct {
	io.ReadCloser
	n   int64
	sum hash.Hash
}

func (m *meter) Read(p []byte) (int, error) {
	n, err := m.ReadCloser.Read(p)
	m.n += int64(n)
	if m.sum != nil {
		m.sum.Write(p[:n])
	}
	return n, err
}

// passthroughAnswer is the answer an upstream sent.
func passthroughAnswer(resp *http.Response) *answer {
	ctx := context.Background()
	if resp.Request != nil {
		ctx = resp.Request.Context()
	}
	return &answer{Status: resp.StatusCode, Header: resp.Header, Body: resp.Body, ctx: ctx}
}

func (a *answer) sse() bool { return isSSE(a.Header.Get("Content-Type")) }

// cause is why the exchange producing the answer was canceled, nil when it
// was not.
func (a *answer) cause() error { return context.Cause(a.ctx) }

// unread puts head, bytes read off the body, back in front of it.
func (a *answer) unread(head io.Reader) {
	a.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(head, a.Body), a.Body}
}

// setJSON makes body the answer: the JSON reply a stream was collected
// into.
func (a *answer) setJSON(body []byte) {
	a.reshaped = !a.reshaped
	a.Header = jsonHeader(a.Header)
	a.Body = struct {
		io.Reader
		io.Closer
	}{bytes.NewReader(body), a.Body}
}

// setSSE makes stream, an event stream, the answer's body.
func (a *answer) setSSE(stream []byte) {
	a.reshaped = !a.reshaped
	a.Header = a.Header.Clone()
	a.Header.Set("Content-Type", "text/event-stream")
	a.Header.Del("Content-Length")
	a.Body = struct {
		io.Reader
		io.Closer
	}{bytes.NewReader(stream), a.Body}
}

// sniffEventStream relabels the answer to a streaming request as
// text/event-stream when the upstream sent an event stream under another
// Content-Type (Sign in with ChatGPT's Responses API streams with
// application/json). Without it the stream would take the JSON path: held
// back from the client until it ends, and no usage read from it. The bytes
// looked at stay in the body; it only waits for bytes the stream sends anyway.
func (a *answer) sniffEventStream() {
	if a.sse() {
		return
	}
	br := bufio.NewReader(a.Body)
	a.Body = struct {
		io.Reader
		io.Closer
	}{br, a.Body}
	for n := 1; n <= maxSSESniff; n++ {
		b, err := br.Peek(n)
		switch sseVerdict(b) {
		case sseYes:
			a.Header.Set("Content-Type", "text/event-stream")
			return
		case sseNo:
			return
		}
		if err != nil {
			return
		}
	}
}
