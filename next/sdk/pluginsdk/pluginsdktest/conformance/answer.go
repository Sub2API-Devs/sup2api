package conformance

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irtest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// Answer are the recorded upstream answers of a case whose endpoint the
// plugin answers for (manifest answer "plugin"): the upstream's own bytes,
// in its own framing. The suite feeds them to the plugin
// (PlatformService.ExecuteStream) cut in several ways and judges the answer
// the plugin writes in the declared protocol.
type Answer struct {
	// OK is a complete successful answer: a 2xx status, its headers and
	// its bytes (however chunked: the suite cuts them again).
	OK pluginsdktest.Upstream
	// Error is an answer with a non-2xx status.
	Error pluginsdktest.Upstream
	// ErrorFirst is a 2xx answer that starts with the upstream's error
	// (an error frame before any content); nil when the upstream has no
	// such answer, which skips rule 17.
	ErrorFirst *pluginsdktest.Upstream
}

const design25 = "design #25 (protocol conversion) "

// answerChecks are the rules of the manifest's answer declaration and of a
// plugin that answers (§PA.5).
var answerChecks = []check{
	{"13_answer_declared", "every platform entry of an account type declares answer, \"passthrough\" or \"plugin\", and the plugin implements pluginsdk.Answerer exactly when one says \"plugin\" (" + design25 + "§D.1, §PA.5)", answerDeclaredItems},
	{"14_answer_protocol", "a 2xx upstream answer is answered in the declared protocol: the content type of the request's form, and bytes the protocol's own reader reads to a finished reply (" + design25 + "§PA.5 ①)", perAnswered(checkAnswerProtocol)},
	{"15_answer_usage", "the usage of the answer can be read by the manifest's usage rules from the bytes the plugin wrote, and the plugin returns none: the host ignores AnswerDone.Usage (" + design25 + "§PA.5 ②, §G)", perAnswered(checkAnswerUsage)},
	{"16_answer_upstream_error", "a non-2xx upstream answer is failed before the commit point with a classification, a status and an error body in the declared protocol's shape (" + design25 + "§PA.5 ③)", perAnswered(checkAnswerUpstreamError)},
	{"17_answer_error_first", "a 2xx upstream answer that starts with an error is not committed: it fails with a classification, so that the host can move to another account (" + design25 + "§PA.5 ④)", perAnswered(checkAnswerErrorFirst)},
	{"18_answer_cut_upstream", "an upstream answer cut in transport: a committed stream ends with the declared protocol's error event; nothing else is committed, the attempt fails with a classification (" + design25 + "§PA.5 ⑤)", perAnswered(checkAnswerCutUpstream)},
	{"19_answer_cancellation", "after the host cancels the call (cancel without keep_reading) the plugin's ExecuteStream returns promptly, within the suite's cancelWait (" + design25 + "§PA.5 ⑥)", perAnswered(checkAnswerCancellation)},
	{"20_answer_any_cut", "the same upstream bytes give the same answer however they are cut: whole, byte by byte, at random (" + design25 + "§PA.5 ⑦)", perAnswered(checkAnswerAnyCut)},
}

// perAnswered makes one item of fn per case of an endpoint the plugin
// answers for.
func perAnswered(fn func(*suite, testing.TB, *Case)) func(*suite) []item {
	return func(s *suite) []item {
		var out []item
		for _, c := range s.cases {
			if s.answered(c) {
				out = append(out, item{c.Name, func(t testing.TB) { fn(s, t, c) }})
			}
		}
		return out
	}
}

// answered reports whether the plugin answers for the endpoint of c.
func (s *suite) answered(c *Case) bool {
	ap, ep, _ := s.declared.route(c.Account.GetType(), c.Meta.GetProtocol(), c.Meta.GetUpstreamEndpoint())
	return ap != nil && ep != nil && ap.AnswerOf(ep.ID) == manifest.AnswerPlugin
}

// --- 13 ---

func answerDeclaredItems(s *suite) []item {
	var out []item
	plugin := false
	for _, at := range s.declared.m.AccountTypes {
		for _, ap := range at.Platforms {
			plugin = plugin || ap.PluginAnswers()
			out = append(out, item{"account type " + at.ID + " on " + ap.Platform, func(t testing.TB) {
				if ap.Answer != manifest.AnswerPassthrough && ap.Answer != manifest.AnswerPlugin {
					t.Errorf("answer is %q: declare \"passthrough\" (the upstream's answer is the declared protocol's, the core hands it on) or \"plugin\" (the plugin writes it)", ap.Answer)
				}
			}})
		}
	}
	return append(out, item{"pluginsdk.Answerer", func(t testing.TB) {
		if _, ok := s.p.Platform.(pluginsdk.Answerer); ok != plugin {
			t.Errorf("the platform implements Answerer: %v; the manifest declares an answer \"plugin\": %v", ok, plugin)
		}
	}})
}

