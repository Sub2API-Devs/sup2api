package account

// The test of an account whose plugin writes the answer (manifest answer
// "plugin", CONTRACTS §148). Its upstream does not answer in the protocol
// the type declares, so the core could not read the answer of a request the
// plugin built for a test (BuildTestRequest); and a second way of answering,
// for tests alone, would be one that never serves a client. The test
// therefore takes the path of a request: the core writes a minimal request
// in the declared protocol, the plugin serves it through ExecuteStream as
// it serves any, and the core reads the answer in the declared protocol.
// Like every test it changes nothing: no cooldown, no usage record.

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/netguard"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/pluginanswer"
)

// testMaxTokens bounds the answer a test asks for.
const testMaxTokens = 16

// answerTest is the test of a protocol whose answers the type's plugin
// writes.
type answerTest struct {
	plugin   core.AnswerPlugin
	platform string
	protocol string
	endpoint manifest.Endpoint
}

// answerTestOf reports whether a test offered protocols, most preferred
// first, goes through ExecuteStream, and how: the first of them is one the
// type declares, and its answers are the plugin's. cross are the protocols
// the type does not declare.
func (s *Service) answerTestOf(bt core.AccountTypeBinding, protocols []string, cross map[string]bool) (answerTest, bool) {
	g := s.gen()
	if g == nil || len(protocols) == 0 || cross[protocols[0]] {
		return answerTest{}, false
	}
	protocol := protocols[0]
	pb, ok := g.PlatformForProtocol(protocol)
	if !ok {
		return answerTest{}, false
	}
	ap, declared := bt.Supports(pb.Platform.ID)
	plugin, serves := bt.Client.(core.AnswerPlugin)
	for _, ep := range pb.Platform.Endpoints {
		if ep.Protocol == protocol && declared && serves && ap.SupportsEndpoint(ep.ID) && ap.AnswerOf(ep.ID) == manifest.AnswerPlugin {
			return answerTest{plugin: plugin, platform: pb.Platform.ID, protocol: protocol, endpoint: ep}, true
		}
	}
	return answerTest{}, false
}

// testRequestBody is a minimal request of protocol for model: one short
// user turn, a few tokens of answer, not streamed. Only the protocols the
// core writes itself have one.
func testRequestBody(ctx context.Context, protocol, model string) ([]byte, error) {
	out, ok := irconv.BuiltinOutbound(protocol)
	if !ok {
		return nil, fmt.Errorf("the core writes no test request of protocol %s", protocol)
	}
	built, err := out.Build(&irconv.Context{Context: ctx, Protocol: protocol}, &irv1.Request{
		IrVersion: "1.0", Model: model, ClientModel: model, LastIsTurn: true,
		Messages: []*irv1.Message{{Role: irv1.Message_ROLE_USER, Parts: []*irv1.Part{{Kind: &irv1.Part_Text{Text: &irv1.Text{Text: "hi"}}}}}},
		Sampling: &irv1.Sampling{MaxTokens: proto.Int64(testMaxTokens)},
	}, irconv.BuildOptions{})
	if err != nil {
		return nil, err
	}
	return built.Body, nil
}

// runAnswerTest tests the account through its plugin's ExecuteStream and
// reports what the plugin answered: the answer in the declared protocol
// with the usage its rules find, or the plugin's verdict on a failure.
func (s *Service) runAnswerTest(ctx context.Context, bt core.AccountTypeBinding, t answerTest, acct *pluginv1.Account, eg core.Egress, model string) TestResult {
	res := TestResult{Model: model, Protocol: t.protocol, ErrorCode: "invalid_test_request", ErrorSource: "gateway"}
	body, err := testRequestBody(ctx, t.protocol, model)
	if err != nil {
		res.Message = err.Error()
		return res
	}
	// A request is served on a platform: the plugin sees the account as it
	// does for a client's.
	acct = proto.Clone(acct).(*pluginv1.Account)
	acct.Platform = t.platform
	in := &pluginv1.ExecuteRequest{Account: acct, Body: body, Meta: &pluginv1.RequestMeta{
		RequestId: "test-" + uuid.NewString(), Protocol: t.protocol, ClientProtocol: t.protocol, Model: model,
		Endpoint: t.endpoint.Path, AccountId: acct.GetId()}}
	sctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	x := &answerTestRun{s: s, bt: bt, eg: eg, res: &res, cancel: cancel}
	ran := false
	err = t.plugin.ExecuteStream(sctx, in, core.ExecutionClient{Check: x.check, Fetch: x.fetch}, func(stream core.AnswerStream) {
		ran = true
		x.run(sctx, pluginanswer.New(sctx, cancel, stream, 0))
	})
	if !ran {
		x.pluginFailed(err)
	}
	if res.OK {
		res.Usage = s.testUsage(bt, t.protocol, x.answer)
	}
	return res
}

// answerTestRun is one test through ExecuteStream.
type answerTestRun struct {
	s   *Service
	bt  core.AccountTypeBinding
	eg  core.Egress
	res *TestResult
	// cancel ends the plugin's call.
	cancel context.CancelCauseFunc
	// refused is why the plugin's upstream request was refused.
	refused error
	// answer is the prefix of the plugin's answer the usage is read from.
	answer []byte
}

