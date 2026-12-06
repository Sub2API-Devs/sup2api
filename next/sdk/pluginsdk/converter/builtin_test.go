package converter_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/converter"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

const recorded = "../../irconv/canon/testdata/recorded"

// builtins serves every built-in protocol as a plugin's converter, both
// ways (pluginsdktest.StartConverters).
func builtins(t *testing.T) *pluginsdktest.Converters {
	t.Helper()
	opts := []pluginsdk.Option{pluginsdk.WithInfo("converters", "1.0.0")}
	for _, p := range irconv.Protocols() {
		in, _ := irconv.BuiltinInbound(p.Name)
		out, _ := irconv.BuiltinOutbound(p.Name)
		opts = append(opts, pluginsdk.WithConverter(p.Name, in, out))
	}
	return pluginsdktest.StartConverters(t, converter.Plugin{}, pluginsdktest.Options{SDK: opts})
}

// generate is the built-in protocols of conversations: the recorded
// samples and the events above are conversations, which an embedding or
// image protocol neither reads nor writes.
func generate() []irconv.ProtocolInfo {
	var out []irconv.ProtocolInfo
	for _, p := range irconv.Protocols() {
		if p.Task == canon.TaskGenerate && len(p.Needs) == 0 {
			out = append(out, p)
		}
	}
	return out
}

func convCtx(protocol string) *pluginv1.ConvertContext {
	return &pluginv1.ConvertContext{Protocol: protocol, RequestId: "req-1", PathParams: map[string]string{"model": "client-model"}}
}

// cut returns b in pieces of n bytes.
func cut(b []byte, n int) [][]byte {
	var out [][]byte
	for ; len(b) > n; b = b[n:] {
		out = append(out, b[:n])
	}
	return append(out, b)
}

// readInProcess reads a reply with the side itself: what ReadResponse must
// give, the reply's error as its error event.
func readInProcess(t *testing.T, protocol string, stream bool, body []byte) [][]*irv1.Event {
	t.Helper()
	out, _ := irconv.BuiltinOutbound(protocol)
	r, err := out.NewReader(&irconv.Context{Protocol: protocol}, irconv.ReadOpen{Stream: stream})
	require.NoError(t, err)
	var batches [][]*irv1.Event
	seq := uint64(0)
	take := func(events []*irv1.Event, err error) bool {
		if len(events) > 0 {
			batches, seq = append(batches, events), events[len(events)-1].GetSeq()
		}
		var ue *irconv.UpstreamError
		if errors.As(err, &ue) {
			batches = append(batches, []*irv1.Event{{Seq: seq + 1, Kind: &irv1.Event_Error{Error: &irv1.Error{
				Class: irv1.Error_CLASS_UPSTREAM, Status: int32(ue.Status), Type: ue.Type, Message: ue.Message, Retryable: ue.Retryable,
			}}}})
			return false
		}
		require.NoError(t, err)
		return true
	}
	if take(r.Feed(body)) {
		take(r.Close())
	}
	return batches
}

func flat(batches [][]*irv1.Event) []*irv1.Event {
	var out []*irv1.Event
	for _, b := range batches {
		out = append(out, b...)
	}
	return out
}

func requireEvents(t *testing.T, want, got []*irv1.Event, name string) {
	t.Helper()
	require.Len(t, got, len(want), name)
	for i := range want {
		require.True(t, proto.Equal(want[i], got[i]), "%s: event %d\nwant %v\ngot  %v", name, i, want[i], got[i])
	}
}

// The recorded replies of every built-in protocol, read through
// ConverterService and written as every protocol: the events are those the
// side reads in process, however the reply's bytes are cut and whether the
// events travel one by one or batched, and the bytes written are those the
// side writes in process.
func TestRepliesThroughConverterService(t *testing.T) {
	conv := builtins(t)
	n := 0
	for _, from := range generate() {
		files, err := filepath.Glob(filepath.Join(recorded, from.Name, "*"))
		require.NoError(t, err)
		for _, file := range files {
			stream := strings.HasSuffix(file, ".stream.sse")
			if !stream && !strings.HasSuffix(file, ".response.json") {
				continue
			}
			body, err := os.ReadFile(file)
			require.NoError(t, err)
			name := from.Name + " " + filepath.Base(file)
			want := readInProcess(t, from.Name, stream, body)

			for _, chunks := range [][][]byte{{body}, cut(body, 7)} {
				got, err := conv.ReadResponse(convCtx(from.Name), pluginsdktest.UpstreamReply{Status: 200, Stream: stream, Chunks: chunks})
				require.NoError(t, err, name)
				requireEvents(t, flat(want), got.Events, name)
			}
			for _, to := range generate() {
				writeBoth(t, conv, to.Name, stream, want, name+" as "+to.Name)
			}
			n++
		}
	}
	require.Greater(t, n, 20)
}

