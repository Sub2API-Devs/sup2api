package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// brokenConverter is a plugin's ConverterService whose outbound side reads a reply
// into events that skip a seq.
type brokenConverter struct {
	core.ConverterPlugin
}

func (b *brokenConverter) BuildRequest(context.Context, *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	return &pluginv1.BuildRequestOut{Body: []byte(`{"q_model":"m"}`)}, nil
}

func (b *brokenConverter) ReadResponse(context.Context) (core.ConverterReadStream, error) {
	return &gapStream{}, nil
}

// gapStream answers the reply's end with an event numbered 2.
type gapStream struct{ ended bool }

func (s *gapStream) Send(in *pluginv1.ReadResponseIn) error {
	s.ended = s.ended || in.GetEnd() != nil
	return nil
}
func (s *gapStream) CloseSend() error { return nil }
func (s *gapStream) Recv() (*pluginv1.ReadResponseOut, error) {
	if !s.ended {
		return &pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Ack{Ack: &pluginv1.ConvertAck{}}}, nil
	}
	if s.ended {
		s.ended = false
		return &pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Events{Events: &irv1.EventBatch{Events: []*irv1.Event{
			{Seq: 2, Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: irv1.Finish_REASON_STOP}}}}}}}, nil
	}
	return nil, io.EOF
}