// --- 14 to 20 ---

// answer makes one ExecuteStream of c fed up, at the fixed time.
func (s *suite) answer(t testing.TB, c *Case, up pluginsdktest.Upstream, u upstream) *pluginsdktest.StreamExecution {
	h := s.start(t, c, u)
	ctx, cancel := context.WithTimeout(context.Background(), executeTimeout)
	defer cancel()
	if s.p.FixClock != nil {
		s.p.FixClock(fixedTime)
	}
	return h.ExecuteStream(ctx, s.request(c), up)
}

// whole is up with its bytes in one chunk.
func whole(up pluginsdktest.Upstream) (pluginsdktest.Upstream, []byte) {
	body := bytes.Join(up.Chunks, nil)
	up.Chunks = [][]byte{body}
	return up, body
}

// answeredOK executes c with its successful upstream answer and requires a
// finished, committed answer.
func (s *suite) answeredOK(t testing.TB, c *Case) *pluginsdktest.StreamExecution {
	up, _ := whole(c.Answer.OK)
	ex := s.answer(t, c, up, upstream{})
	switch {
	case ex.Err != nil:
		t.Fatalf("ExecuteStream failed: %v", ex.Err)
	case ex.Failed != nil:
		t.Fatalf("a successful upstream answer was failed: %v", ex.Failed)
	case !ex.Committed || ex.Done == nil:
		t.Fatalf("a successful upstream answer was not answered (committed %v, done %v)", ex.Committed, ex.Done != nil)
	}
	return ex
}

func contentType(stream bool) string {
	if stream {
		return "text/event-stream"
	}
	return "application/json"
}

// builtinProtocol reports whether the suite can read answers of protocol.
func builtinProtocol(protocol string) bool {
	_, ok := irconv.BuiltinOutbound(protocol)
	return ok
}

func checkAnswerProtocol(s *suite, t testing.TB, c *Case) {
	ex := s.answeredOK(t, c)
	stream, protocol := c.Meta.GetStream(), c.Meta.GetProtocol()
	if got := ex.Head.GetContentType(); !strings.HasPrefix(got, contentType(stream)) {
		t.Errorf("the answer's content type is %q, want %s for a%s request", got, contentType(stream), formName(stream))
	}
	if !builtinProtocol(protocol) {
		t.Logf("%s is not a built-in protocol: the suite cannot read its answers", protocol)
		return
	}
	events, err := irtest.CheckStream(protocol, stream, ex.Body)
	if err != nil {
		t.Fatalf("the answer is not a reply of %s: %v\n%s", protocol, err, ex.Body)
	}
	if events[len(events)-1].GetFinish() == nil {
		t.Errorf("the answer to a successful upstream answer ends with an error: %v", events[len(events)-1])
	}
}

// checkAnswerUsage: the host reads the usage from the answer and ignores the
// usage a plugin returns. The usageSource "plugin" branch is for an endpoint
// the host does not serve through Answer today (it takes the waited Execute).
func checkAnswerUsage(s *suite, t testing.TB, c *Case) {
	ex := s.answeredOK(t, c)
	ap, ep, pf := s.declared.route(c.Account.GetType(), c.Meta.GetProtocol(), c.Meta.GetUpstreamEndpoint())
	if ep.PluginUsage() {
		if u := ex.Done.GetUsage().GetTokens(); u.GetInputTokens()+u.GetOutputTokens() == 0 {
			t.Errorf("an endpoint of usageSource \"plugin\" returned no usage (%v)", ex.Done.GetUsage())
		}
		return
	}
	if ex.Done.GetUsage() != nil {
		t.Errorf("the plugin returned usage for an endpoint whose usage the host reads by the rules: return none")
	}
	rules := usageRules(*ap, ep, pf, c.Meta.GetProtocol())
	if tokens := readUsage(rules, c.Meta.GetStream(), ex.Body); tokens == 0 {
		t.Errorf("the manifest's usage rules read no tokens from the answer: the answer must carry the usage where the declared protocol has it\n%s", ex.Body)
	}
}

