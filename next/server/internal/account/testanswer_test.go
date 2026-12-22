package account

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// answeringPlatform is a plugin that writes the answers of its account
// type: the plugin's side of ExecuteStream, in process. It sends the request
// it was handed to testURL with the account's key and hands the upstream's
// answer on; an error answer ends the attempt with failed and classify.
type answeringPlatform struct {
	*fakePlatform
	// crash ends the call with an error once the upstream answered.
	crash bool
	// refuse ends the call with a 401 of the plugin's own, nothing sent.
	refuse bool
	// requests are the requests the plugin was handed.
	requests []*pluginv1.ExecuteRequest
}

func (p *answeringPlatform) ExecuteStream(ctx context.Context, in *pluginv1.ExecuteRequest, client core.ExecutionClient, drive func(core.AnswerStream)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p.requests = append(p.requests, in)
	s := &answerPipe{ctx: ctx, host: make(chan *pluginv1.ExecHostFrame), plugin: make(chan *pluginv1.ExecPluginFrame),
		check: client.Check, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		s.err = p.serve(ctx, in, s)
	}()
	drive(s)
	cancel()
	<-s.done
	return nil
}

func (p *answeringPlatform) serve(ctx context.Context, in *pluginv1.ExecuteRequest, s *answerPipe) error {
	if p.refuse {
		return s.emit(&pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Failed{Failed: &pluginv1.AttemptFailed{Status: 401}}})
	}
	key := gjson.Get(in.GetAccount().GetCredentialsJson(), "api_key").String()
	if err := s.emit(&pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Upstream{Upstream: &pluginv1.UpstreamRequest{
		Url: p.testURL, Body: in.GetBody(), Headers: map[string]string{"x-api-key": key}}}}); err != nil {
		return err
	}
	var head *pluginv1.UpstreamHead
	var body []byte
	for end := false; !end; {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case f := <-s.host:
			switch k := f.GetKind().(type) {
			case *pluginv1.ExecHostFrame_UpstreamHead:
				head = k.UpstreamHead
			case *pluginv1.ExecHostFrame_UpstreamData:
				body = append(body, k.UpstreamData...)
			case *pluginv1.ExecHostFrame_UpstreamEnd:
				end = true
			}
		}
	}
	switch {
	case p.crash:
		return errors.New("plugin crashed")
	case head == nil || head.GetStatus() != 200:
		return s.emit(&pluginv1.ExecPluginFrame{Kind: &pluginv1.ExecPluginFrame_Failed{Failed: &pluginv1.AttemptFailed{
			Classification: p.classify, Status: head.GetStatus(), Body: body}}})
	}
	for _, f := range []*pluginv1.ExecPluginFrame{
		{Kind: &pluginv1.ExecPluginFrame_Head{Head: &pluginv1.AnswerHead{Status: 200, ContentType: "application/json"}}},
		{Kind: &pluginv1.ExecPluginFrame_Data{Data: body}},
		{Kind: &pluginv1.ExecPluginFrame_Done{Done: &pluginv1.ExecDone{}}},
	} {
		if err := s.emit(f); err != nil {
			return err
		}
	}
	return nil
}

// answerPipe is the stream of one call (core.AnswerStream), unbuffered.
type answerPipe struct {
	ctx    context.Context
	host   chan *pluginv1.ExecHostFrame
	plugin chan *pluginv1.ExecPluginFrame
	check  func(context.Context, *pluginv1.UpstreamRequest) error
	done   chan struct{}
	err    error
}

