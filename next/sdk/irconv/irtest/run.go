package irtest

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
)

// InboundCases are what RunInbound checks an inbound side with.
type InboundCases struct {
	// Protocol is the protocol the side is called as.
	Protocol string
	// EndpointID is the client endpoint requests come to and replies are
	// written for (one of a protocol's several, gemini.generate's stream
	// endpoint).
	EndpointID string
	// PathParams and Headers are those of the client endpoint, for every
	// request (the model of a protocol that names it in the path).
	PathParams, Headers map[string]string
	// Requests are client requests in the protocol; each must parse.
	Requests []Sample
	// Invalid are client requests the side must reject (*irconv.Reject).
	Invalid []Sample
	// Replies are the replies to write; nil writes Replies().
	Replies []Reply
	// NoStream and NoBody leave out a form the protocol does not have: the
	// event stream, the reply that is one body.
	NoStream, NoBody bool
	// Peer is the outbound side of the same protocol, when there is one: it
	// reads back what the side wrote and builds again what it parsed, which
	// is how the kit sees a loss that was not reported.
	Peer irconv.Outbound
	// Golden is the directory of the golden files; empty keeps none.
	Golden string
}

// OutboundCases are what RunOutbound checks an outbound side with.
type OutboundCases struct {
	// Protocol is the protocol the side is called as.
	Protocol string
	// EndpointID is the upstream endpoint requests are built for.
	EndpointID string
	// Requests are the requests to build; nil builds Requests().
	Requests []Request
	// Replies are upstream replies in the protocol.
	Replies []Upstream
	// Peer is the inbound side of the same protocol, when there is one: it
	// parses what the side built and writes again what it read.
	Peer irconv.Inbound
	// PathParams are the client endpoint's, for Peer.
	PathParams map[string]string
	// Golden is the directory of the golden files; empty keeps none.
	Golden string
}

// Upstream is an upstream reply in the protocol under test.
type Upstream struct {
	Name string
	// Stream: an event stream, else one body.
	Stream bool
	// Status is the upstream's HTTP status, 200 when 0.
	Status int
	Body   []byte
}

// RunInbound checks an inbound side: see the package documentation for the
// rules. Each is a subtest of t.
func RunInbound(t *testing.T, in irconv.Inbound, c InboundCases) {
	t.Helper()
	k := kit{protocol: c.Protocol, endpoint: c.EndpointID, pathParams: c.PathParams, headers: c.Headers, golden: c.Golden, in: in, out: c.Peer}
	for _, s := range c.Requests {
		t.Run("parse/"+s.Name, func(t *testing.T) { k.parse(t, s) })
	}
	for _, s := range c.Invalid {
		t.Run("reject/"+s.Name, func(t *testing.T) {
			var reject *irconv.Reject
			if _, _, err := in.Parse(k.ctx(), s.Body); !errors.As(err, &reject) {
				t.Errorf("an invalid request must fail with *irconv.Reject, got %v", err)
			}
		})
	}
	replies := c.Replies
	if replies == nil {
		replies = Replies()
	}
	for _, r := range replies {
		for _, form := range forms(c.NoStream, c.NoBody) {
			t.Run("write/"+r.Name+"/"+form.name, func(t *testing.T) { k.write(t, r, form.stream) })
		}
	}
}

// RunOutbound checks an outbound side: see the package documentation for
// the rules. Each is a subtest of t.
func RunOutbound(t *testing.T, out irconv.Outbound, c OutboundCases) {
	t.Helper()
	k := kit{protocol: c.Protocol, endpoint: c.EndpointID, pathParams: c.PathParams, golden: c.Golden, in: c.Peer, out: out}
	requests := c.Requests
	if requests == nil {
		requests = Requests()
	}
	for _, r := range requests {
		t.Run("build/"+r.Name, func(t *testing.T) { k.build(t, r) })
	}
	for _, u := range c.Replies {
		t.Run("read/"+u.Name, func(t *testing.T) { k.read(t, u) })
	}
}

type form struct {
	name   string
	stream bool
}

func forms(noStream, noBody bool) (out []form) {
	if !noStream {
		out = append(out, form{"stream", true})
	}
	if !noBody {
		out = append(out, form{"body", false})
	}
	return out
}

// kit is the two sides of one protocol under test; the side that is not
// under test is the peer, nil when the caller has none.
type kit struct {
	protocol, endpoint  string
	pathParams, headers map[string]string
	golden              string
	in                  irconv.Inbound
	out                 irconv.Outbound
}

func (k kit) ctx() *irconv.Context {
	return &irconv.Context{Context: context.Background(), Protocol: k.protocol, EndpointID: k.endpoint,
		RequestID: "irtest", PathParams: k.pathParams, Headers: k.headers}
}

