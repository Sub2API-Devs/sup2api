package convert

import (
	"cmp"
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

// A plugin's converter behind the two sides (remote.go), against a converter the SDK
// serves (the lines protocol below) and against a plugin that breaks the contract (scripted streams).

// linesProtocol is a protocol of text lines made for these tests. A
// request is "<model>\n<text>"; a reply is the lines "say <text>",
// "call <id>" and "end", or "error <message>". A request that goes on after
// a reply gives back what the reply signed, a line each after its text:
// "sig <value>" (the signature of a thinking block), "said <value> <text>"
// (of a text), "call <id>" and "result <id>"; a reply writes "sig <value>"
// for a signature it is given a token for.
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
	text, turn, _ := strings.Cut(text, "\n")
	text += ctx.Headers["x-suffix"]
	req := &irv1.Request{IrVersion: ctx.IRVersion, ClientModel: model, Stream: true, LastIsTurn: true, SrcProtocol: "whatever",
		Messages: []*irv1.Message{{Role: irv1.Message_ROLE_USER, Parts: []*irv1.Part{{Kind: &irv1.Part_Text{Text: &irv1.Text{Text: text}}}}}}}
	req.Messages = append(req.Messages, linesTurn(turn)...)
	return req, []*irv1.Loss{{Category: irv1.Loss_CATEGORY_OTHER, Path: "line[2]", Note: "only two lines are read"}}, nil
}

// linesTurn is the reply a request gives back and the results of its calls.
func linesTurn(turn string) []*irv1.Message {
	model, results := &irv1.Message{Role: irv1.Message_ROLE_ASSISTANT}, &irv1.Message{Role: irv1.Message_ROLE_TOOL}
	for line := range strings.Lines(turn) {
		verb, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch verb {
		case "sig":
			model.Parts = append(model.Parts, &irv1.Part{ClientToken: arg, Kind: &irv1.Part_Thinking{Thinking: &irv1.Thinking{Text: "plan"}}})
		case "said":
			token, text, _ := strings.Cut(arg, " ")
			model.Parts = append(model.Parts, &irv1.Part{ClientToken: token, Kind: &irv1.Part_Text{Text: &irv1.Text{Text: text}}})
		case "call":
			model.Parts = append(model.Parts, &irv1.Part{Kind: &irv1.Part_ToolCall{ToolCall: &irv1.ToolCall{CallId: arg, Name: "f", Kind: irv1.ToolKind_TOOL_KIND_FUNCTION, Args: "{}"}}})
		case "result":
			results.Parts = append(results.Parts, &irv1.Part{Kind: &irv1.Part_ToolResult{ToolResult: &irv1.ToolResult{CallId: arg,
				Parts: []*irv1.Part{{Kind: &irv1.Part_Text{Text: &irv1.Text{Text: "ok"}}}}}}})
		}
	}
	if len(model.Parts) == 0 {
		return nil
	}
	return []*irv1.Message{model, results}
}

func (lines) NewWriter(_ *converter.Context, open converter.WriteOpen) (converter.Writer, error) {
	return &linesWriter{open: open, calls: map[uint32]bool{}}, nil
}