// remoteEnv is convEnv with the q.chat protocol read and built by a
// plugin's converter, and two accounts of the type serving it.
func remoteEnv(t *testing.T, client core.ConverterPlugin) (*env, *qUpstream, *convert.Health) {
	q := newQUpstream(t)
	qp := &fakePlatform{urlFor: func(*pluginv1.Account) string { return q.srv.URL + "/q" }}
	health := &convert.Health{}
	e := newEnv(t, func(e *env) {
		remote := convert.Remote(convert.RemoteConfig{Client: client, Plugin: "qplug", Version: "1.0.0", IRVersion: "1.0", Health: health,
			CallTimeout: func(ctx context.Context) time.Duration { return e.gw.ConverterCallTimeout(ctx) },
			Converter:   manifest.Converter{Protocol: "q.chat", Outbound: true}})
		reg, _, err := convert.Bind(convert.Selection{
			Units: []convert.Unit{builtinSides(t, "anthropic.messages", ""), remote},
			Owner: func(protocol string) (string, bool) {
				if protocol == "q.chat" {
					return "qplug", true
				}
				return convert.ProviderCore, true
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		e.conv = reg
		info := e.addAccountType("qplug", "q_key", qp, manifest.AccountPlatform{Platform: "q", Answer: manifest.AnswerPassthrough})
		e.gen.addPlatform(info, manifest.Platform{ID: "q", Usage: *qUsage, Endpoints: []manifest.Endpoint{{
			ID: "chat", Method: "POST", Path: "/q/chat", Protocol: "q.chat", Kind: "proxy", Response: sseOrJSON,
			Auth: manifest.EndpointAuth{Headers: []string{"x-api-key"}}, Request: manifest.EndpointRequest{ModelPath: "q_model"},
			ErrorFormat: "plain", Billing: "usage", BillingTypes: []string{"per_request", "per_token", "expression"}}}})
		for id := int64(6); id <= 7; id++ {
			e.accounts.addTyped(testGroup, id, 100, "q", "qplug", "q_key")
			e.accounts.serveOn(id, "anthropic.messages")
		}
	})
	return e, q, health
}

// A plugin converter that breaks the invariants of a reply fails the
// request with 502 and nothing else: the upstream answered and was paid,
// so no other account is tried, and the failure counts against the
// converter (design #25 §C.4).
func TestRemoteConverterFailureIsFinal(t *testing.T) {
	e, q, health := remoteEnv(t, &brokenConverter{})
	r := e.messages(body(testModel, false))
	if r.status != 502 || r.json().Get("error.type").String() == "" {
		t.Fatalf("answer %d %s", r.status, r.body)
	}
	if n := len(q.bodies); n != 1 {
		t.Fatalf("the upstream was called %d times: a converter failure must not try another account", n)
	}
	got := health.Stats(convert.Provider{Protocol: "q.chat", Side: convert.SideOutbound, Plugin: "qplug", Version: "1.0.0"})
	if got.Failures != 1 {
		t.Fatalf("health %+v", got)
	}
}

// A plugin converter that fails on the request is not the request's fault:
// when no account could take it the answer is 502, not the 400 of a
// request the conversion cannot express.
func TestRemoteConverterRequestFailure(t *testing.T) {
	count := 0
	broken := &convert.ConverterError{Provider: convert.Provider{Protocol: "q.chat", Side: convert.SideOutbound, Plugin: "qplug"},
		Step: "build", Err: errors.New("the plugin crashed")}
	c, route := policyCall("a"), &typeRoute{conv: failedPrepared{calls: &count, err: broken}, upstream: "q.chat"}
	c.routes = map[core.AccountTypeKey]*typeRoute{{}: route}
	if c.usable(context.Background(), &core.AccountRef{}) {
		t.Fatal("a route whose converter failed is usable")
	}
	if e := c.unsupportedConversion(); e == nil || e.Status != 502 || e.Code != "converter_failed" || e.RecordType != errTypeInternal {
		t.Fatalf("refusal %+v", e)
	}
}

// Through the whole dispatch: when every account of the group converts
// through a plugin's converter and it fails on the request, crashed or out
// of converter_call_timeout_ms, the client gets 502 converter_failed in its
// own format, not the "no available account" of account problems (an
// Anthropic client's 529 overloaded, which it would retry in vain; t255).
func TestRemoteConverterRequestFailureAnswer(t *testing.T) {
	for name, tc := range map[string]*tardyConverter{"crashed": {build: -1}, "out of time": {build: 1500 * time.Millisecond}} {
		t.Run(name, func(t *testing.T) {
			tc.watchedConverter = &watchedConverter{gone: make(chan struct{})}
			close(tc.watchedConverter.gone)
			e, q, _ := remoteEnv(t, tc)
			e.accounts.mu.Lock()
			e.accounts.groups[testGroup] = []int64{6, 7} // only the converting accounts
			e.accounts.mu.Unlock()
			gw := noQueueSettings()
			gw.ConverterCallTimeoutMs = 1000
			e.setSettings(gw, StickySettings{})
			r := e.messages(body(testModel, false))
			require.Equal(t, 502, r.status, string(r.body))
			require.Equal(t, "converter_failed", r.json().Get("error.code").String(), string(r.body))
			require.Empty(t, q.bodies, "no upstream was called")
		})
	}
}

// watchedConverter is a plugin's ConverterService whose outbound side reads
// any reply as one text block, and remembers the context and the frames of
// every stream it was opened.
type watchedConverter struct {
	core.ConverterPlugin
	mu      sync.Mutex
	streams []*watchedStream
	// gone is waited for before the second data frame of a reply's own
	// stream (the one after the probe of the held answer) is answered.
	gone chan struct{}
}

func (c *watchedConverter) BuildRequest(context.Context, *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	return &pluginv1.BuildRequestOut{Body: []byte(`{"q_model":"m","q_stream":true}`)}, nil
}

func (c *watchedConverter) ReadResponse(ctx context.Context) (core.ConverterReadStream, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := &watchedStream{ctx: ctx}
	if len(c.streams) > 0 {
		s.wait = c.gone
	}
	c.streams = append(c.streams, s)
	return s, nil
}

func (c *watchedConverter) stream(i int) *watchedStream {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i >= len(c.streams) {
		return nil
	}
	return c.streams[i]
}

type watchedStream struct {
	ctx  context.Context
	wait chan struct{}
	seq  uint64
	data int
	out  []*pluginv1.ReadResponseOut
	// endedLive: the reply's end came while the stream's context was live.
	endedLive atomic.Bool
}

func (s *watchedStream) events(kinds ...*irv1.Event) *pluginv1.ReadResponseOut {
	for _, ev := range kinds {
		s.seq++
		ev.Seq = s.seq
	}
	return &pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Events{Events: &irv1.EventBatch{Events: kinds}}}
}

func (s *watchedStream) Send(in *pluginv1.ReadResponseIn) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	switch {
	case in.GetData() != nil:
		if s.data++; s.data == 1 {
			s.out = append(s.out, s.events(&irv1.Event{Kind: &irv1.Event_Start{Start: &irv1.Start{Id: "r", Model: "q-up"}}},
				&irv1.Event{Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Type: irv1.BlockStart_TYPE_TEXT}}},
				&irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Content: &irv1.Delta_Text{Text: "hello"}}}}))
		}
		if s.data == 2 && s.wait != nil {
			<-s.wait
		}
		s.out = append(s.out, &pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Ack{Ack: &pluginv1.ConvertAck{}}})
	case in.GetEnd() != nil:
		s.endedLive.Store(s.ctx.Err() == nil)
		s.out = append(s.out, s.events(&irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{}}},
			&irv1.Event{Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: irv1.Finish_REASON_STOP}}}),
			&pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Done{Done: &pluginv1.ConvertDone{}}})
	}
	return nil
}

