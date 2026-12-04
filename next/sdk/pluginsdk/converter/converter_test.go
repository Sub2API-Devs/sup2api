package converter_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/converter"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// lines is a converter of a protocol made for these tests. A request is
// one line of text. A reply is lines, each one event of the reply:
//
//	text <words>   a text block with the words
//	finish         the reply's finish
//	gap            an event whose seq skips one (a broken reader)
//	fail <message> the reader returns *converter.UpstreamError
//	panic          the reader panics
//	late           Close gives one more event
//
// The writer writes "<kind>\n" per event and answers an error event with
// status 502 when nothing was written before it.
type lines struct{}

func (lines) Parse(ctx *converter.Context, body []byte) (*irv1.Request, []*irv1.Loss, error) {
	if len(body) == 0 {
		return nil, nil, &converter.Reject{Reason: "empty request"}
	}
	return &irv1.Request{Model: string(body), ClientModel: ctx.EndpointID + " " + ctx.Headers["x-client"] + " " + ctx.IRVersion},
		[]*irv1.Loss{{Category: irv1.Loss_CATEGORY_OTHER, Path: "line"}}, nil
}

func (lines) Build(_ *converter.Context, req *irv1.Request, opt converter.BuildOptions) (*converter.Built, error) {
	if req.GetModel() == "" {
		return nil, &converter.Reject{Reason: "no model"}
	}
	return &converter.Built{
		Body: []byte(req.GetModel() + " " + opt.Options["model"]), PathSuffix: "/" + req.GetModel(),
		Headers: map[string]string{"x-built": "1"}, UpstreamStream: !opt.NoSignatureReplay,
	}, nil
}

func (lines) NewReader(_ *converter.Context, open converter.ReadOpen) (converter.Reader, error) {
	if open.Status >= 400 {
		return nil, errors.New("no reader for an error status")
	}
	return &lineReader{}, nil
}

type lineReader struct {
	late  bool
	held  string
	seq   uint64
	block uint32
}

func (r *lineReader) event(ev *irv1.Event) *irv1.Event {
	r.seq++
	ev.Seq = r.seq
	return ev
}

func (r *lineReader) Feed(chunk []byte) ([]*irv1.Event, error) {
	r.held += string(chunk)
	var out []*irv1.Event
	for {
		line, rest, ok := strings.Cut(r.held, "\n")
		if !ok {
			return out, nil
		}
		r.held = rest
		kind, arg, _ := strings.Cut(line, " ")
		switch kind {
		case "text":
			out = append(out,
				r.event(&irv1.Event{Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Index: r.block, Type: irv1.BlockStart_TYPE_TEXT}}}),
				r.event(&irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: r.block, Content: &irv1.Delta_Text{Text: arg}}}}),
				r.event(&irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: r.block}}}))
			r.block++
		case "finish":
			out = append(out, r.event(&irv1.Event{Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: irv1.Finish_REASON_STOP}}}))
		case "gap":
			r.seq++
			out = append(out, r.event(&irv1.Event{Kind: &irv1.Event_Alive{Alive: &irv1.Alive{}}}))
		case "fail":
			return out, &converter.UpstreamError{Status: 529, Type: "overloaded", Message: arg, Retryable: true}
		case "late":
			r.late = true
		case "panic":
			panic("the reader panics")
		}
	}
}

func (r *lineReader) Close() ([]*irv1.Event, error) {
	if !r.late {
		return nil, nil
	}
	return []*irv1.Event{r.event(&irv1.Event{Kind: &irv1.Event_Alive{Alive: &irv1.Alive{}}})}, nil
}

func (r *lineReader) Losses() []*irv1.Loss {
	return []*irv1.Loss{{Category: irv1.Loss_CATEGORY_OTHER, Path: "response.read"}}
}

func (lines) NewWriter(_ *converter.Context, open converter.WriteOpen) (converter.Writer, error) {
	return &lineWriter{model: open.ClientModel, token: open.ClientTokens["call_1"]}, nil
}

type lineWriter struct {
	model, token string
	wrote        bool
	status       int
}

func (w *lineWriter) Head() converter.WriteHead {
	return converter.WriteHead{Status: max(w.status, 200), ContentType: "text/lines"}
}

