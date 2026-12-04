package convert

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/converter"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// A plugin's converter behind the two sides (remote.go), against a
// converter the SDK serves (the lines protocol below) and against a plugin
// that does not keep the contract (scripted streams).

// linesProtocol is a protocol of text lines made for these tests. A
// request is "<model>\n<text>"; a reply is the lines "say <text>",
// "call <id>" and "end", or "error <message>".
const linesProtocol = "lines.say"

type lines struct{}

func (lines) Parse(ctx *converter.Context, body []byte) (*irv1.Request, []*irv1.Loss, error) {
	model, text, _ := strings.Cut(string(body), "\n")
	switch model {
	case "":
		return nil, nil, &converter.Reject{Reason: "model is required"}
	case "boom":
		return nil, nil, errors.New("the parser broke")
	}
	text += ctx.Headers["x-suffix"]
	req := &irv1.Request{IrVersion: ctx.IRVersion, ClientModel: model, Stream: true, LastIsTurn: true, SrcProtocol: "whatever",
		Messages: []*irv1.Message{{Role: irv1.Message_ROLE_USER, Parts: []*irv1.Part{{Kind: &irv1.Part_Text{Text: &irv1.Text{Text: text}}}}}}}
	return req, []*irv1.Loss{{Category: irv1.Loss_CATEGORY_OTHER, Path: "line[2]", Note: "only two lines are read"}}, nil
}

func (lines) NewWriter(_ *converter.Context, open converter.WriteOpen) (converter.Writer, error) {
	return &linesWriter{open: open}, nil
}

type linesWriter struct{ open converter.WriteOpen }

func (w *linesWriter) Head() converter.WriteHead {
	return converter.WriteHead{Status: http.StatusOK, ContentType: "text/plain"}
}

func (w *linesWriter) Write(events []*irv1.Event) ([]byte, error) {
	var out []byte
	for _, ev := range events {
		switch k := ev.GetKind().(type) {
		case *irv1.Event_Start:
			out = fmt.Appendf(out, "model %s\n", w.open.ClientModel)
		case *irv1.Event_BlockStart:
			if id := k.BlockStart.GetCallId(); id != "" {
				if token, ok := w.open.ClientTokens[id]; ok {
					id = token
				}
				out = fmt.Appendf(out, "call %s\n", id)
			}
		case *irv1.Event_Delta:
			if text := k.Delta.GetText(); text != "" {
				out = fmt.Appendf(out, "say %s\n", text)
			}
		case *irv1.Event_Finish:
			out = append(out, "end\n"...)
		case *irv1.Event_Error:
			out = fmt.Appendf(out, "error %s\n", k.Error.GetMessage())
		}
	}
	return out, nil
}

func (w *linesWriter) Close() ([]byte, error) { return nil, nil }

func (lines) Build(_ *converter.Context, req *irv1.Request, opt converter.BuildOptions) (*converter.Built, error) {
	var text []string
	for _, m := range req.GetMessages() {
		for _, p := range m.GetParts() {
			text = append(text, p.GetText().GetText())
		}
	}
	if len(req.GetTools()) > 0 {
		return nil, &converter.Reject{Reason: "lines has no tools"}
	}
	return &converter.Built{Body: []byte(req.GetModel() + opt.Options["suffix"] + "\n" + strings.Join(text, " ")), UpstreamStream: true}, nil
}

func (lines) NewReader(_ *converter.Context, open converter.ReadOpen) (converter.Reader, error) {
	return &linesReader{status: open.Status}, nil
}

// linesReader reads the lines of a reply; "gap" skips a seq, which breaks
// the invariants of a reply.
type linesReader struct {
	status  int
	seq     uint64
	started bool
	buf     string
}

