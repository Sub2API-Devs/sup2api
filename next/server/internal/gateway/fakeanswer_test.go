package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// answering is an in-process plugin that writes the answers of its account
// type: both sides of PlatformService.ExecuteStream the gateway does not
// drive itself - the SDK's server (pluginsdk answer.go: build the upstream
// request, hand it over, give the upstream's answer to Answer, end with
// done or failed) and the runtime's guarantees (core.AnswerPlugin: the
// upstream frame passes client.Check, the call ends with drive). Frames
// cross unbuffered channels, so a side that does not read holds the other
// up, as the stream's flow control does.
type answering struct {
	core.PlatformPlugin
	b fakeBuilder
	// answer replaces passAnswer.
	answer func(ctx context.Context, in *pluginv1.ExecuteRequest, up *fakeUpstreamAnswer, w *fakeAnswerWriter) error

	mu      sync.Mutex
	cancels []*pluginv1.ExecCancel
	// ends are the errors the plugin's call context ended with, one per
	// call, nil for a call that returned on its own.
	ends []error
}

// answeringOver makes p, a fake platform, write its answers.
func answeringOver(p interface {
	core.PlatformPlugin
	fakeBuilder
}) *answering {
	return &answering{PlatformPlugin: p, b: p}
}

// answeredByPlugin is an environment whose account type declares answer
// "plugin" and is served by an answering plugin over its fake platform:
// e.answering.
func answeredByPlugin(e *env) {
	e.answering = answeringOver(e.plat)
	b := &e.gen.accountTypes[0]
	b.Client = e.answering
	declarePluginAnswers(b)
}

func declarePluginAnswers(b *core.AccountTypeBinding) {
	for i := range b.Type.Platforms {
		b.Type.Platforms[i].Answer = "plugin"
	}
}

// fakeUpstreamAnswer is pluginsdk.UpstreamResponse.
type fakeUpstreamAnswer struct {
	status  int
	headers map[string]string
	// body ends with io.EOF, or with the transport error of a broken
	// exchange.
	body io.Reader
}

// fakeFailed is pluginsdk.ClassifiedWithAnswer.
type fakeFailed struct {
	cls    *pluginv1.ClassifyErrorResponse
	status int
	body   []byte
}

func (*fakeFailed) Error() string { return "classified" }

// fakeStream is the stream of one call, as the host sees it
// (core.AnswerStream).
type fakeStream struct {
	ctx    context.Context
	host   chan *pluginv1.ExecHostFrame
	plugin chan *pluginv1.ExecPluginFrame
	check  func(context.Context, *pluginv1.UpstreamRequest) error
	// done closes when the plugin's handler returned, with err.
	done chan struct{}
	err  error
}