func (w *lineWriter) Write(events []*irv1.Event) ([]byte, error) {
	var out []byte
	for _, ev := range events {
		switch k := ev.GetKind().(type) {
		case *irv1.Event_Start:
			continue // nothing to write: the head stays open
		case *irv1.Event_Delta:
			out = append(out, "text "+k.Delta.GetText()+"\n"...)
		case *irv1.Event_Finish:
			out = append(out, "finish "+w.model+" "+w.token+"\n"...)
		case *irv1.Event_Error:
			if !w.wrote && len(out) == 0 {
				w.status = 502
			}
			out = append(out, "error "+k.Error.GetMessage()+"\n"...)
		case *irv1.Event_Alive:
			panic("the writer panics")
		}
	}
	w.wrote = w.wrote || len(out) > 0
	return out, nil
}

func (w *lineWriter) Close() ([]byte, error) { return nil, nil }

func (w *lineWriter) Losses() []*irv1.Loss {
	return []*irv1.Loss{{Category: irv1.Loss_CATEGORY_OTHER, Path: "response.write"}}
}

const linesProtocol = "acme.lines"

func linesManifest(inbound, outbound bool) []byte {
	sides := ""
	if inbound {
		sides += `, "inbound": true`
	}
	if outbound {
		sides += `, "outbound": true`
	}
	return []byte(`{"apiVersion": 1, "key": "lines", "version": "1.0.0",
		"capabilities": [{"id": "` + manifest.CapPlatformConverter + `"}],
		"converters": [{"protocol": "` + linesProtocol + `"` + sides + `}]}`)
}

func startLines(t *testing.T) *pluginsdktest.Converters {
	t.Helper()
	return pluginsdktest.StartConverters(t, converter.Plugin{}, pluginsdktest.Options{
		Manifest: linesManifest(true, true),
		SDK:      []pluginsdk.Option{pluginsdk.WithConverter(linesProtocol, lines{}, lines{})},
	})
}

func linesCtx() *pluginv1.ConvertContext {
	return &pluginv1.ConvertContext{Protocol: linesProtocol, EndpointId: "lines", Headers: map[string]string{"x-client": "c1"}, IrVersion: "1.0"}
}

func reply(chunks ...string) pluginsdktest.UpstreamReply {
	r := pluginsdktest.UpstreamReply{Status: 200, Stream: true}
	for _, c := range chunks {
		r.Chunks = append(r.Chunks, []byte(c))
	}
	return r
}

func kinds(events []*irv1.Event) string {
	var out []string
	for _, ev := range events {
		name := string(ev.ProtoReflect().WhichOneof(ev.ProtoReflect().Descriptor().Oneofs().ByName("kind")).Name())
		out = append(out, name)
	}
	return strings.Join(out, " ")
}

func paths(losses []*irv1.Loss) string {
	var out []string
	for _, l := range losses {
		out = append(out, l.GetPath())
	}
	return strings.Join(out, " ")
}

// A plugin serving converters reports the capability and the IR version of
// its SDK; one without reports neither.
func TestGetInfoOfAConverterPlugin(t *testing.T) {
	conv := startLines(t)
	require.Contains(t, conv.Info.GetCapabilities(), manifest.CapPlatformConverter)
	require.Equal(t, irwire.Version, conv.Info.GetIrVersion())

	plain := pluginsdktest.Start(t, converter.Plugin{}, pluginsdktest.Options{SDK: []pluginsdk.Option{pluginsdk.WithInfo("plain", "1.0.0")}})
	require.Empty(t, plain.Info.GetCapabilities())
	require.Empty(t, plain.Info.GetIrVersion())
}