type linesWriter struct {
	open converter.WriteOpen
	// calls are the blocks that are tool calls: the token of a call's
	// signature is its id, written with the call.
	calls map[uint32]bool
}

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
				w.calls[k.BlockStart.GetIndex()] = true
				if token, ok := w.open.ClientTokens[id]; ok {
					id = token
				}
				out = fmt.Appendf(out, "call %s\n", cmp.Or(k.BlockStart.GetClientToken(), id))
			}
		case *irv1.Event_Signature:
			if token := k.Signature.GetClientToken(); token != "" && !w.calls[k.Signature.GetIndex()] {
				out = fmt.Appendf(out, "sig %s\n", token)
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

func (lines) NewReader(ctx *converter.Context, open converter.ReadOpen) (converter.Reader, error) {
	return &linesReader{status: open.Status, id: "r1" + ctx.EndpointID}, nil
}

// linesReader reads the lines of a reply; "gap" skips a seq, which breaks
// the invariants of a reply. Its id is r1 and the endpoint it was told.
type linesReader struct {
	status  int
	id      string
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
				out = append(out, r.ev(&irv1.Start{Id: r.id, Model: "up"}), r.ev(&irv1.BlockStart{Type: irv1.BlockStart_TYPE_TEXT}))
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

	r, w, err := bound.(Replier).Reply(t.Context(), true, 0)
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

// A client of the plugin's protocol asking for one body gets what the
// plugin's writer wrote, with the events as with the close: a writer that
// writes as the events come must not lose them for an empty close (t255).
func TestRemoteInboundOneBody(t *testing.T) {
	reg, _ := linesRegistry(t)
	conv, ok := reg.Resolve(linesProtocol, canon.ProtocolChat)
	require.True(t, ok)
	bound, _, err := conv.Prepare([]byte("gpt-x\nhello"), Options{Ctx: t.Context(), Model: "gpt-x"})
	require.NoError(t, err)
	out, err := bound.Response([]byte(`{"id":"c1","object":"chat.completion","model":"gpt-x","choices":[{"index":0,` +
		`"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}]}`))
	require.NoError(t, err)
	require.Equal(t, "model gpt-x\nsay Hello\nend\n", string(out))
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

	r, w, err := bound.(Replier).Reply(t.Context(), true, 0)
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
	r, _, err = bound.(Replier).Reply(t.Context(), true, 0)
	require.NoError(t, err)
	_, err = r.Feed([]byte("say Hel\n"))
	require.NoError(t, err)
	ds, err = r.Close()
	require.NoError(t, err)
	require.Equal(t, canon.DeltaError, ds[len(ds)-1].Op)
	require.True(t, ds[len(ds)-1].Err.Retryable)

	// An upstream error answer is read as the reply's error.
	r, _, err = bound.(Replier).Reply(t.Context(), false, 429)
	require.NoError(t, err)
	_, err = r.Feed([]byte("error slow down\n"))
	require.NoError(t, err)
	require.Equal(t, 0, stats(health, SideOutbound).Failures)

	// Events that break the invariants of a reply are the converter's
	// failure: the SDK refuses to send them, and the call fails.
	r, _, err = bound.(Replier).Reply(t.Context(), true, 0)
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
	// written are the events the writer was sent; err fails every call.
	written []*irv1.Event
	err     error
	suffix  string
}

func (s *script) ParseRequest(context.Context, *pluginv1.ParseRequestIn) (*pluginv1.ParseRequestOut, error) {
	return &pluginv1.ParseRequestOut{}, s.err
}

func (s *script) BuildRequest(context.Context, *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	return &pluginv1.BuildRequestOut{Body: []byte("b"), PathSuffix: s.suffix}, s.err
}

func (s *script) ReadResponse(context.Context) (core.ConverterReadStream, error) {
	return &scripted[*pluginv1.ReadResponseIn, *pluginv1.ReadResponseOut]{out: s.read}, s.err
}

func (s *script) WriteResponse(context.Context) (core.ConverterWriteStream, error) {
	return &scripted[*pluginv1.WriteResponseIn, *pluginv1.WriteResponseOut]{out: s.write, sent: func(in *pluginv1.WriteResponseIn) {
		if o := in.GetOpen(); o != nil {
			s.open = o
		}
		s.written = append(s.written, in.GetEvents().GetEvents()...)
	}}, s.err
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
		"a gap in seq":              {readEvents(finishEvent(2))},
		"a delta outside a block":   {readEvents(textEvent(1)), readAck},
		"an event after the end":    {readEvents(finishEvent(1), textEvent(2)), readAck},
		"done before the end":       {readDone},
		"no finish":                 {readAck, readDone},
		"the stream ends unasked":   {},
		"a frame of no known kind":  {{}},
		"an ack no frame asked for": {readEvents(finishEvent(1)), readAck, readAck, readDone},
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
		"data before the head":      {writeData("x"), writeAck},
		"a second head":             {writeHead, writeHead, writeAck},
		"done before the end":       {writeHead, writeDone},
		"done without a head":       {writeAck, writeDone},
		"the stream ends early":     {writeHead, writeData("x")},
		"an ack no frame asked for": {writeHead, writeAck, writeAck, writeDone},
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
	// suffix has nowhere to go, whatever the request: the converter cannot
	// serve, which is its failure and not the client's.
	health := &Health{}
	u := scriptUnit(&script{suffix: ":stream"}, health)
	_, _, err := u.Inbound.Parse(t.Context(), ParseInput{Body: []byte("x")})
	require.ErrorAs(t, err, new(*ConverterError))
	_, err = u.Outbound.Build(t.Context(), &Request{}, BuildOptions{})
	require.ErrorContains(t, err, "path suffix")
	var broken *ConverterError
	require.ErrorAs(t, err, &broken)
	require.Equal(t, HealthStats{Calls: 2, Failures: 1, P99Ms: health.Stats(broken.Provider).P99Ms}, health.Stats(broken.Provider))
}

// A call the converter had no part in failing is no failure of it: one the
// plugin's instance turned away while it was draining or restarting, and
// one whose context ended (the client left, the exchange timed out).
func TestRemoteFailuresNotTheConverters(t *testing.T) {
	away := core.ErrPluginUnavailable.WithCause(fmt.Errorf("draining: %w", core.ErrPluginNotServing))
	health := &Health{}
	u := scriptUnit(&script{err: away}, health)
	var broken *ConverterError
	_, _, err := u.Inbound.Parse(t.Context(), ParseInput{Body: []byte("x")})
	require.ErrorAs(t, err, &broken)
	_, err = u.Outbound.Build(t.Context(), &Request{}, BuildOptions{})
	require.ErrorAs(t, err, &broken)
	r, err := u.Outbound.NewReader(ReadOpen{Ctx: t.Context(), Stream: true})
	require.NoError(t, err)
	_, err = r.Feed([]byte("x"))
	require.ErrorAs(t, err, &broken)
	w, err := u.Inbound.NewWriter(WriteOpen{Ctx: t.Context(), Stream: true})
	require.NoError(t, err)
	_, err = w.Write([]Delta{{Op: canon.DeltaFinish, Finish: &canon.Finish{}}})
	require.ErrorAs(t, err, &broken)
	for _, side := range []Side{SideInbound, SideOutbound} {
		require.Zero(t, health.Stats(Provider{Protocol: "bad.say", Side: side, Plugin: "bad"}).Failures, side)
	}

	// A plugin that is there and fails is counted.
	u = scriptUnit(&script{err: core.ErrPluginUnavailable.WithCause(errors.New("the process is gone"))}, health)
	_, _, err = u.Inbound.Parse(t.Context(), ParseInput{Body: []byte("x")})
	require.ErrorAs(t, err, &broken)
	require.Equal(t, 1, health.Stats(broken.Provider).Failures)
}

// A reply is converted under the context of its upstream exchange, not the
// client's: when the client leaves and the answer is read on to its end
// for billing, the events keep coming and nothing failed. When the
// exchange itself ends, the conversion goes with it, and that is no
// failure of the converter either.
func TestRemoteReplyOutlivesTheClient(t *testing.T) {
	reg, health := linesRegistry(t)
	conv, ok := reg.Resolve(canon.ProtocolChat, linesProtocol)
	require.True(t, ok)
	client, hangUp := context.WithCancel(t.Context())
	bound, _, err := conv.Prepare([]byte(`{"model":"gpt-x","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		Options{Ctx: client, Model: "gpt-x", UpstreamModel: "up-1", Stream: true})
	require.NoError(t, err)

	exchange, giveUp := context.WithCancel(context.WithoutCancel(client))
	defer giveUp()
	r, w, err := bound.(Replier).Reply(exchange, true, 0)
	require.NoError(t, err)
	var out []byte
	relay := func(ds []Delta, err error) {
		require.NoError(t, err)
		b, err := w.Write(ds)
		require.NoError(t, err)
		out = append(out, b...)
	}
	relay(r.Feed([]byte("say Hel\n")))
	hangUp()
	relay(r.Feed([]byte("say lo\n")))
	relay(r.Feed([]byte("end\n")))
	relay(r.Close())
	_, err = w.Close()
	require.NoError(t, err)
	require.Contains(t, string(out), `"content":"Hel"`)
	require.Contains(t, string(out), `"content":"lo"`)
	require.Contains(t, string(out), `"finish_reason":"stop"`)
	require.Equal(t, HealthStats{Calls: 2, P99Ms: stats(health, SideOutbound).P99Ms}, stats(health, SideOutbound), "a build and a reply, neither failed")

	// The exchange given up mid-reply ends the plugin's stream.
	r, _, err = bound.(Replier).Reply(exchange, true, 0)
	require.NoError(t, err)
	_, err = r.Feed([]byte("say Hel\n"))
	require.NoError(t, err)
	giveUp()
	_, err = r.Feed([]byte("say lo\n"))
	require.Error(t, err)
	require.Zero(t, stats(health, SideOutbound).Failures)
}

// The values that carry a signature through the client are the core's to
// make: each goes to the plugin's writer with the event that brings its
// signature, wherever in the reply that is, and the writer only places it.
// The first events' are also what the writer is opened with.
func TestRemoteClientTokens(t *testing.T) {
	gemini := canon.Signer{Family: canon.PlatformGemini, Binding: gts1.Binding([]byte("secret"), "1")}
	s := &script{write: []*pluginv1.WriteResponseOut{writeHead, writeData("a"), writeAck, writeAck, writeDone}}
	w, err := scriptUnit(s, nil).Inbound.NewWriter(WriteOpen{Ctx: t.Context(), Stream: true, Request: &Request{Model: "m1"}, Signature: Signatures})
	require.NoError(t, err)
	call := func(i int, id string) Delta {
		return Delta{Op: canon.DeltaBlockStart, Index: i, Block: &canon.Block{Kind: canon.BlockToolCall, ToolID: id, ToolName: "f", ToolKind: canon.ToolFunction, Signature: "c2ln", SignedBy: gemini}}
	}
	first := []Delta{call(0, "call_1"), {Op: canon.DeltaBlockStop}}
	out, err := w.Write(first)
	require.NoError(t, err)
	require.Equal(t, "a", string(out))
	require.Equal(t, "m1", s.open.GetClientModel())
	require.Empty(t, first[0].Block.GTS1, "the caller's events are left as they are")
	issued := func(id, token string) {
		t.Helper()
		signed, state := Signatures.UnwrapToolID(token)
		require.Equal(t, canon.SigOwn, state)
		require.Equal(t, canon.Signed{ID: id, Signature: "c2ln", By: gemini}, signed)
	}
	issued("call_1", s.open.GetClientTokens()["call_1"])
	require.Equal(t, s.open.GetClientTokens()["call_1"], s.written[0].GetBlockStart().GetClientToken())

	// What comes after the reply opened: a signed call, and a thinking
	// block whose signature comes at its end.
	_, err = w.Write([]Delta{call(1, "call_2"), {Op: canon.DeltaBlockStop, Index: 1},
		{Op: canon.DeltaBlockStart, Index: 2, Block: &canon.Block{Kind: canon.BlockReasoning}},
		{Op: canon.DeltaReasoningState, Index: 2, Text: "c2ln", SignedBy: gemini},
		{Op: canon.DeltaBlockStop, Index: 2}, {Op: canon.DeltaFinish, Finish: &canon.Finish{}}})
	require.NoError(t, err)
	_, err = w.Close()
	require.NoError(t, err)
	require.Empty(t, Losses(w))
	issued("call_2", s.written[2].GetBlockStart().GetClientToken())
	require.Empty(t, s.written[4].GetBlockStart().GetClientToken(), "a block without a signature has no token")
	thought, state := Signatures.UnwrapThinking(s.written[5].GetSignature().GetClientToken())
	require.Equal(t, canon.SigOwn, state)
	require.Equal(t, canon.Signed{Signature: "c2ln", By: gemini}, thought)
}

// A streamed reply of several signed parts through a plugin's inbound side,
// and the request that follows it: every signature the upstream issued
// comes back to it, though the client's protocol is the plugin's and none
// of the signatures was there when the reply opened.
func TestRemoteStreamedSignaturesComeBack(t *testing.T) {
	reg, _ := linesRegistry(t)
	conv, ok := reg.Resolve(linesProtocol, "gemini.generate")
	require.True(t, ok)
	opt := Options{Ctx: t.Context(), Model: "gemini-3-pro-preview", Stream: true, UpstreamEndpoint: "stream_generate_content", SignatureBinding: bindingA}
	bound, _, err := conv.Prepare([]byte("gemini-3-pro-preview\nhi"), opt)
	require.NoError(t, err)

	r, w, err := bound.(Replier).Reply(t.Context(), true, 0)
	require.NoError(t, err)
	var out []byte
	relay := func(ds []Delta, err error) {
		t.Helper()
		require.NoError(t, err)
		b, err := w.Write(ds)
		require.NoError(t, err)
		out = append(out, b...)
	}
	chunk := func(parts, finish string) []byte {
		return []byte(`data: {"candidates":[{"content":{"role":"model","parts":` + parts + `}` + finish + `,"index":0}],"responseId":"r1"}` + "\n\n")
	}
	relay(r.Feed(chunk(`[{"text":"plan","thought":true}]`, "")))
	require.Empty(t, string(out[strings.Index(string(out), "\n")+1:]), "the reply opened before any signature came")
	relay(r.Feed(chunk(`[{"text":"","thought":true,"thoughtSignature":"`+sigThought+`"},{"text":"calling"}]`, "")))
	relay(r.Feed(chunk(`[{"text":"","thoughtSignature":"`+sigText+`"}]`, "")))
	relay(r.Feed(chunk(`[{"functionCall":{"id":"c1","name":"f","args":{}},"thoughtSignature":"`+sigCall+`"}]`, `,"finishReason":"STOP"`)))
	relay(r.Close())
	end, err := w.Close()
	require.NoError(t, err)
	out = append(out, end...)
	for _, l := range append(Losses(r), Losses(w)...) {
		require.NotEqual(t, LossReasoning, l.Category, "%+v", l)
	}

	// The client was given a token for each of the three signatures: the
	// thought's, the text's (Gemini signs it on an empty part after it)
	// and the call's, as its id.
	var sigs []string
	var id string
	for line := range strings.Lines(string(out)) {
		switch verb, arg, _ := strings.Cut(strings.TrimSpace(line), " "); verb {
		case "sig":
			sigs = append(sigs, arg)
		case "call":
			id = arg
		}
	}
	require.Len(t, sigs, 2, string(out))
	for i, want := range []string{sigThought, sigText} {
		signed, state := Signatures.UnwrapThinking(sigs[i])
		require.Equal(t, canon.SigOwn, state, string(out))
		require.Equal(t, canon.Signed{Signature: want, By: canon.Signer{Family: canon.PlatformGemini, Binding: bindingA}}, signed)
	}
	require.NotEqual(t, "c1", id, string(out))

	// It gives them back, and the account that issued them has them
	// again: a Gemini request replays the signatures of text and calls (a
	// thought is not sent back to it at all, as from any client).
	turn := "gemini-3-pro-preview\nhi\nsig " + sigs[0] + "\nsaid " + sigs[1] + " calling\ncall " + id + "\nresult " + id
	_, next, err := conv.Prepare([]byte(turn), opt)
	require.NoError(t, err)
	parts := gjson.GetBytes(next, `contents.#(role=="model").parts`)
	require.Equal(t, int64(2), parts.Get("#").Int(), string(next))
	require.Equal(t, "calling", parts.Get("0.text").String(), string(next))
	require.Equal(t, sigText, parts.Get("0.thoughtSignature").String(), string(next))
	require.Equal(t, "c1", parts.Get("1.functionCall.id").String(), string(next))
	require.Equal(t, sigCall, parts.Get("1.thoughtSignature").String(), string(next))
	require.Equal(t, "c1", gjson.GetBytes(next, "contents.2.parts.0.functionResponse.id").String(), string(next))

	// Another account is not given them.
	other := opt
	other.SignatureBinding = bindingB
	_, next, err = conv.Prepare([]byte(turn), other)
	require.NoError(t, err)
	require.NotContains(t, string(next), sigText)
	require.NotContains(t, string(next), sigCall)
}

// What a plugin's reader gives is signed by the account the request went
// to, and a reply with tool calls stopped for them, whatever the plugin
// said; an outbound side is only given the signatures its upstream reads.
func TestRemoteOwnsSignatures(t *testing.T) {
	call := &irv1.Event{Seq: 1, Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Type: irv1.BlockStart_TYPE_TOOL_CALL, CallId: "c1", Name: "f", ToolKind: irv1.ToolKind_TOOL_KIND_FUNCTION}}}
	sig := &irv1.Event{Seq: 2, Kind: &irv1.Event_Signature{Signature: &irv1.Signature{Value: []byte("s"), SignedBy: &irv1.Signer{Family: "gemini", Binding: "forged"}, ClientToken: "forged"}}}
	stop := &irv1.Event{Seq: 3, Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{}}}
	s := &script{read: []*pluginv1.ReadResponseOut{readEvents(call, sig, stop, finishEvent(4)), readAck, readDone}}
	u := scriptUnit(s, nil)
	r, err := u.Outbound.NewReader(ReadOpen{Ctx: t.Context(), Stream: true, Built: (&Built{}).SignedBy("acct1")})
	require.NoError(t, err)
	ds, err := r.Feed([]byte("x"))
	require.NoError(t, err)
	require.Equal(t, canon.Signer{Family: "bad", Binding: "acct1"}, ds[1].SignedBy)
	require.Empty(t, ds[1].GTS1, "a token is the core's to make")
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

	// Sealed reasoning its upstream cannot read goes; the signature it can
	// read stays, with its issuer.
	p := thinking("bad", "acct1")
	p.GetThinking().Sealed, p.GetThinking().SealedBy = []byte(`{"x":1}`), "openai"
	lost := rm.withheld(&irv1.Request{Messages: []*irv1.Message{{Parts: []*irv1.Part{p}}}}, "acct1")
	require.Len(t, lost, 1)
	require.Empty(t, p.GetThinking().GetSealed())
	require.NotEmpty(t, p.GetThinking().GetSignature())
	require.Equal(t, "acct1", p.GetSignedBy().GetBinding())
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

// A converter of IR 1.0 has no task: an embedding request built for it
// would reach it as a conversation. It is refused as the request's fault,
// and the plugin is never called.
func TestRemoteOutboundRefusesATaskItsIRLacks(t *testing.T) {
	unit, health := linesUnit(t)
	req := &canon.Request{Task: canon.TaskEmbed, Model: "m", Embed: &canon.EmbedSpec{},
		Msgs: []canon.Message{{Role: canon.RoleUser, Parts: []canon.Part{{Kind: canon.PartText, Text: "hi"}}}}}
	_, err := unit.Outbound.Build(t.Context(), req, BuildOptions{})
	var bad *RequestError
	require.ErrorAs(t, err, &bad)
	require.Contains(t, bad.Error(), "TASK_EMBED")
	require.Zero(t, stats(health, SideOutbound).Calls)
}