func (r *linesReader) ev(kind any) *irv1.Event {
	r.seq++
	ev := &irv1.Event{Seq: r.seq}
	switch k := kind.(type) {
	case *irv1.Start:
		ev.Kind = &irv1.Event_Start{Start: k}
	case *irv1.BlockStart:
		ev.Kind = &irv1.Event_BlockStart{BlockStart: k}
	case *irv1.Delta:
		ev.Kind = &irv1.Event_Delta{Delta: k}
	case *irv1.BlockStop:
		ev.Kind = &irv1.Event_BlockStop{BlockStop: k}
	case *irv1.Finish:
		ev.Kind = &irv1.Event_Finish{Finish: k}
	case *irv1.Error:
		ev.Kind = &irv1.Event_Error{Error: k}
	}
	return ev
}

func (r *linesReader) Feed(chunk []byte) ([]*irv1.Event, error) {
	r.buf += string(chunk)
	var out []*irv1.Event
	for {
		line, rest, whole := strings.Cut(r.buf, "\n")
		if !whole {
			return out, nil
		}
		r.buf = rest
		verb, arg, _ := strings.Cut(line, " ")
		switch verb {
		case "say":
			if !r.started {
				r.started = true
				out = append(out, r.ev(&irv1.Start{Id: "r1", Model: "up"}), r.ev(&irv1.BlockStart{Type: irv1.BlockStart_TYPE_TEXT}))
			}
			out = append(out, r.ev(&irv1.Delta{Content: &irv1.Delta_Text{Text: arg}}))
		case "end":
			out = append(out, r.ev(&irv1.BlockStop{}), r.ev(&irv1.Finish{Reason: irv1.Finish_REASON_STOP}))
		case "error":
			out = append(out, r.ev(&irv1.Error{Status: int32(r.status), Message: arg}))
		case "gap":
			r.seq++
		}
	}
}

func (r *linesReader) Close() ([]*irv1.Event, error) { return nil, nil }

// sdkClient is a ConverterService client as the runtime hands it to the
// core.
type sdkClient struct {
	c pluginv1.ConverterServiceClient
}

func (s sdkClient) ParseRequest(ctx context.Context, in *pluginv1.ParseRequestIn) (*pluginv1.ParseRequestOut, error) {
	return s.c.ParseRequest(ctx, in)
}

func (s sdkClient) BuildRequest(ctx context.Context, in *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	out, err := s.c.BuildRequest(ctx, in)
	if st, ok := status.FromError(err); ok && st.Code() == codes.InvalidArgument {
		// The runtime maps the gRPC status (grpcruntime mapErr).
		return nil, core.ErrInvalidArgument.WithMessage(st.Message()).WithCause(err)
	}
	return out, err
}

func (s sdkClient) ReadResponse(ctx context.Context) (core.ConverterReadStream, error) {
	return s.c.ReadResponse(ctx)
}

func (s sdkClient) WriteResponse(ctx context.Context) (core.ConverterWriteStream, error) {
	return s.c.WriteResponse(ctx)
}

// linesUnit serves the lines converter with the SDK and returns it as the
// unit of plugin "lines", with the health it counts in.
func linesUnit(t *testing.T) (Unit, *Health) {
	t.Helper()
	h := pluginsdktest.Start(t, converter.Plugin{}, pluginsdktest.Options{
		Manifest: []byte(`{"apiVersion": 1, "key": "lines", "version": "1.0.0",
			"capabilities": [{"id": "` + manifest.CapPlatformConverter + `"}],
			"converters": [{"protocol": "` + linesProtocol + `", "inbound": true, "outbound": true}]}`),
		SDK: []pluginsdk.Option{pluginsdk.WithConverter(linesProtocol, lines{}, lines{})},
	})
	health := &Health{}
	return Remote(RemoteConfig{
		Client: sdkClient{h.Converter}, Plugin: "lines", Version: "1.0.0", IRVersion: "1.0", Health: health,
		Converter: manifest.Converter{Protocol: linesProtocol, Inbound: true, Outbound: true, PassHeaders: []string{"x-suffix"}},
	}), health
}