// The host calls the sides the manifest declares, so the sides served are
// those: a plugin that disagrees with its manifest does not start.
func TestConvertersAgreeWithTheManifest(t *testing.T) {
	serve := func(m []byte, opts ...pluginsdk.Option) error {
		return pluginsdk.Register(pluginsdk.NewGRPCServer(nil), converter.Plugin{}, nil, append([]pluginsdk.Option{pluginsdk.WithManifest(m)}, opts...)...)
	}
	both := pluginsdk.WithConverter(linesProtocol, lines{}, lines{})
	require.NoError(t, serve(linesManifest(true, true), both))
	require.NoError(t, serve(linesManifest(true, false), pluginsdk.WithConverter(linesProtocol, lines{}, nil)))

	for name, err := range map[string]error{
		"a side the manifest does not declare": serve(linesManifest(true, false), both),
		"a declared side not served":           serve(linesManifest(true, true), pluginsdk.WithConverter(linesProtocol, nil, lines{})),
		"a declared converter not served":      serve(linesManifest(true, true)),
		"another protocol":                     serve(linesManifest(true, true), pluginsdk.WithConverter("acme.other", lines{}, lines{})),
		"no capability":                        serve([]byte(`{"apiVersion": 1, "key": "lines", "version": "1.0.0"}`), both),
		"a protocol twice":                     serve(linesManifest(true, true), both, both),
		"no side":                              serve(linesManifest(false, false), pluginsdk.WithConverter(linesProtocol, nil, nil)),
	} {
		require.Error(t, err, name)
	}
}

func TestParseAndBuild(t *testing.T) {
	conv := startLines(t)

	parsed, err := conv.ParseRequest(linesCtx(), []byte("m1"))
	require.NoError(t, err)
	require.Equal(t, "m1", parsed.GetRequest().GetModel())
	require.Equal(t, "lines c1 1.0", parsed.GetRequest().GetClientModel())
	require.Len(t, parsed.GetLosses(), 1)

	// A request the converter rejects is an answer: the host renders 400.
	rejected, err := conv.ParseRequest(linesCtx(), nil)
	require.NoError(t, err)
	require.Equal(t, "empty request", rejected.GetRejectReason())
	require.Nil(t, rejected.GetRequest())

	built, err := conv.BuildRequest(&pluginv1.BuildRequestIn{Ctx: linesCtx(), Request: parsed.GetRequest(), Options: map[string]string{"model": "m2"}})
	require.NoError(t, err)
	require.Equal(t, "m1 m2", string(built.GetBody()))
	require.Equal(t, "/m1", built.GetPathSuffix())
	require.Equal(t, map[string]string{"x-built": "1"}, built.GetHeaders())
	require.True(t, built.GetUpstreamStream())

	_, err = conv.BuildRequest(&pluginv1.BuildRequestIn{Ctx: linesCtx(), Request: &irv1.Request{}})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.Contains(t, err.Error(), "no model")
}

// A protocol the plugin has no converter for, or not that side of, is
// UNIMPLEMENTED on every call.
func TestProtocolWithoutASide(t *testing.T) {
	conv := pluginsdktest.StartConverters(t, converter.Plugin{}, pluginsdktest.Options{
		Manifest: linesManifest(true, false),
		SDK:      []pluginsdk.Option{pluginsdk.WithConverter(linesProtocol, lines{}, nil)},
	})
	other := &pluginv1.ConvertContext{Protocol: "acme.other"}
	_, err := conv.ParseRequest(other, []byte("m"))
	require.Equal(t, codes.Unimplemented, status.Code(err))
	_, err = conv.WriteResponse(other, pluginsdktest.ClientReply{})
	require.Equal(t, codes.Unimplemented, status.Code(err))
	_, err = conv.BuildRequest(&pluginv1.BuildRequestIn{Ctx: linesCtx(), Request: &irv1.Request{Model: "m"}})
	require.Equal(t, codes.Unimplemented, status.Code(err))
	_, err = conv.ReadResponse(linesCtx(), reply("finish\n"))
	require.Equal(t, codes.Unimplemented, status.Code(err))
}