// check is ExecutionClient.Check: the target of the plugin's upstream
// request, as a test's is checked (guardUpstream).
func (x *answerTestRun) check(ctx context.Context, req *pluginv1.UpstreamRequest) error {
	u, err := url.Parse(req.GetUrl())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		x.refused = fmt.Errorf("plugin built an invalid test URL")
		return x.refused
	}
	x.res.Upstream = upstreamAddr(u)
	if x.refused = x.s.guardUpstream(ctx, x.bt.Plugin.Key, u, x.eg.Proxied); x.refused != nil {
		x.res.ErrorCode = "upstream_validation_failed"
	}
	return x.refused
}

// fetch is ExecutionClient.Fetch: the plugin's own exchanges of the call (a
// token it renews), through the account's egress behind the SSRF guard.
func (x *answerTestRun) fetch(ctx context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	return execfetch.Do(ctx, in, execfetch.Binding{
		CheckURL: func(ctx context.Context, raw string) (*url.URL, error) {
			return netguard.CheckURLVia(ctx, raw, x.s.d.AllowPrivateUpstream, x.eg.Proxied, netguard.DefaultLookup)
		},
		Client: func(context.Context) (*http.Client, error) { return x.eg.Client, nil },
	})
}

// pluginFailed reports a test the plugin could not serve.
func (x *answerTestRun) pluginFailed(err error) {
	res := x.res
	if x.refused != nil {
		res.Message = x.refused.Error()
		return
	}
	e := core.AsError(cmp.Or(err, error(core.ErrPluginUnavailable)))
	res.Message, res.ErrorCode, res.ErrorSource = e.Message, e.Code, "plugin"
}

// run drives the stream: the plugin's upstream request is sent, the answer
// fed back, and the plugin's answer or verdict read.
func (x *answerTestRun) run(ctx context.Context, sess *pluginanswer.Session) {
	res := x.res
	f, err := sess.Recv()
	if err != nil {
		x.pluginFailed(err)
		return
	}
	req := f.GetUpstream()
	if req == nil {
		x.verdict(f, nil, "")
		return
	}
	if m := strings.TrimSpace(req.GetUpstreamModel()); m != "" {
		res.Model = m
	}
	start := time.Now()
	resp, transportErr := x.send(ctx, req)
	res.LatencyMs = time.Since(start).Milliseconds()
	fed := make(chan struct{})
	go func() {
		defer close(fed)
		sess.Feed(resp, transportErr, func(err error) string { return transportError(res.Upstream, err) })
	}()
	// A test reads its answer as far as a test does: the plugin's call and
	// the exchange end with it, and the feed is joined.
	defer func() {
		x.cancel(nil)
		if resp != nil {
			_ = resp.Body.Close()
		}
		<-fed
	}()
	if f, err = sess.Recv(); err != nil {
		x.pluginFailed(err)
		return
	}
	head := f.GetHead()
	if head == nil {
		x.verdict(f, resp, transportErr)
		return
	}
	// The plugin's answer, in the declared protocol. A test reads a prefix.
	x.answer, err = io.ReadAll(io.LimitReader(sess, maxTestBody))
	if err != nil {
		x.pluginFailed(err)
		return
	}
	res.answered(int(head.GetStatus()), headerOf(resp), x.answer)
	res.LatencyMs = time.Since(start).Milliseconds()
}

// send makes the plugin's upstream request through the account's egress.
// resp is nil when the exchange failed in transport.
func (x *answerTestRun) send(ctx context.Context, req *pluginv1.UpstreamRequest) (resp *http.Response, transportErr string) {
	method := cmp.Or(strings.ToUpper(req.GetMethod()), http.MethodPost)
	var body io.Reader
	if method != http.MethodGet && method != http.MethodHead {
		body = bytes.NewReader(req.GetBody())
	}
	hreq, err := http.NewRequestWithContext(ctx, method, req.GetUrl(), body)
	if err != nil {
		return nil, transportError(x.res.Upstream, err)
	}
	for _, headers := range []map[string]string{req.GetDefaultHeaders(), req.GetHeaders()} {
		for k, v := range headers {
			if v == "" {
				hreq.Header.Del(k)
				continue
			}
			hreq.Header.Set(k, v)
		}
	}
	if body != nil && hreq.Header.Get("Content-Type") == "" {
		hreq.Header.Set("Content-Type", "application/json")
	}
	resp, err = x.s.guardedClient(x.bt.Plugin.Key, x.eg, true).Do(hreq)
	if err != nil {
		return nil, transportError(x.res.Upstream, err)
	}
	return resp, ""
}

// verdict reports a test that ended before the plugin committed an answer:
// its failed frame - what a client would get, with the plugin's
// classification for display - or a frame the contract has not there.
func (x *answerTestRun) verdict(f *pluginv1.ExecPluginFrame, resp *http.Response, transportErr string) {
	res := x.res
	failed := f.GetFailed()
	if failed == nil {
		x.pluginFailed(pluginanswer.OutOfOrder(f, "before an answer"))
		return
	}
	status := int(failed.GetStatus())
	if status == 0 && resp != nil {
		status = resp.StatusCode
	}
	res.answered(status, headerOf(resp), failed.GetBody())
	res.OK = false
	if status == 0 {
		res.Message = cmp.Or(transportErr, "the upstream gave no answer")
		res.ErrorCode, res.ErrorSource = "transport_error", "transport"
	}
	if cls := failed.GetClassification(); cls != nil {
		res.Reason, res.Effect = classifiedEffect(cls)
		if cls.GetLocalFailure() {
			res.ErrorSource = "gateway"
		}
	}
}

// headerOf is the header of resp, nil without one.
func headerOf(resp *http.Response) http.Header {
	if resp == nil {
		return nil
	}
	return resp.Header
}
