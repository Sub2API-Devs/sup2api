package grpcruntime_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry/registrytest"
)

// ExecuteStream against the test plugin as a real process: the frames, the
// execution token and the stream's flow control are the real ones.

// answered drives one ExecuteStream the way the gateway does and returns
// what the plugin sent after its upstream request: the head, the answer's
// bytes, and the frame or error that ended it.
type answered struct {
	upstream *pluginv1.UpstreamRequest
	head     *pluginv1.AnswerHead
	body     []byte
	failed   *pluginv1.AttemptFailed
	done     bool
	err      error
}

func executeStream(t *testing.T, plat core.PlatformPlugin, mode string, client core.ExecutionClient, chunks ...string) (answered, error) {
	t.Helper()
	var out answered
	in := &pluginv1.ExecuteRequest{Meta: &pluginv1.RequestMeta{Model: mode}, Body: []byte("https://api.example.com/v1/answer")}
	err := plat.(core.AnswerPlugin).ExecuteStream(context.Background(), in, client, func(s core.AnswerStream) {
		f, err := s.Recv()
		if err != nil {
			out.err = err
			return
		}
		if out.upstream = f.GetUpstream(); out.upstream == nil {
			out.err = errors.New("the first frame is not the upstream request")
			return
		}
		go func() {
			frames := []*pluginv1.ExecHostFrame{
				{Kind: &pluginv1.ExecHostFrame_Accepted{Accepted: &pluginv1.UpstreamAccepted{}}},
				{Kind: &pluginv1.ExecHostFrame_UpstreamHead{UpstreamHead: &pluginv1.UpstreamHead{Status: 200}}},
			}
			for _, c := range chunks {
				frames = append(frames, &pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_UpstreamData{UpstreamData: []byte(c)}})
			}
			frames = append(frames, &pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_UpstreamEnd{UpstreamEnd: &pluginv1.UpstreamEnd{}}})
			for _, f := range frames {
				if s.Send(f) != nil {
					return
				}
			}
		}()
		for {
			f, err := s.Recv()
			if err != nil {
				out.err = err
				return
			}
			switch k := f.GetKind().(type) {
			case *pluginv1.ExecPluginFrame_Head:
				out.head = k.Head
			case *pluginv1.ExecPluginFrame_Data:
				out.body = append(out.body, k.Data...)
			case *pluginv1.ExecPluginFrame_Failed:
				out.failed = k.Failed
			case *pluginv1.ExecPluginFrame_Done:
				out.done = true
			}
		}
	})
	return out, err
}

func TestExecuteStreamAcrossProcess(t *testing.T) {
	e := setupPackage(t, registrytest.DefaultGrants(), registrytest.TestPlugin(t), externalService)
	inst := e.load(t, e.runtime(t, nil))
	plat := inst.Platform()
	var checked, fetched atomic.Int32
	client := core.ExecutionClient{
		Check: func(context.Context, *pluginv1.UpstreamRequest) error { checked.Add(1); return nil },
		Fetch: func(context.Context, *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
			fetched.Add(1)
			return &pluginv1.ExecutionHTTPResponse{Status: 204}, nil
		},
		Relay: func(context.Context, *pluginv1.UpstreamRequest) (*pluginv1.RelayUpstreamResponse, error) {
			return nil, errors.New("must not be called")
		},
	}

	// The plugin's answer, frame by frame, across frames of the largest size.
	big := strings.Repeat("a", 32<<10)
	got, err := executeStream(t, plat, "", client, "hello ", big, "world")
	if err != nil {
		t.Fatal(err)
	}
	if got.upstream.GetUrl() != "https://api.example.com/v1/answer" || checked.Load() != 1 {
		t.Fatalf("upstream request %v, checked %d", got.upstream, checked.Load())
	}
	if want := strings.ToUpper("hello " + big + "world"); got.head.GetStatus() != 200 || string(got.body) != want || !got.done || !errors.Is(got.err, io.EOF) {
		t.Fatalf("answer: head %v, %d bytes, done %v, end %v", got.head, len(got.body), got.done, got.err)
	}

	// The call's token serves a fetch, and no relay.
	got, err = executeStream(t, plat, "fetch", client, "x")
	if err != nil || got.head.GetHeaders()["x-fetch-status"] != "204" || fetched.Load() != 1 {
		t.Fatalf("fetch in the call: head %v err %v/%v fetched %d", got.head, err, got.err, fetched.Load())
	}
	got, err = executeStream(t, plat, "relay", client)
	if err != nil || status.Code(got.err) != codes.PermissionDenied {
		t.Fatalf("relay in the call: %v / %v", err, got.err)
	}

	// failed is the last frame; the stream then ends without an error.
	got, err = executeStream(t, plat, "failed", client, "x")
	if err != nil || got.failed.GetStatus() != 200 || string(got.failed.GetBody()) != "failed" || got.head != nil || !errors.Is(got.err, io.EOF) {
		t.Fatalf("failed: %+v, %v", got, err)
	}

	// An upstream request the client refuses never reaches the driver.
	refusing := client
	refusing.Check = func(context.Context, *pluginv1.UpstreamRequest) error { return errors.New("address refused") }
	got, err = executeStream(t, plat, "", refusing)
	if err != nil || status.Code(got.err) != codes.InvalidArgument || got.upstream != nil {
		t.Fatalf("refused request: %+v, %v", got, err)
	}

	// The plugin dies in mid-answer: the stream breaks, as the plugin's
	// failure.
	got, err = executeStream(t, plat, "exit", client, "x")
	if err != nil || got.err == nil || errors.Is(got.err, io.EOF) || got.done {
		t.Fatalf("crash: %+v, %v", got, err)
	}
}