func TestReadResponse(t *testing.T) {
	conv := startLines(t)

	// Every event is a frame of its own by default; batched they share
	// frames (StartConverters batches by 8) and are the same events.
	many := strings.Repeat("text a\n", 5) + "finish\n"
	got, err := conv.ReadResponse(linesCtx(), reply(many[:9], many[9:]))
	require.NoError(t, err)
	require.Len(t, got.Events, 16)
	require.Len(t, got.Frames, 16)
	require.Equal(t, "response.read", paths(got.Losses))
	batched, err := conv.Batched.ReadResponse(linesCtx(), reply(many[:9], many[9:]))
	require.NoError(t, err)
	require.Len(t, batched.Events, 16)
	require.Less(t, len(batched.Frames), 16)

	// The reader's upstream error is the reply's error event.
	got, err = conv.ReadResponse(linesCtx(), reply("text a\nfail Overloaded\ntext never\n"))
	require.NoError(t, err)
	require.Equal(t, "block_start delta block_stop error", kinds(got.Events))
	e := got.Events[3].GetError()
	require.Equal(t, uint64(4), got.Events[3].GetSeq())
	require.Equal(t, [3]any{int32(529), "Overloaded", true}, [3]any{e.GetStatus(), e.GetMessage(), e.GetRetryable()})

	// A reply cut by a transport failure the reader did not end is ended
	// with it; one the reader ended is left as it is.
	cut := reply("text a\n")
	cut.TransportError = "connection reset"
	got, err = conv.ReadResponse(linesCtx(), cut)
	require.NoError(t, err)
	require.Equal(t, "block_start delta block_stop error", kinds(got.Events))
	require.Equal(t, "connection reset", got.Events[3].GetError().GetMessage())
	require.True(t, got.Events[3].GetError().GetRetryable())
	done := reply("finish\n")
	done.TransportError = "connection reset"
	got, err = conv.ReadResponse(linesCtx(), done)
	require.NoError(t, err)
	require.Equal(t, "finish", kinds(got.Events))

	// A broken reader fails the call, where its author reads the rule.
	for name, tc := range map[string]struct{ reply, want string }{
		"a seq gap":                      {"text a\ngap\nfinish\n", "event 5: seq follows 3"},
		"no finish":                      {"text a\n", "without a finish or an error"},
		"an event after finish":          {"finish\ntext a\n", "follows the event that ended the reply"},
		"an event of Close after finish": {"late\nfinish\n", "event 2: it follows the event that ended the reply"},
		"a panic":                        {"panic\n", "plugin panic"},
	} {
		_, err := conv.ReadResponse(linesCtx(), reply(tc.reply))
		require.Equal(t, codes.Internal, status.Code(err), name)
		require.Contains(t, err.Error(), tc.want, name)
	}

	// A reader that cannot be opened is the converter's failure too.
	_, err = conv.ReadResponse(linesCtx(), pluginsdktest.UpstreamReply{Status: 500})
	require.Equal(t, codes.Internal, status.Code(err))
}

func ev(seq uint64, e *irv1.Event) *irv1.Event {
	e.Seq = seq
	return e
}

func TestWriteResponse(t *testing.T) {
	conv := startLines(t)
	start := &irv1.Event{Kind: &irv1.Event_Start{Start: &irv1.Start{}}}
	text := &irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Content: &irv1.Delta_Text{Text: "hi"}}}}
	finish := &irv1.Event{Kind: &irv1.Event_Finish{Finish: &irv1.Finish{}}}
	failed := &irv1.Event{Kind: &irv1.Event_Error{Error: &irv1.Error{Message: "Overloaded"}}}

	got, err := conv.WriteResponse(linesCtx(), pluginsdktest.ClientReply{
		Stream: true, ClientModel: "m1", ClientTokens: map[string]string{"call_1": "tok"},
		Batches: [][]*irv1.Event{{ev(1, start)}, {ev(2, text)}, {ev(3, finish)}},
	})
	require.NoError(t, err)
	require.Equal(t, "text hi\nfinish m1 tok\n", string(got.Body))
	require.Len(t, got.Chunks, 2)
	require.Equal(t, int32(200), got.Head.GetStatus())
	require.Equal(t, "text/lines", got.Head.GetContentType())
	require.Equal(t, "response.write", paths(got.Losses))

	// The head leaves with the first bytes: an error before any content
	// decides the status, one after it does not.
	got, err = conv.WriteResponse(linesCtx(), pluginsdktest.ClientReply{Batches: [][]*irv1.Event{{ev(1, start)}, {ev(2, failed)}}})
	require.NoError(t, err)
	require.Equal(t, int32(502), got.Head.GetStatus())
	require.Equal(t, "error Overloaded\n", string(got.Body))
	got, err = conv.WriteResponse(linesCtx(), pluginsdktest.ClientReply{Batches: [][]*irv1.Event{{ev(1, text)}, {ev(2, failed)}}})
	require.NoError(t, err)
	require.Equal(t, int32(200), got.Head.GetStatus())

	// A reply without bytes still has its head.
	got, err = conv.WriteResponse(linesCtx(), pluginsdktest.ClientReply{})
	require.NoError(t, err)
	require.Equal(t, int32(200), got.Head.GetStatus())
	require.Empty(t, got.Body)

	_, err = conv.WriteResponse(linesCtx(), pluginsdktest.ClientReply{Batches: [][]*irv1.Event{{ev(1, &irv1.Event{Kind: &irv1.Event_Alive{Alive: &irv1.Alive{}}})}}})
	require.Equal(t, codes.Internal, status.Code(err))
	require.Contains(t, err.Error(), "plugin panic")
}