func linesRegistry(t *testing.T) (*Registry, *Health) {
	t.Helper()
	unit, health := linesUnit(t)
	reg, _, err := Bind(Selection{Units: append(Builtin(), unit), Owner: func(protocol string) (string, bool) {
		if protocol == linesProtocol {
			return "lines", true
		}
		return ProviderCore, true
	}})
	require.NoError(t, err)
	return reg, health
}

func stats(h *Health, side Side) HealthStats {
	return h.Stats(Provider{Protocol: linesProtocol, Side: side, Plugin: "lines"})
}

// A client of the plugin's protocol is served by an OpenAI account: the
// plugin parses the request and writes the reply, the core's chat side
// builds and reads.
func TestRemoteInboundThroughChat(t *testing.T) {
	reg, health := linesRegistry(t)
	conv, ok := reg.Resolve(linesProtocol, canon.ProtocolChat)
	require.True(t, ok)
	require.Equal(t, GradeFair, conv.Grade())
	c, ok := reg.Conversion(linesProtocol, canon.ProtocolChat)
	require.True(t, ok)
	require.Equal(t, core.ConverterProvider{Provider: "lines", Version: "1.0.0"}, c.Inbound)

	opt := Options{Ctx: t.Context(), Model: "gpt-x", Stream: true, Headers: http.Header{"X-Suffix": {"!"}, "X-Other": {"no"}}}
	bound, body, err := conv.Prepare([]byte("gpt-x\nhello"), opt)
	require.NoError(t, err)
	require.Equal(t, "gpt-x", gjson.GetBytes(body, "model").String())
	require.Equal(t, "hello!", gjson.GetBytes(body, "messages.0.content").String(), "the header the manifest passes reached the plugin")
	require.Equal(t, []Loss{{Category: LossOther, Path: "line[2]", Note: "only two lines are read"}}, Losses(bound))

	r, w, err := bound.(Replier).Reply(true, 0)
	require.NoError(t, err)
	var out []byte
	feed := func(sse string) {
		ds, err := r.Feed([]byte(sse))
		require.NoError(t, err)
		b, err := w.Write(ds)
		require.NoError(t, err)
		out = append(out, b...)
	}
	feed("data: {\"id\":\"c1\",\"model\":\"gpt-x\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Hel\"}}]}\n\n")
	require.Equal(t, "model gpt-x\nsay Hel\n", string(out), "a write returns what its events gave, without waiting for the next")
	feed("data: {\"id\":\"c1\",\"model\":\"gpt-x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"}}]}\n\n")
	feed("data: {\"id\":\"c1\",\"model\":\"gpt-x\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	ds, err := r.Close()
	require.NoError(t, err)
	b, err := w.Write(ds)
	require.NoError(t, err)
	end, err := w.Close()
	require.NoError(t, err)
	require.Equal(t, "model gpt-x\nsay Hel\nsay lo\nend\n", string(out)+string(b)+string(end))
	require.Equal(t, WriteHead{Status: 200, ContentType: "text/plain"}, w.Head())

	// A request the plugin rejects is the client's fault, one it breaks on
	// the converter's: both are calls, only the second a failure.
	_, _, err = conv.Prepare([]byte("\nhello"), opt)
	var bad *RequestError
	require.ErrorAs(t, err, &bad)
	require.Equal(t, "model is required", bad.Error())
	_, _, err = conv.Prepare([]byte("boom\nhello"), opt)
	var broken *ConverterError
	require.ErrorAs(t, err, &broken)
	require.Equal(t, "parse", broken.Step)
	require.Equal(t, "lines", broken.Plugin)
	got := stats(health, SideInbound)
	require.Equal(t, 4, got.Calls, "three parses and one reply")
	require.Equal(t, 1, got.Failures)
	require.Positive(t, got.P99Ms)
}