func (s *watchedStream) CloseSend() error { return nil }

func (s *watchedStream) Recv() (*pluginv1.ReadResponseOut, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if len(s.out) == 0 {
		return nil, io.EOF
	}
	next := s.out[0]
	s.out = s.out[1:]
	return next, nil
}

// A reply a plugin's converter reads is converted under the context of the
// upstream exchange (convert.Replier): a client that leaves while the
// answer is read to its end for billing ("continue", CONTRACTS §25.8) does
// not end the converter's stream, the reply is read to its end and nothing
// counts against the converter. The stream of the probe that held the
// answer for content is released when the hold ends, the reply's own when
// the attempt does.
func TestRemoteConverterOutlivesTheClient(t *testing.T) {
	conv := &watchedConverter{gone: make(chan struct{})}
	e, _, health := remoteEnv(t, conv)
	e.balance.disconnect = core.DisconnectContinue

	_, hangUp := openStream(t, e, "/v1/messages", body(testModel, true), nil, `"type":"content_block_delta"`)
	probe, reply := conv.stream(0), conv.stream(1)
	if probe == nil || reply == nil {
		t.Fatal("the held answer and the reply each open a stream")
	}
	if probe.ctx.Err() == nil {
		t.Fatal("the probe's stream is still held after the hold ended")
	}
	hangUp()
	// The gateway has noticed the client is gone before the reply goes on.
	e.clientGone()
	close(conv.gone)

	rec := e.record()
	if rec.ErrorType != errTypeClientCanceled || !rec.Billable || rec.UsageExtract == core.UsageExtractPrecharge {
		t.Fatalf("record of an answer read on: type %q billable %v extract %q (%s)", rec.ErrorType, rec.Billable, rec.UsageExtract, rec.ErrorMessage)
	}
	if cv := rec.Conversion; cv == nil || cv.Inbound == nil || cv.Outbound == nil ||
		*cv.Inbound != (core.ConverterProvider{Provider: convert.ProviderCore}) ||
		*cv.Outbound != (core.ConverterProvider{Provider: "qplug", Version: "1.0.0"}) {
		t.Fatalf("the record names who converted: %+v", cv)
	}
	if !reply.endedLive.Load() {
		t.Fatal("the converter's stream ended with the client instead of with the reply")
	}
	got := health.Stats(convert.Provider{Protocol: "q.chat", Side: convert.SideOutbound, Plugin: "qplug", Version: "1.0.0"})
	if got.Failures != 0 || got.Calls == 0 {
		t.Fatalf("health %+v", got)
	}
	select {
	case <-reply.ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the reply's stream was not released when the attempt ended")
	}
}

// tardyConverter is watchedConverter that takes its time: build over a
// request, read over the first frame of a reply's stream. Like a call of a plugin, a
// wait ends with its context. One whose time is below zero fails there
// instead.
type tardyConverter struct {
	*watchedConverter
	build, read time.Duration
}