// The fake host holds a converter to the frame order the core expects.
func TestFrameOrder(t *testing.T) {
	conv := startLines(t)
	stream, err := conv.Converter.ReadResponse(t.Context())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_Data{Data: []byte("finish\n")}}))
	_, err = stream.Recv()
	require.Equal(t, codes.InvalidArgument, status.Code(err), "data before open")

	stream, err = conv.Converter.ReadResponse(t.Context())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_Open{Open: &pluginv1.ReadOpen{Ctx: linesCtx(), Status: 200}}}))
	require.NoError(t, stream.CloseSend())
	_, err = stream.Recv()
	require.Equal(t, codes.InvalidArgument, status.Code(err), "no end frame")

	ws, err := conv.Converter.WriteResponse(t.Context())
	require.NoError(t, err)
	require.NoError(t, ws.Send(&pluginv1.WriteResponseIn{Kind: &pluginv1.WriteResponseIn_Events{Events: &irv1.EventBatch{}}}))
	_, err = ws.Recv()
	require.Equal(t, codes.InvalidArgument, status.Code(err), "events before open")
}

// With a delay events wait for more: they leave when the delay passed
// while the reply is still open, and nothing leaves after a call that
// failed.
func TestReadResponseWithADelay(t *testing.T) {
	h := pluginsdktest.Start(t, converter.Plugin{}, pluginsdktest.Options{
		Manifest: linesManifest(true, true),
		SDK: []pluginsdk.Option{
			pluginsdk.WithConverter(linesProtocol, lines{}, lines{}),
			pluginsdk.WithConverterBatching(0, 0, 20*time.Millisecond),
		},
	})
	send := func(stream pluginv1.ConverterService_ReadResponseClient, data string) {
		require.NoError(t, stream.Send(&pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_Data{Data: []byte(data)}}))
	}
	open := &pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_Open{Open: &pluginv1.ReadOpen{Ctx: linesCtx(), Status: 200, Stream: true}}}

	// next is the next frame that is not the ack of a data frame.
	next := func(stream pluginv1.ConverterService_ReadResponseClient) (*pluginv1.ReadResponseOut, error) {
		for {
			frame, err := stream.Recv()
			if err != nil || frame.GetAck() == nil {
				return frame, err
			}
		}
	}

	stream, err := h.Converter.ReadResponse(t.Context())
	require.NoError(t, err)
	require.NoError(t, stream.Send(open))
	send(stream, "text a\n")
	send(stream, "text b\n")
	// No end yet: the two reads leave together when the delay passed.
	frame, err := next(stream)
	require.NoError(t, err)
	require.Len(t, frame.GetEvents().GetEvents(), 6)
	send(stream, "finish\n")
	require.NoError(t, stream.Send(&pluginv1.ReadResponseIn{Kind: &pluginv1.ReadResponseIn_End{End: &pluginv1.ReadEnd{}}}))
	frame, err = next(stream)
	require.NoError(t, err)
	require.Equal(t, "finish", kinds(frame.GetEvents().GetEvents()))
	frame, err = next(stream)
	require.NoError(t, err)
	require.NotNil(t, frame.GetDone())

	// A call that fails while events are held ends with its error: what
	// was held does not leave, then or when the delay passes.
	stream, err = h.Converter.ReadResponse(t.Context())
	require.NoError(t, err)
	require.NoError(t, stream.Send(open))
	send(stream, "text a\ngap\n")
	_, err = stream.Recv()
	require.Equal(t, codes.Internal, status.Code(err))
	time.Sleep(50 * time.Millisecond)
	_, err = stream.Recv()
	require.Equal(t, codes.Internal, status.Code(err))
}