// writeBoth writes a reply through ConverterService and in process.
func writeBoth(t *testing.T, conv *pluginsdktest.Converters, protocol string, stream bool, batches [][]*irv1.Event, name string) {
	t.Helper()
	batches = dated(batches)
	in, _ := irconv.BuiltinInbound(protocol)
	w, err := in.NewWriter(&irconv.Context{Protocol: protocol}, irconv.WriteOpen{Stream: stream, ClientModel: "client-model"})
	require.NoError(t, err, name)
	var want []byte
	for _, batch := range batches {
		b, err := w.Write(batch)
		require.NoError(t, err, name)
		want = append(want, b...)
	}
	b, err := w.Close()
	require.NoError(t, err, name)
	want = append(want, b...)

	got, err := conv.WriteResponse(convCtx(protocol), pluginsdktest.ClientReply{Stream: stream, ClientModel: "client-model", Batches: batches})
	require.NoError(t, err, name)
	require.Equal(t, string(want), string(got.Body), name)
	require.Equal(t, int32(w.Head().Status), got.Head.GetStatus(), name)
	require.Equal(t, w.Head().ContentType, got.Head.GetContentType(), name)
}

// dated gives a reply without a creation time (an Anthropic one) a fixed
// one: a writer stamps such a reply with the clock, and the two writes
// compared would differ whenever a second ticks between them.
func dated(batches [][]*irv1.Event) [][]*irv1.Event {
	out := make([][]*irv1.Event, len(batches))
	for i, batch := range batches {
		out[i] = make([]*irv1.Event, len(batch))
		for j, ev := range batch {
			if s := ev.GetStart(); s != nil && s.GetCreated() == 0 {
				ev = proto.Clone(ev).(*irv1.Event)
				ev.GetStart().Created = 1_764_800_000
			}
			out[i][j] = ev
		}
	}
	return out
}

// The recorded requests of every built-in protocol, parsed and built
// through ConverterService: the upstream request is the one the sides give
// in process, and a request a side rejects is rejected the way the host
// expects (a reject reason when parsing, INVALID_ARGUMENT when building).
func TestRequestsThroughConverterService(t *testing.T) {
	conv := builtins(t)
	n := 0
	for _, from := range generate() {
		files, err := filepath.Glob(filepath.Join(recorded, from.Name, "*.request.json"))
		require.NoError(t, err)
		for _, file := range files {
			body, err := os.ReadFile(file)
			require.NoError(t, err)
			in, _ := irconv.BuiltinInbound(from.Name)
			ctx := &irconv.Context{Protocol: from.Name, RequestID: "req-1", PathParams: convCtx("").GetPathParams()}
			wantReq, wantLost, wantErr := in.Parse(ctx, body)

			parsed, err := conv.ParseRequest(convCtx(from.Name), body)
			require.NoError(t, err, file)
			if wantErr != nil {
				require.Equal(t, wantErr.Error(), parsed.GetRejectReason(), file)
				continue
			}
			require.Empty(t, parsed.GetRejectReason(), file)
			require.True(t, proto.Equal(wantReq, parsed.GetRequest()), file)
			require.Len(t, parsed.GetLosses(), len(wantLost), file)

			for _, to := range generate() {
				out, _ := irconv.BuiltinOutbound(to.Name)
				ctx := &irconv.Context{Protocol: to.Name, RequestID: "req-1", PathParams: convCtx("").GetPathParams()}
				want, wantErr := out.Build(ctx, wantReq, irconv.BuildOptions{})
				got, err := conv.BuildRequest(&pluginv1.BuildRequestIn{Ctx: convCtx(to.Name), Request: parsed.GetRequest()})
				if wantErr != nil {
					require.Equal(t, codes.InvalidArgument, status.Code(err), "%s as %s: %v", file, to.Name, err)
					continue
				}
				require.NoError(t, err, file)
				require.Equal(t, string(want.Body), string(got.GetBody()), "%s as %s", file, to.Name)
				require.Equal(t, want.UpstreamStream, got.GetUpstreamStream(), file)
				require.Len(t, got.GetLosses(), len(want.Losses), file)
				n++
			}
		}
	}
	require.Greater(t, n, 50)
}

// A built-in writer served to the host has no request, only the client's
// model: a reply whose upstream named none names the client's (a count
// reply names no model).
func TestBuiltinWriterNamesTheClientModel(t *testing.T) {
	conv := builtins(t)
	events := [][]*irv1.Event{{
		{Seq: 1, Kind: &irv1.Event_Start{Start: &irv1.Start{Id: "r1"}}},
		{Seq: 2, Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: irv1.Finish_REASON_STOP}}},
	}}
	for _, p := range generate() {
		for _, stream := range []bool{false, true} {
			got, err := conv.WriteResponse(convCtx(p.Name), pluginsdktest.ClientReply{Stream: stream, ClientModel: "client-model", Batches: events})
			require.NoError(t, err, p.Name)
			require.Contains(t, string(got.Body), `"client-model"`, "%s stream=%t", p.Name, stream)
		}
	}
}