// An account declaring the plugin's protocol serves a chat client: the
// core's chat side parses and writes, the plugin builds and reads.
func TestRemoteOutboundFromChat(t *testing.T) {
	reg, health := linesRegistry(t)
	conv, ok := reg.Resolve(canon.ProtocolChat, linesProtocol)
	require.True(t, ok)
	opt := Options{Ctx: t.Context(), Model: "gpt-x", UpstreamModel: "up-1", Stream: true, ConversionOptions: map[string]string{"suffix": "+"}}
	bound, body, err := conv.Prepare([]byte(`{"model":"gpt-x","stream":true,"messages":[{"role":"user","content":"hi"}]}`), opt)
	require.NoError(t, err)
	require.Equal(t, "up-1+\nhi", string(body), "the upstream model and the account type's options reached the plugin")

	r, w, err := bound.(Replier).Reply(true, 0)
	require.NoError(t, err)
	ds, err := r.Feed([]byte("say Hel\nsay lo\n"))
	require.NoError(t, err)
	require.Len(t, ds, 4, "start, block start and two deltas: a feed returns what its bytes gave")
	out, err := w.Write(ds)
	require.NoError(t, err)
	require.Contains(t, string(out), `"content":"Hel"`)
	ds, err = r.Feed([]byte("end\n"))
	require.NoError(t, err)
	require.Equal(t, canon.DeltaFinish, ds[len(ds)-1].Op)
	_, err = w.Write(ds)
	require.NoError(t, err)
	ds, err = r.Feed([]byte("say late\n"))
	require.NoError(t, err)
	require.Empty(t, ds, "what follows the end of a reply is not read")
	ds, err = r.Close()
	require.NoError(t, err)
	require.Empty(t, ds)

	// A request the protocol cannot express skips the account; it is not
	// the converter's failure.
	_, _, err = conv.Prepare([]byte(`{"model":"gpt-x","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"}}]}`), opt)
	var bad *RequestError
	require.ErrorAs(t, err, &bad)
	require.Contains(t, bad.Error(), "lines has no tools")
	require.Equal(t, HealthStats{Calls: 3, P99Ms: stats(health, SideOutbound).P99Ms}, stats(health, SideOutbound))

	// A reply cut before its end ends with a retryable error event, as a
	// built-in reader's does: the upstream's failure, not the converter's.
	r, _, err = bound.(Replier).Reply(true, 0)
	require.NoError(t, err)
	_, err = r.Feed([]byte("say Hel\n"))
	require.NoError(t, err)
	ds, err = r.Close()
	require.NoError(t, err)
	require.Equal(t, canon.DeltaError, ds[len(ds)-1].Op)
	require.True(t, ds[len(ds)-1].Err.Retryable)

	// An upstream error answer is read as the reply's error.
	r, _, err = bound.(Replier).Reply(false, 429)
	require.NoError(t, err)
	_, err = r.Feed([]byte("error slow down\n"))
	require.NoError(t, err)
	require.Equal(t, 0, stats(health, SideOutbound).Failures)

	// Events that break the invariants of a reply are the converter's
	// failure: the SDK refuses to send them, and the call fails.
	r, _, err = bound.(Replier).Reply(true, 0)
	require.NoError(t, err)
	_, err = r.Feed([]byte("gap\nsay x\n"))
	var broken *ConverterError
	require.ErrorAs(t, err, &broken)
	require.Equal(t, "read", broken.Step)
	_, err = r.Close()
	require.ErrorAs(t, err, &broken, "a reader that failed stays failed")
	require.Equal(t, 1, stats(health, SideOutbound).Failures, "counted once")
}

// script is a plugin's ConverterService that answers with the frames a
// test gives, whatever it is sent.
type script struct {
	read  []*pluginv1.ReadResponseOut
	write []*pluginv1.WriteResponseOut
	open  *pluginv1.WriteOpen
}

