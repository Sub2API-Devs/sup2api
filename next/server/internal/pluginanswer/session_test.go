package pluginanswer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// pipe is a stream whose two directions are unbuffered: a frame is sent
// when the other side takes it.
type pipe struct {
	ctx    context.Context
	host   chan *pluginv1.ExecHostFrame
	plugin chan *pluginv1.ExecPluginFrame
}

func newPipe(ctx context.Context) *pipe {
	return &pipe{ctx: ctx, host: make(chan *pluginv1.ExecHostFrame), plugin: make(chan *pluginv1.ExecPluginFrame)}
}

func (p *pipe) Send(f *pluginv1.ExecHostFrame) error {
	select {
	case p.host <- f:
		return nil
	case <-p.ctx.Done():
		return p.ctx.Err()
	}
}

func (p *pipe) Recv() (*pluginv1.ExecPluginFrame, error) {
	select {
	case f, ok := <-p.plugin:
		if !ok {
			return nil, io.EOF
		}
		return f, nil
	case <-p.ctx.Done():
		return nil, p.ctx.Err()
	}
}

// counted is a body of n bytes that counts what was read off it.
type counted struct {
	left int
	read atomic.Int64
}

func (c *counted) Read(p []byte) (int, error) {
	if c.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), c.left)
	c.left -= n
	c.read.Add(int64(n))
	return n, nil
}

func (*counted) Close() error { return nil }

// Feed takes nothing from the upstream before the plugin took the frame
// before: a plugin that does not read holds the upstream up, and nothing
// piles up in between.
func TestFeedReadsOnlyWhatThePluginTakes(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	p := newPipe(ctx)
	body := &counted{left: 10 * MaxFrame}
	fed := make(chan struct{})
	go func() {
		defer close(fed)
		New(ctx, cancel, p, 0).Feed(&http.Response{StatusCode: 200, Header: http.Header{"X-Up": {"1"}}, Body: body}, "", error.Error)
	}()
	if f := <-p.host; f.GetAccepted() == nil {
		t.Fatalf("first frame %v", f)
	}
	if f := <-p.host; f.GetUpstreamHead().GetStatus() != 200 || f.GetUpstreamHead().GetHeaders()["x-up"] != "1" {
		t.Fatalf("head %v", f)
	}
	for taken := 1; taken <= 3; taken++ {
		if f := <-p.host; len(f.GetUpstreamData()) != MaxFrame {
			t.Fatalf("frame of %d bytes", len(f.GetUpstreamData()))
		}
		// The feed may hold one more frame, the one it is sending.
		time.Sleep(20 * time.Millisecond)
		if got := body.read.Load(); got > int64(taken+1)*MaxFrame {
			t.Fatalf("after %d frames taken, %d bytes were read off the upstream", taken, got)
		}
	}
	// The plugin stops reading and its call ends: the feed returns.
	cancel(nil)
	select {
	case <-fed:
	case <-time.After(5 * time.Second):
		t.Fatal("the feed outlived the call")
	}
}

// A body that breaks, and an exchange without an answer, end with the
// transport error.
func TestFeedEndsWithTheTransportError(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	for name, resp := range map[string]*http.Response{
		"no answer":   nil,
		"broken body": {StatusCode: 200, Body: io.NopCloser(io.MultiReader(&counted{left: 5}, errReader{}))},
	} {
		p := newPipe(ctx)
		go New(ctx, cancel, p, 0).Feed(resp, "dial failed", func(err error) string { return "read: " + err.Error() })
		var end *pluginv1.UpstreamEnd
		for end == nil {
			end = (<-p.host).GetUpstreamEnd()
		}
		want, read := "dial failed", int64(0)
		if resp != nil {
			want, read = "read: boom", 5
		}
		if end.GetTransportError() != want || end.GetBytesRead() != read {
			t.Fatalf("%s: end %v", name, end)
		}
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

// Read is the answer's bytes up to done; a stream that ends otherwise, or a
// frame that has no place in an answer, is the plugin's failure.
func TestReadTheAnswer(t *testing.T) {
	data := func(s string) *pluginv1.ExecPluginFrame {
		return &pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Data{Data: []byte(s)}}
	}
	done := &pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Done{Done: &pluginv1.ExecDone{UpstreamModel: "m"}}}
	head := &pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Head{Head: &pluginv1.AnswerHead{}}}
	for name, tc := range map[string]struct {
		frames []*pluginv1.ExecPluginFrame
		want   string
		broken bool
	}{
		"to done":         {frames: []*pluginv1.ExecPluginFrame{data("ab"), data(""), data("c"), done}, want: "abc"},
		"stream ends":     {frames: []*pluginv1.ExecPluginFrame{data("ab")}, want: "ab", broken: true},
		"a second head":   {frames: []*pluginv1.ExecPluginFrame{data("ab"), head, data("c")}, want: "ab", broken: true},
		"nothing at all":  {broken: true},
		"done right away": {frames: []*pluginv1.ExecPluginFrame{done}},
	} {
		ctx, cancel := context.WithCancelCause(context.Background())
		p := newPipe(ctx)
		go func() {
			for _, f := range tc.frames {
				p.plugin <- f
			}
			close(p.plugin)
		}()
		s := New(ctx, cancel, p, 0)
		got, err := io.ReadAll(s)
		var perr *Error
		if string(got) != tc.want || (err != nil) != tc.broken || (tc.broken && !errors.As(err, &perr)) {
			t.Fatalf("%s: %q, %v", name, got, err)
		}
		if tc.broken != (s.Err() != nil) || tc.broken == (s.Done() != nil) {
			t.Fatalf("%s: err %v done %v", name, s.Err(), s.Done())
		}
		cancel(nil)
	}
}

// The idle limit counts only the time the host waits for the plugin, and
// ends the call with ErrIdle.
func TestRecvWithinTheIdleLimit(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	p := newPipe(ctx)
	s := New(ctx, cancel, p, 80*time.Millisecond)
	go func() { p.plugin <- &pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Data{Data: []byte("x")}} }()
	if _, err := s.Recv(); err != nil {
		t.Fatal(err)
	}
	// Time the host spends elsewhere is not the plugin's silence.
	time.Sleep(150 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("the limit ran while nobody waited for the plugin")
	}
	_, err := s.Recv()
	var perr *Error
	if !errors.As(err, &perr) || !errors.Is(err, ErrIdle) || !errors.Is(context.Cause(ctx), ErrIdle) {
		t.Fatalf("a silent plugin: %v, cause %v", err, context.Cause(ctx))
	}
}