// failedAttempt requires an execution that failed before the commit point
// with a classification.
func failedAttempt(t testing.TB, ex *pluginsdktest.StreamExecution, what string) *pluginv1.AttemptFailed {
	switch {
	case ex.Committed:
		t.Fatalf("%s was committed: the client got the head of an answer, the host can no longer move to another account\n%s", what, ex.Body)
	case ex.Failed == nil:
		t.Fatalf("%s must fail with pluginsdk.Classified or ClassifiedWithAnswer, got %v", what, ex.Err)
	case ex.Failed.GetClassification() == nil:
		t.Fatalf("%s failed without a classification", what)
	}
	return ex.Failed
}

func checkAnswerUpstreamError(s *suite, t testing.TB, c *Case) {
	up, _ := whole(c.Answer.Error)
	failed := failedAttempt(t, s.answer(t, c, up, upstream{}), fmt.Sprintf("an upstream answer of status %d", up.Status))
	if failed.GetStatus() < 400 {
		t.Errorf("the failure's status is %d: give the client an error status (ClassifiedWithAnswer)", failed.GetStatus())
	}
	body := failed.GetBody()
	switch {
	case !gjson.ValidBytes(body):
		t.Errorf("the failure's body is not JSON: %q", body)
	case builtinProtocol(c.Meta.GetProtocol()) && gjson.GetBytes(body, "error.message").String() == "":
		t.Errorf("the failure's body is not an error of %s (no error.message): %s", c.Meta.GetProtocol(), body)
	}
}

func checkAnswerErrorFirst(s *suite, t testing.TB, c *Case) {
	if c.Answer.ErrorFirst == nil {
		t.Skip("the case has no Answer.ErrorFirst")
	}
	up, _ := whole(*c.Answer.ErrorFirst)
	failedAttempt(t, s.answer(t, c, up, upstream{}), "an upstream answer that starts with an error")
}

func checkAnswerCutUpstream(s *suite, t testing.TB, c *Case) {
	up, body := whole(c.Answer.OK)
	up.Chunks, up.TransportError = [][]byte{body[:len(body)/2]}, "connection reset by peer"
	ex := s.answer(t, c, up, upstream{})
	if !ex.Committed {
		failedAttempt(t, ex, "an upstream answer cut before the commit point")
		return
	}
	stream, protocol := c.Meta.GetStream(), c.Meta.GetProtocol()
	switch {
	case !stream:
		t.Fatalf("a body was committed before the upstream's answer was whole: read the upstream to its end, then commit\n%s", ex.Body)
	case !builtinProtocol(protocol):
		t.Logf("%s is not a built-in protocol: the suite cannot read its answers", protocol)
		return
	}
	events, err := irtest.CheckStream(protocol, stream, ex.Body)
	if err != nil || events[len(events)-1].GetError() == nil {
		t.Errorf("a committed stream whose upstream was cut must end with the error event of %s, so that the client sees the failure (%v; last event %v)\n%s",
			protocol, err, lastEvent(events), ex.Body)
	}
}

func lastEvent(events []*irv1.Event) any {
	if len(events) == 0 {
		return "none"
	}
	return events[len(events)-1]
}

func checkAnswerCancellation(s *suite, t testing.TB, c *Case) {
	up, body := whole(c.Answer.OK)
	up.Chunks = [][]byte{body[:len(body)/2]}
	up.Cancel, up.CancelAt = &pluginv1.ExecCancel{}, 1
	returned := make(chan struct{})
	seen := grpc.ChainStreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if strings.HasSuffix(info.FullMethod, "PlatformService/ExecuteStream") {
			defer close(returned)
		}
		return handler(srv, ss)
	})
	s.answer(t, c, up, upstream{server: []grpc.ServerOption{seen}})
	select {
	case <-returned:
	case <-time.After(cancelWait):
		t.Errorf("ExecuteStream had not returned %s after the host cancelled the call: Answer must stop when its context ends", cancelWait)
	}
}

func checkAnswerAnyCut(s *suite, t testing.TB, c *Case) {
	_, body := whole(c.Answer.OK)
	var first *pluginsdktest.StreamExecution
	for _, cut := range irtest.Cuts(body) {
		up := c.Answer.OK
		up.Chunks = cut.Chunks
		ex := s.answer(t, c, up, upstream{})
		if ex.Err != nil || !ex.Committed {
			t.Fatalf("upstream answer %s: not answered (%v)", cut.Name, ex.Err)
		}
		if first == nil {
			first = ex
			continue
		}
		if !bytes.Equal(first.Body, ex.Body) || first.Head.GetContentType() != ex.Head.GetContentType() {
			t.Fatalf("the answer depends on where the upstream's bytes are cut\n--- whole\n%s\n--- %s\n%s", first.Body, cut.Name, ex.Body)
		}
	}
}