func (*script) ParseRequest(context.Context, *pluginv1.ParseRequestIn) (*pluginv1.ParseRequestOut, error) {
	return &pluginv1.ParseRequestOut{}, nil
}

func (*script) BuildRequest(context.Context, *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	return &pluginv1.BuildRequestOut{Body: []byte("b"), PathSuffix: ":stream"}, nil
}

func (s *script) ReadResponse(context.Context) (core.ConverterReadStream, error) {
	return &scripted[*pluginv1.ReadResponseIn, *pluginv1.ReadResponseOut]{out: s.read}, nil
}

func (s *script) WriteResponse(context.Context) (core.ConverterWriteStream, error) {
	return &scripted[*pluginv1.WriteResponseIn, *pluginv1.WriteResponseOut]{out: s.write, sent: func(in *pluginv1.WriteResponseIn) {
		if o := in.GetOpen(); o != nil {
			s.open = o
		}
	}}, nil
}

type scripted[In, Out any] struct {
	out  []Out
	sent func(In)
}

func (s *scripted[In, Out]) Send(in In) error {
	if s.sent != nil {
		s.sent(in)
	}
	return nil
}

func (s *scripted[In, Out]) CloseSend() error { return nil }

func (s *scripted[In, Out]) Recv() (Out, error) {
	var none Out
	if len(s.out) == 0 {
		return none, io.EOF
	}
	next := s.out[0]
	s.out = s.out[1:]
	return next, nil
}

func scriptUnit(s *script, health *Health) Unit {
	return Remote(RemoteConfig{Client: s, Plugin: "bad", Version: "0.1.0", IRVersion: "1.0", Health: health,
		Converter: manifest.Converter{Protocol: "bad.say", Inbound: true, Outbound: true}})
}

func readEvents(events ...*irv1.Event) *pluginv1.ReadResponseOut {
	return &pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Events{Events: &irv1.EventBatch{Events: events}}}
}

var (
	readAck   = &pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Ack{Ack: &pluginv1.ConvertAck{}}}
	readDone  = &pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Done{Done: &pluginv1.ConvertDone{}}}
	writeAck  = &pluginv1.WriteResponseOut{Kind: &pluginv1.WriteResponseOut_Ack{Ack: &pluginv1.ConvertAck{}}}
	writeDone = &pluginv1.WriteResponseOut{Kind: &pluginv1.WriteResponseOut_Done{Done: &pluginv1.ConvertDone{}}}
	writeHead = &pluginv1.WriteResponseOut{Kind: &pluginv1.WriteResponseOut_Head{Head: &pluginv1.WriteHead{Status: 200}}}
)

func writeData(b string) *pluginv1.WriteResponseOut {
	return &pluginv1.WriteResponseOut{Kind: &pluginv1.WriteResponseOut_Data{Data: []byte(b)}}
}

func finishEvent(seq uint64) *irv1.Event {
	return &irv1.Event{Seq: seq, Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: irv1.Finish_REASON_STOP}}}
}

func textEvent(seq uint64) *irv1.Event {
	return &irv1.Event{Seq: seq, Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Content: &irv1.Delta_Text{Text: "x"}}}}
}