func tardy(ctx context.Context, d time.Duration) error {
	if d < 0 {
		return errors.New("the plugin crashed")
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *tardyConverter) BuildRequest(ctx context.Context, in *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	if err := tardy(ctx, c.build); err != nil {
		return nil, err
	}
	return c.watchedConverter.BuildRequest(ctx, in)
}

func (c *tardyConverter) ReadResponse(ctx context.Context) (core.ConverterReadStream, error) {
	s, err := c.watchedConverter.ReadResponse(ctx)
	return &tardyStream{ConverterReadStream: s, ctx: ctx, wait: c.read}, err
}

type tardyStream struct {
	core.ConverterReadStream
	ctx  context.Context
	wait time.Duration
}

func (s *tardyStream) Recv() (*pluginv1.ReadResponseOut, error) {
	if err := tardy(s.ctx, s.wait); err != nil {
		return nil, err
	}
	s.wait = 0
	return s.ConverterReadStream.Recv()
}

// converter_call_timeout_ms (CONTRACTS §150.2): a plugin's converter that
// takes longer than the administrators give it over a request, or over a
// frame of a reply, failed as one that answers wrongly did: the client is
// told the same and the failure counts against the converter. 0 is no
// limit, and a change of the setting holds at once.
func TestConverterCallTimeout(t *testing.T) {
	const late = 1500 * time.Millisecond
	outbound := convert.Provider{Protocol: "q.chat", Side: convert.SideOutbound, Plugin: "qplug", Version: "1.0.0"}
	limit := func(e *env, ms int) {
		gw := noQueueSettings()
		gw.ConverterCallTimeoutMs = ms
		e.setSettings(gw, StickySettings{})
	}
	answer := func(r result) string {
		return fmt.Sprintf("%d %s", r.status, r.body)
	}
	working := func() *watchedConverter {
		c := &watchedConverter{gone: make(chan struct{})}
		close(c.gone)
		return c
	}

	// What the client is told when a converter fails on the request (the
	// accounts it converts for cannot take the request: the others do), and
	// on the reply.
	e, _, _ := remoteEnv(t, &tardyConverter{watchedConverter: working(), build: -1})
	refused := e.messages(body(testModel, false))
	e, _, crashed := remoteEnv(t, &tardyConverter{watchedConverter: working(), read: -1})
	broken := e.messages(body(testModel, false))
	failures := crashed.Stats(outbound).Failures
	require.NotZero(t, failures)

	t.Run("a request", func(t *testing.T) {
		e, q, health := remoteEnv(t, &tardyConverter{watchedConverter: working(), build: late})
		r := e.messages(body(testModel, false))
		require.Equal(t, 200, r.status, string(r.body))
		require.Len(t, q.bodies, 1, "no limit, the default: the converter is waited for")
		require.Zero(t, health.Stats(outbound).Failures)

		limit(e, 1000)
		start := time.Now()
		r = e.messages(body(testModel, false))
		require.Equal(t, answer(refused), answer(r), string(r.body))
		require.Less(t, time.Since(start), late, "the call ended with its limit")
		require.Len(t, q.bodies, 1, "its accounts did not take the request")
		require.NotZero(t, health.Stats(outbound).Failures, "the limit counts against the converter")

		limit(e, 0)
		r = e.messages(body(testModel, false))
		require.Equal(t, 200, r.status, string(r.body))
		require.Len(t, q.bodies, 2, "0 turns the limit off again")
	})

	t.Run("a reply", func(t *testing.T) {
		e, q, health := remoteEnv(t, &tardyConverter{watchedConverter: working(), read: late})
		limit(e, 1000)
		r := e.messages(body(testModel, false))
		require.Equal(t, answer(broken), answer(r), string(r.body))
		require.Len(t, q.bodies, 1, "the upstream answered: no other account is tried")
		require.Equal(t, failures, health.Stats(outbound).Failures, "the limit counts as the crash does")

		limit(e, 0)
		r = e.messages(body(testModel, false))
		require.Equal(t, 200, r.status, "no limit: the frame is waited for: %s", r.body)
		require.Len(t, q.bodies, 2)
		require.Equal(t, failures, health.Stats(outbound).Failures)
	})
}