func (s *answerPipe) Send(f *pluginv1.ExecHostFrame) error {
	select {
	case s.host <- proto.Clone(f).(*pluginv1.ExecHostFrame):
		return nil
	case <-s.done:
		return io.EOF
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

func (s *answerPipe) Recv() (*pluginv1.ExecPluginFrame, error) {
	select {
	case f := <-s.plugin:
		if up := f.GetUpstream(); up != nil && s.check != nil {
			if err := s.check(s.ctx, up); err != nil {
				return nil, err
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

func (s *answerPipe) emit(f *pluginv1.ExecPluginFrame) error {
	select {
	case s.plugin <- f:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// answering makes the anthropic/apikey type of e one whose plugin writes
// the answers.
func (e *env) answering() *answeringPlatform {
	p := &answeringPlatform{fakePlatform: e.plat}
	e.gen.types[0].Client = p
	e.gen.types[0].Type.Platforms[0].Answer = manifest.AnswerPlugin
	return p
}

// The test of an account whose plugin writes the answer goes the way of a
// request: the core writes a minimal request in the declared protocol, the
// plugin serves it through ExecuteStream, and the answer is read in the
// declared protocol. BuildTestRequest is not called.
func TestAccountTestThroughThePluginsAnswer(t *testing.T) {
	e := setup(t)
	up := testUpstream(t)
	id := e.mkAccount("sk-good-key-123")
	p := e.answering()
	e.plat.testURL = up.URL + "/v1/messages?key=secret-value"
	e.setPlatformUsage("anthropic", anthropicUsage)

	code, raw := e.doRaw(e.uid, "POST", fmt.Sprintf("/accounts/%d/test", id), map[string]any{"model": "claude-x"})
	if code != 200 {
		t.Fatalf("test: %d %s", code, raw)
	}
	d := gjson.GetBytes(raw, "data")
	if !d.Get("ok").Bool() || d.Get("status").Int() != 200 || d.Get("protocol").String() != "anthropic.messages" ||
		d.Get("model").String() != "claude-x" || d.Get("upstream").String() != up.URL+"/v1/messages" {
		t.Fatalf("result: %s", d)
	}
	if strings.Contains(string(raw), "secret-value") {
		t.Fatalf("query leaked into the result: %s", raw)
	}
	if u := d.Get("usage"); u.Get("input_tokens").Int() != 5 || u.Get("output_tokens").Int() != 7 {
		t.Fatalf("usage is read from the plugin's answer with the declared rules: %s", d)
	}
	if len(e.plat.tests) != 0 {
		t.Fatalf("BuildTestRequest was called %d times", len(e.plat.tests))
	}
	if len(p.requests) != 1 {
		t.Fatalf("ExecuteStream calls: %d", len(p.requests))
	}
	in := p.requests[0]
	body := gjson.ParseBytes(in.GetBody())
	if in.GetMeta().GetProtocol() != "anthropic.messages" || in.GetMeta().GetModel() != "claude-x" || in.GetAccount().GetPlatform() != "anthropic" ||
		body.Get("model").String() != "claude-x" || body.Get("messages.0.role").String() != "user" || body.Get("max_tokens").Int() != testMaxTokens ||
		body.Get("stream").Bool() {
		t.Fatalf("the request is not a minimal one of the declared protocol: meta %v body %s", in.GetMeta(), in.GetBody())
	}

	// A failure is the plugin's verdict, shown and without effect.
	bad := e.mkAccount("sk-wrong")
	e.plat.classify = &pluginv1.ClassifyErrorResponse{AccountEffect: pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE, Reason: "bad credentials"}
	_, raw = e.doRaw(e.uid, "POST", fmt.Sprintf("/accounts/%d/test", bad), map[string]any{"model": "claude-x"})
	d = gjson.GetBytes(raw, "data")
	if d.Get("ok").Bool() || d.Get("status").Int() != 401 || d.Get("error_code").String() != "authentication_error" ||
		d.Get("reason").String() != "bad credentials" || d.Get("effect").String() != "disable" {
		t.Fatalf("failed result: %s", d)
	}
	if st := e.accountStatus(bad); st != "active" {
		t.Fatalf("a test changed the account: %s", st)
	}

	// A plugin that fails is not the upstream.
	p.crash = true
	_, raw = e.doRaw(e.uid, "POST", fmt.Sprintf("/accounts/%d/test", id), map[string]any{"model": "claude-x"})
	d = gjson.GetBytes(raw, "data")
	if d.Get("ok").Bool() || d.Get("error_source").String() != "plugin" {
		t.Fatalf("plugin failure: %s", d)
	}
}