// What a plugin's converter gives is checked by the core, whatever SDK the
// plugin was built with: a reply breaking the invariants of the IR, or the
// order of the frames, is the converter's failure and counted as one.
func TestRemoteChecksTheConverter(t *testing.T) {
	reads := map[string][]*pluginv1.ReadResponseOut{
		"a gap in seq":             {readEvents(finishEvent(2))},
		"a delta outside a block":  {readEvents(textEvent(1)), readAck},
		"an event after the end":   {readEvents(finishEvent(1), textEvent(2)), readAck},
		"done before the end":      {readDone},
		"no finish":                {readAck, readDone},
		"the stream ends unasked":  {},
		"a frame of no known kind": {{}},
	}
	for name, frames := range reads {
		t.Run("read/"+name, func(t *testing.T) {
			health := &Health{}
			r, err := scriptUnit(&script{read: frames}, health).Outbound.NewReader(ReadOpen{Ctx: t.Context(), Stream: true})
			require.NoError(t, err)
			_, err = r.Feed([]byte("x"))
			if err == nil {
				_, err = r.Close()
			}
			var broken *ConverterError
			require.ErrorAs(t, err, &broken)
			require.Equal(t, Provider{Protocol: "bad.say", Side: SideOutbound, Plugin: "bad", Version: "0.1.0"}, broken.Provider)
			require.Equal(t, HealthStats{Calls: 1, Failures: 1}, health.Stats(broken.Provider))
		})
	}

	writes := map[string][]*pluginv1.WriteResponseOut{
		"data before the head":  {writeData("x"), writeAck},
		"a second head":         {writeHead, writeHead, writeAck},
		"done before the end":   {writeHead, writeDone},
		"done without a head":   {writeAck, writeDone},
		"the stream ends early": {writeHead, writeData("x")},
	}
	for name, frames := range writes {
		t.Run("write/"+name, func(t *testing.T) {
			health := &Health{}
			w, err := scriptUnit(&script{write: frames}, health).Inbound.NewWriter(WriteOpen{Ctx: t.Context(), Stream: true})
			require.NoError(t, err)
			_, err = w.Write([]Delta{{Op: canon.DeltaFinish, Finish: &canon.Finish{}}})
			if err == nil {
				_, err = w.Close()
			}
			var broken *ConverterError
			require.ErrorAs(t, err, &broken)
			require.Equal(t, "write", broken.Step)
			require.Equal(t, HealthStats{Calls: 1, Failures: 1}, health.Stats(broken.Provider))
		})
	}

	// Neither a request nor a rejection is no answer to a parse; a path
	// suffix has nowhere to go and is no failure of the converter.
	health := &Health{}
	u := scriptUnit(&script{}, health)
	_, _, err := u.Inbound.Parse(t.Context(), ParseInput{Body: []byte("x")})
	require.ErrorAs(t, err, new(*ConverterError))
	_, err = u.Outbound.Build(t.Context(), &Request{}, BuildOptions{})
	require.ErrorContains(t, err, "path suffix")
	require.NotErrorAs(t, err, new(*ConverterError))
}

// The values that carry a signature through the client are the core's to
// make: the plugin's writer is opened with them and only places them; a
// signature that comes after the reply opened is a loss.
func TestRemoteClientTokens(t *testing.T) {
	gemini := canon.Signer{Family: canon.PlatformGemini, Binding: gts1.Binding([]byte("secret"), "1")}
	s := &script{write: []*pluginv1.WriteResponseOut{writeHead, writeData("a"), writeAck, writeAck, writeDone}}
	w, err := scriptUnit(s, nil).Inbound.NewWriter(WriteOpen{Ctx: t.Context(), Stream: true, Request: &Request{Model: "m1"}, Signature: Signatures})
	require.NoError(t, err)
	call := func(i int, id string) Delta {
		return Delta{Op: canon.DeltaBlockStart, Index: i, Block: &canon.Block{Kind: canon.BlockToolCall, ToolID: id, ToolName: "f", Signature: "c2ln", SignedBy: gemini}}
	}
	out, err := w.Write([]Delta{call(0, "call_1"), {Op: canon.DeltaBlockStop}})
	require.NoError(t, err)
	require.Equal(t, "a", string(out))
	require.Equal(t, "m1", s.open.GetClientModel())
	token := s.open.GetClientTokens()["call_1"]
	require.NotEmpty(t, token)
	signed, state := Signatures.UnwrapToolID(token)
	require.Equal(t, canon.SigOwn, state)
	require.Equal(t, canon.Signed{ID: "call_1", Signature: "c2ln", By: gemini}, signed)

	_, err = w.Write([]Delta{call(1, "call_2"), {Op: canon.DeltaBlockStop, Index: 1}, {Op: canon.DeltaFinish, Finish: &canon.Finish{}}})
	require.NoError(t, err)
	_, err = w.Close()
	require.NoError(t, err)
	require.Equal(t, []Loss{{Category: LossReasoning, Path: "response.blocks[1]", Note: "signature after the reply opened"}}, Losses(w))
}