func (s *fakeStream) Send(f *pluginv1.ExecHostFrame) error {
	f = proto.Clone(f).(*pluginv1.ExecHostFrame) // gRPC encodes before Send returns
	select {
	case s.host <- f:
		return nil
	case <-s.done:
		return io.EOF
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

func (s *fakeStream) Recv() (*pluginv1.ExecPluginFrame, error) {
	select {
	case f := <-s.plugin:
		if up := f.GetUpstream(); up != nil && s.check != nil {
			if err := s.check(s.ctx, up); err != nil {
				return nil, fmt.Errorf("relay refused: %w", err)
			}
		}
		return f, nil
	case <-s.done:
		if s.err != nil {
			return nil, s.err
		}
		return nil, io.EOF
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

// emit is the plugin sending a frame.
func (s *fakeStream) emit(ctx context.Context, f *pluginv1.ExecPluginFrame) error {
	select {
	case s.plugin <- f:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *answering) ExecuteStream(ctx context.Context, in *pluginv1.ExecuteRequest, client core.ExecutionClient, drive func(core.AnswerStream)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &fakeStream{ctx: ctx, host: make(chan *pluginv1.ExecHostFrame), plugin: make(chan *pluginv1.ExecPluginFrame),
		check: client.Check, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		s.err = p.serve(ctx, cancel, in, s)
		// A call that sent its last frame ran to its end, whatever the host
		// did with the context once it had the frame.
		var end error
		if s.err != nil {
			end = ctx.Err()
		}
		p.mu.Lock()
		p.ends = append(p.ends, end)
		p.mu.Unlock()
	}()
	drive(s)
	cancel()
	<-s.done
	return nil
}

// serve is the SDK's ExecuteStream handler.
func (p *answering) serve(ctx context.Context, cancel context.CancelFunc, in *pluginv1.ExecuteRequest, s *fakeStream) error {
	req, err := p.b.buildUpstream(ctx, in)
	if err != nil {
		return err
	}
	if err := s.emit(ctx, &pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Upstream{Upstream: req}}); err != nil {
		return err
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	head := make(chan *pluginv1.UpstreamHead, 1)
	go func() {
		headed := false
		end := func(err error) {
			if !headed {
				headed = true
				close(head)
			}
			pw.CloseWithError(err)
		}
		for {
			select {
			case <-ctx.Done():
				end(ctx.Err())
				return
			case f := <-s.host:
				switch k := f.GetKind().(type) {
				case *pluginv1.ExecHostFrame_UpstreamHead:
					headed = true
					head <- k.UpstreamHead
				case *pluginv1.ExecHostFrame_UpstreamData:
					_, _ = pw.Write(k.UpstreamData)
				case *pluginv1.ExecHostFrame_UpstreamEnd:
					if reason := k.UpstreamEnd.GetTransportError(); reason != "" {
						end(errors.New(reason))
						continue
					}
					end(io.EOF)
				case *pluginv1.ExecHostFrame_Cancel:
					p.mu.Lock()
					p.cancels = append(p.cancels, k.Cancel)
					p.mu.Unlock()
					if !k.Cancel.GetKeepReading() {
						cancel()
					}
				}
			}
		}
	}()
	var h *pluginv1.UpstreamHead
	select {
	case h = <-head:
	case <-ctx.Done():
		return ctx.Err()
	}
	if h == nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// No answer to turn into one: the host applies its default.
		return s.emit(ctx, &pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Failed{Failed: &pluginv1.AttemptFailed{}}})
	}
	answer := p.answer
	if answer == nil {
		answer = p.passAnswer
	}
	w := &fakeAnswerWriter{ctx: ctx, s: s}
	err = answer(ctx, in, &fakeUpstreamAnswer{status: int(h.GetStatus()), headers: h.GetHeaders(), body: pr}, w)
	if f := (*fakeFailed)(nil); errors.As(err, &f) && !w.committed {
		return s.emit(ctx, &pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Failed{Failed: &pluginv1.AttemptFailed{
			Classification: f.cls, Status: int32(f.status), Body: f.body}}})
	}
	if err != nil {
		return err
	}
	if !w.committed {
		return errors.New("Answer returned without an answer")
	}
	return s.emit(ctx, &pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Done{Done: &pluginv1.ExecDone{
		UpstreamModel: w.upstreamModel, Report: &pluginv1.ExecDone_HostUsage{HostUsage: &pluginv1.HostUsage{}}}}})
}

// passAnswer is the Answer of a plugin whose upstream already answers in
// the declared protocol: a 2xx answer is written as it comes, committed at
// its first byte; an error answer is classified and never committed; a
// stream that breaks after the commit ends with an Anthropic error event.
func (p *answering) passAnswer(ctx context.Context, in *pluginv1.ExecuteRequest, up *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
	if up.status < 200 || up.status > 299 {
		body, _ := io.ReadAll(up.body)
		cls, err := p.b.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{Meta: in.GetMeta(), Account: in.GetAccount(),
			Status: int32(up.status), Headers: up.headers, BodyPrefix: body})
		if err != nil {
			return err
		}
		return &fakeFailed{cls: cls, status: up.status, body: body}
	}
	buf := make([]byte, 4<<10)
	for {
		n, err := up.body.Read(buf)
		if n > 0 {
			if !w.committed {
				if cerr := w.commit(up.headers["content-type"], nil); cerr != nil {
					return cerr
				}
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		switch {
		case err == io.EOF:
			return nil
		case err != nil && !w.committed:
			cls, cerr := p.b.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{Meta: in.GetMeta(), Account: in.GetAccount(), TransportError: err.Error()})
			if cerr != nil {
				return cerr
			}
			return &fakeFailed{cls: cls}
		case err != nil:
			_, werr := fmt.Fprintf(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":%q}}\n\n", err.Error())
			return werr
		}
	}
}

// fakeAnswerWriter is pluginsdk.AnswerWriter.
type fakeAnswerWriter struct {
	ctx           context.Context
	s             *fakeStream
	committed     bool
	upstreamModel string
}

func (w *fakeAnswerWriter) commit(contentType string, headers map[string]string) error {
	w.committed = true
	return w.s.emit(w.ctx, &pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Head{
		Head: &pluginv1.AnswerHead{Status: 200, ContentType: contentType, Headers: headers}}})
}

func (w *fakeAnswerWriter) Write(p []byte) (int, error) {
	if err := w.s.emit(w.ctx, &pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Data{Data: append([]byte(nil), p...)}}); err != nil {
		return 0, err
	}
	return len(p), nil
}

// calls reports the cancel frames the plugin received and how its calls'
// contexts ended.
func (p *answering) calls() (cancels []*pluginv1.ExecCancel, ends []error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*pluginv1.ExecCancel(nil), p.cancels...), append([]error(nil), p.ends...)
}