// parse checks one client request: it parses, the same twice, and with a
// peer it is built again and still asks the same.
func (k kit) parse(t testing.TB, s Sample) {
	req, losses, err := k.in.Parse(k.ctx(), s.Body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if again, _, err := k.in.Parse(k.ctx(), s.Body); err != nil || !proto.Equal(req, again) {
		t.Errorf("the same request parsed twice differs (%v)", err)
	}
	if len(req.GetMessages()) == 0 {
		t.Errorf("the parsed request has no message")
	}
	checkLosses(t, "parse", losses, false)
	golden(t, k.golden, s.Name+".ir.json", messagesJSON(t, req))
	if k.out == nil {
		return
	}
	built, err := k.out.Build(k.ctx(), req, irconv.BuildOptions{})
	if err != nil {
		t.Fatalf("the peer builds the parsed request: %v", err)
	}
	golden(t, k.golden, s.Name+".rebuilt.json", indented(built.Body))
	back, _, err := k.in.Parse(k.ctx(), built.Body)
	if err != nil {
		t.Fatalf("the request built again does not parse: %v", err)
	}
	k.sameRequest(t, req, back, len(losses)+len(built.Losses))
}

// build checks one request in the IR: it builds, the same twice, leaving
// the request as it was, and with a peer it parses back asking the same.
func (k kit) build(t testing.TB, r Request) {
	req := proto.Clone(r.Request).(*irv1.Request)
	built, err := k.out.Build(k.ctx(), req, irconv.BuildOptions{})
	var reject *irconv.Reject
	switch {
	case errors.As(err, &reject) && r.Name != "text":
		t.Skipf("the protocol cannot express the request: %v", err)
	case err != nil:
		t.Fatalf("build: %v", err)
	}
	if !proto.Equal(req, r.Request) {
		t.Errorf("the build changed the request it was given")
	}
	if len(built.Body) == 0 {
		t.Fatalf("the build gave an empty body")
	}
	if again, err := k.out.Build(k.ctx(), req, irconv.BuildOptions{}); err != nil || string(again.Body) != string(built.Body) {
		t.Errorf("the same request built twice differs (%v):\n%s\n%s", err, built.Body, bodyOf(again))
	}
	checkLosses(t, "build", built.Losses, false)
	golden(t, k.golden, r.Name+".request.json", indented(built.Body))
	if k.in == nil {
		return
	}
	back, parseLosses, err := k.in.Parse(k.ctx(), built.Body)
	if err != nil {
		t.Fatalf("the peer parses the built request: %v\n%s", err, built.Body)
	}
	k.sameRequest(t, r.Request, back, len(built.Losses)+len(parseLosses))
}

func bodyOf(b *irconv.Built) []byte {
	if b == nil {
		return nil
	}
	return b.Body
}

func (k kit) sameRequest(t testing.TB, want, got *irv1.Request, losses int) {
	t.Helper()
	if w, g := RequestDigest(want), RequestDigest(got); w != g && losses == 0 {
		t.Errorf("the request does not come back as it went and no loss was reported\n--- went\n%s\n--- came back\n%s", w, g)
	}
}

// written is one reply as a writer wrote it.
type written struct {
	head   irconv.WriteHead
	body   []byte
	losses []*irv1.Loss
	err    error
}

// writeReply writes the batches with a new writer of the inbound side.
func (k kit) writeReply(t testing.TB, stream bool, batches [][]*irv1.Event) written {
	t.Helper()
	w, err := k.in.NewWriter(k.ctx(), irconv.WriteOpen{Stream: stream, ClientModel: "client-model"})
	if err != nil {
		t.Fatalf("new writer: %v", err)
	}
	var out written
	for _, batch := range batches {
		b, err := w.Write(batch)
		out.body = append(out.body, b...)
		if err != nil {
			out.err = err
			break
		}
	}
	b, err := w.Close()
	out.body = append(out.body, b...)
	if out.err == nil {
		out.err = err
	}
	out.head = w.Head()
	if lr, ok := w.(irconv.LossReporter); ok {
		out.losses = lr.Losses()
	}
	return out
}

// readReply reads body with the outbound side, cut every way, and returns
// the events with the losses of the reader.
func (k kit) readReply(stream bool, status int, body []byte) (events []*irv1.Event, losses []*irv1.Loss, err error) {
	var last irconv.Reader
	events, err = ReadCuts(func() (irconv.Reader, error) {
		r, err := k.out.NewReader(k.ctx(), irconv.ReadOpen{Stream: stream, Status: status})
		last = r
		return r, err
	}, body)
	if lr, ok := last.(irconv.LossReporter); ok {
		losses = lr.Losses()
	}
	return events, losses, err
}

func singly(events []*irv1.Event) [][]*irv1.Event {
	out := make([][]*irv1.Event, len(events))
	for i, ev := range events {
		out[i] = []*irv1.Event{ev}
	}
	return out
}

func formName(stream bool) string {
	if stream {
		return "stream"
	}
	return "body"
}

// write checks one reply in the IR in one form: the writer carries it, an
// upstream error included, the same however the events are batched, and
// with a peer it reads back saying the same.
func (k kit) write(t testing.TB, r Reply, stream bool) {
	got := k.writeReply(t, stream, [][]*irv1.Event{r.clone()})
	checkLosses(t, "write", got.losses, true)
	failure := r.failure()
	var ue *irconv.UpstreamError
	switch {
	case failure != nil && !stream && got.head.Status < 400:
		// One body cannot carry an upstream error under a 2xx head: the
		// writer hands it back for the caller to render.
		if !errors.As(got.err, &ue) {
			t.Fatalf("an upstream error in a reply that is one body must come back as *irconv.UpstreamError (or under a head of its status), got %v and %q", got.err, got.body)
		}
		return
	case got.err != nil:
		t.Fatalf("write: %v", got.err)
	case len(got.body) == 0:
		t.Fatalf("the writer wrote nothing")
	case got.head.ContentType == "" || got.head.Status < 200 || failure == nil && got.head.Status > 299:
		t.Errorf("head %+v: a reply has a content type and, unless it is an error, a 2xx status", got.head)
	}
	if again := k.writeReply(t, stream, [][]*irv1.Event{r.clone()}); string(again.body) != string(got.body) {
		t.Errorf("the same reply written twice differs:\n%s\n%s", got.body, again.body)
	}
	golden(t, k.golden, r.Name+"."+formName(stream)+".txt", got.body)
	if k.out == nil {
		return
	}
	back, readLosses, err := k.readReply(stream, got.head.Status, got.body)
	if message, failed := upstreamError(back, err); failure != nil {
		if !failed || message != failure.GetMessage() {
			t.Errorf("the upstream error %q does not read back from what was written (%v, %v):\n%s", failure.GetMessage(), back, err, got.body)
		}
		return
	}
	if err != nil {
		t.Fatalf("the peer reads what was written: %v\n%s", err, got.body)
	}
	lost := len(got.losses) + len(readLosses)
	if w, g := Digest(r.Events), Digest(back); w != g && lost == 0 {
		t.Errorf("the reply does not read back as it was written and no loss was reported\n--- written\n%s\n--- read back\n%s\n--- bytes\n%s", w, g, got.body)
	}
	one := k.writeReply(t, stream, singly(r.clone()))
	if one.err != nil {
		t.Fatalf("write event by event: %v", one.err)
	}
	backOne, _, err := k.readReply(stream, one.head.Status, one.body)
	if err != nil || Digest(backOne) != Digest(back) {
		t.Errorf("written event by event the reply reads back differently (%v)\n--- in one batch\n%s\n--- event by event\n%s", err, Digest(back), Digest(backOne))
	}
}

// read checks one upstream reply: it reads the same however it is cut,
// into events that keep the invariants, and with a peer it is written
// again and still says the same.
func (k kit) read(t testing.TB, u Upstream) {
	status := u.Status
	if status == 0 {
		status = 200
	}
	events, losses, err := k.readReply(u.Stream, status, u.Body)
	checkLosses(t, "read", losses, true)
	var ue *irconv.UpstreamError
	if errors.As(err, &ue) {
		golden(t, k.golden, u.Name+".events.json", []byte("upstream error: "+ue.Message+"\n"))
		return
	}
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	golden(t, k.golden, u.Name+".events.json", messagesJSON(t, events...))
	if k.in == nil || events[len(events)-1].GetError() != nil && !u.Stream {
		return
	}
	got := k.writeReply(t, u.Stream, [][]*irv1.Event{events})
	if got.err != nil {
		t.Fatalf("the peer writes what was read: %v", got.err)
	}
	golden(t, k.golden, u.Name+".rewritten.txt", got.body)
	back, readLosses, err := k.readReply(u.Stream, got.head.Status, got.body)
	if err != nil {
		t.Fatalf("the reply written again does not read: %v\n%s", err, got.body)
	}
	lost := len(losses) + len(got.losses) + len(readLosses)
	if w, g := Digest(events), Digest(back); w != g && lost == 0 {
		t.Errorf("the reply does not come back as it was read and no loss was reported\n--- read\n%s\n--- came back\n%s", w, g)
	}
}