// What a plugin's reader gives is signed by the account the request went
// to, and a reply with tool calls stopped for them, whatever the plugin
// said; an outbound side is only given the signatures its upstream reads.
func TestRemoteOwnsSignatures(t *testing.T) {
	call := &irv1.Event{Seq: 1, Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Type: irv1.BlockStart_TYPE_TOOL_CALL, CallId: "c1", Name: "f", ToolKind: irv1.ToolKind_TOOL_KIND_FUNCTION}}}
	sig := &irv1.Event{Seq: 2, Kind: &irv1.Event_Signature{Signature: &irv1.Signature{Value: []byte("s"), SignedBy: &irv1.Signer{Family: "gemini", Binding: "forged"}}}}
	stop := &irv1.Event{Seq: 3, Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{}}}
	s := &script{read: []*pluginv1.ReadResponseOut{readEvents(call, sig, stop, finishEvent(4)), readAck, readDone}}
	u := scriptUnit(s, nil)
	r, err := u.Outbound.NewReader(ReadOpen{Ctx: t.Context(), Stream: true, Built: (&Built{}).SignedBy("acct1")})
	require.NoError(t, err)
	ds, err := r.Feed([]byte("x"))
	require.NoError(t, err)
	require.Equal(t, canon.Signer{Family: "bad", Binding: "acct1"}, ds[1].SignedBy)
	require.Equal(t, canon.FinishToolUse, ds[3].Finish.Reason)

	rm := u.Outbound.(remoteOutbound).r
	rm.Converter.SignatureFamilies = []string{"anthropic"}
	thinking := func(family, binding string) *irv1.Part {
		return &irv1.Part{Src: "messages[0].content[0]", SignedBy: &irv1.Signer{Family: family, Binding: binding},
			Kind: &irv1.Part_Thinking{Thinking: &irv1.Thinking{Signature: []byte("s")}}}
	}
	kept := func(p *irv1.Part) bool {
		lost := rm.withheld(&irv1.Request{Messages: []*irv1.Message{{Parts: []*irv1.Part{p}}}}, "acct1")
		return len(lost) == 0 && len(p.GetThinking().GetSignature()) > 0
	}
	require.True(t, kept(thinking("bad", "acct1")), "this account's own")
	require.True(t, kept(thinking("bad", "")), "its platform's, issuer unknown")
	require.True(t, kept(thinking("anthropic", "")), "a family the manifest lists")
	require.False(t, kept(thinking("bad", "acct2")), "another account's")
	require.False(t, kept(thinking("gemini", "")), "another family's")
}

func TestHealthWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	h := &Health{now: func() time.Time { return now }}
	p := Provider{Protocol: "p.q", Side: SideInbound, Plugin: "x"}
	for i := range 100 {
		h.note(p, i < 10, time.Duration(i+1)*time.Millisecond)
	}
	require.Equal(t, HealthStats{Calls: 100, Failures: 10, P99Ms: 100}, h.Stats(p))
	now = now.Add(59 * time.Minute)
	h.note(p, true, 0)
	require.Equal(t, HealthStats{Calls: 101, Failures: 11, P99Ms: 100}, h.Stats(p))
	now = now.Add(2 * time.Minute)
	require.Equal(t, HealthStats{Calls: 1, Failures: 1}, h.Stats(p), "the first minute is over an hour ago")
	require.Equal(t, HealthStats{}, h.Stats(Provider{Protocol: "p.q", Side: SideOutbound, Plugin: "x"}))
	require.Equal(t, HealthStats{}, (*Health)(nil).Stats(p))
}
