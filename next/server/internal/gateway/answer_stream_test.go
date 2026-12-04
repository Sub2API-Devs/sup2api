package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The answer a plugin writes (answer_stream.go), with an in-process plugin
// playing the SDK's side of ExecuteStream (fakeanswer_test.go).

// A plugin that hands the upstream's answer on is invisible to the client
// and to the record: the bytes and the usage are those of the same request
// relayed without it.
func TestPluginAnswerEqualsTheRelayedOne(t *testing.T) {
	for _, stream := range []bool{true, false} {
		relayed, answered := newEnv(t), newEnv(t, answeredByPlugin)
		want, got := relayed.messages(body(testModel, stream)), answered.messages(body(testModel, stream))
		require.Equal(t, 200, got.status, string(got.body))
		assert.Equal(t, string(want.body), string(got.body), "stream %v", stream)
		assert.Equal(t, want.header.Get("Content-Type"), got.header.Get("Content-Type"))
		wantRec, rec := relayed.record(), answered.record()
		assert.True(t, rec.Success)
		assert.Equal(t, wantRec.Tokens, rec.Tokens, "usage is read from the plugin's bytes with the declared rules")
		assert.Equal(t, wantRec.Billable, rec.Billable)
	}
}

// A converting route converts the plugin's answer like the upstream's own.
func TestPluginAnswerOnAConvertedRoute(t *testing.T) {
	e := newEnv(t, openAIClients, answeredByPlugin)
	path, input := openAIConversionInput("openai.chat", true)
	r := e.do(path, input, map[string]string{"authorization": "Bearer " + testKey})
	require.Equal(t, 200, r.status, string(r.body))
	assert.Equal(t, 1, strings.Count(string(r.body), "data: [DONE]"), string(r.body))
	rec := e.record()
	assert.True(t, rec.Success)
	assert.Equal(t, "anthropic.messages", rec.UpstreamProtocol)
	assert.EqualValues(t, upOutput, rec.Tokens.Output)
}

// Before the commit point the plugin's failed frame ends the attempt with
// its classification, like an upstream failure: the account takes the
// effect and the request moves on. With no other account the client gets
// the plugin's status and body.
func TestPluginAnswerFailedBeforeTheCommitPoint(t *testing.T) {
	e := newEnv(t, answeredByPlugin)
	e.up.set("acc-1", &upstreamRule{status: 429})
	r := e.messages(body(testModel, true))
	require.Equal(t, 200, r.status, string(r.body))
	rec := e.record()
	assert.EqualValues(t, 2, *rec.AccountID)
	assert.Equal(t, 2, rec.Attempts)
	assert.Equal(t, []int64{1}, e.accounts.cooldowns, "the plugin's classification cooled the account")
	_, ends := e.answering.calls()
	require.Len(t, ends, 2, "one call per attempt")

	e.accounts.groups[testGroup] = []int64{1}
	e.accounts.mu.Lock()
	clear(e.accounts.cooldown)
	e.accounts.mu.Unlock()
	r = e.messages(body(testModel, true))
	assert.Equal(t, 429, r.status, string(r.body))
	assert.Equal(t, "mock status 429", r.json().Get("error.message").String(), string(r.body))
	rec = e.record()
	assert.False(t, rec.Success)
	assert.Equal(t, errTypeUpstream, rec.ErrorType)
}

// A request the client must correct is returned, not retried.
func TestPluginAnswerFailedReturnsToTheClient(t *testing.T) {
	e := newEnv(t, answeredByPlugin)
	e.up.set("acc-1", &upstreamRule{status: 400})
	r := e.messages(body(testModel, false))
	assert.Equal(t, 400, r.status, string(r.body))
	assert.Equal(t, []string{"acc-1"}, e.up.keys(), "no other account was tried")
	assert.Empty(t, e.accounts.cooldowns)
}

// A plugin that fails before the commit point - an error, a frame out of
// order - is not the account: the request moves on and nothing cools down.
func TestPluginAnswerPluginFailureDoesNotBlameTheAccount(t *testing.T) {
	for name, answer := range map[string]func(context.Context, *pluginv1.ExecuteRequest, *fakeUpstreamAnswer, *fakeAnswerWriter) error{
		"crash": func(context.Context, *pluginv1.ExecuteRequest, *fakeUpstreamAnswer, *fakeAnswerWriter) error {
			return errors.New("plugin crashed")
		},
		"data before head": func(_ context.Context, _ *pluginv1.ExecuteRequest, _ *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
			_, err := w.Write([]byte("data: {}\n\n"))
			return err
		},
	} {
		e := newEnv(t, answeredByPlugin)
		e.answering.answer = func(ctx context.Context, in *pluginv1.ExecuteRequest, up *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
			if in.GetAccount().GetId() == 1 {
				return answer(ctx, in, up, w)
			}
			return e.answering.passAnswer(ctx, in, up, w)
		}
		r := e.messages(body(testModel, true))
		require.Equal(t, 200, r.status, "%s: %s", name, r.body)
		rec := e.record()
		assert.EqualValues(t, 2, *rec.AccountID, name)
		assert.Empty(t, e.accounts.cooldowns, name)
		assert.Empty(t, e.accounts.disabled, name)

		e.accounts.groups[testGroup] = []int64{1}
		r = e.messages(body(testModel, true))
		assert.GreaterOrEqual(t, r.status, 500, "%s: %s", name, r.body)
		rec = e.record()
		assert.False(t, rec.Success, name)
		assert.Empty(t, e.accounts.cooldowns, name)
	}
}

// A head without a content type is a frame the plugin got wrong: its
// failure before the commit point, never an answer with an empty one.
func TestPluginAnswerHeadWithoutContentType(t *testing.T) {
	e := newEnv(t, answeredByPlugin)
	e.answering.answer = func(ctx context.Context, in *pluginv1.ExecuteRequest, up *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
		if in.GetAccount().GetId() != 1 {
			return e.answering.passAnswer(ctx, in, up, w)
		}
		if err := w.commit("", nil); err != nil {
			return err
		}
		_, err := io.Copy(w, up.body)
		return err
	}
	r := e.messages(body(testModel, false))
	require.Equal(t, 200, r.status, string(r.body))
	assert.NotEmpty(t, r.header.Get("Content-Type"))
	assert.EqualValues(t, 2, *e.record().AccountID, "the request moved to another account")
	assert.Empty(t, e.accounts.cooldowns, "the plugin's failure is not the account's")
}

// A plugin that gives its verdict once the client has left: the attempt is
// the client's cancellation, the request moves to no other account and the
// account is not cooled.
func TestPluginAnswerFailedAfterTheClientLeft(t *testing.T) {
	e := newEnv(t, answeredByPlugin)
	e.up.set("acc-1", &upstreamRule{status: 429})
	answered := make(chan struct{})
	var once sync.Once
	e.answering.answer = func(ctx context.Context, in *pluginv1.ExecuteRequest, up *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
		// A second call is a request that moved on: the assertions below
		// say so.
		once.Do(func() { close(answered) })
		<-ctx.Done()
		return e.answering.passAnswer(context.WithoutCancel(ctx), in, up, w)
	}
	raw, _ := json.Marshal(body(testModel, false))
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+"/v1/messages", bytes.NewReader(raw))
	req.Header.Set("x-api-key", testKey)
	left := make(chan struct{})
	go func() {
		defer close(left)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-answered
	hangUp()
	<-left
	rec := e.record()
	assert.Equal(t, errTypeClientCanceled, rec.ErrorType)
	assert.Equal(t, []string{"acc-1"}, e.up.keys(), "no other account was tried")
	assert.Empty(t, e.accounts.cooldowns, "a client leaving says nothing about the account")
}

// The verdict itself is skipped for a client that left, whatever it says.
func TestPluginAnswerFailedSkipsACanceledAttempt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a := &answerExchange{x: &execution{c: &call{}}}
	res := a.failed(ctx, &pluginv1.AttemptFailed{Status: 429, Classification: &pluginv1.ClassifyErrorResponse{
		Action: pluginv1.ClassifyErrorResponse_ACTION_FAILOVER, AccountEffect: pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN}}, nil, "")
	assert.Equal(t, attemptCanceled, res.kind)
}

// After the commit point the client has part of an answer: a plugin that
// breaks then ends the stream, the request is recorded as the plugin's
// failure and the account is left alone.
func TestPluginAnswerBreaksAfterTheCommitPoint(t *testing.T) {
	e := newEnv(t, answeredByPlugin)
	e.answering.answer = func(_ context.Context, _ *pluginv1.ExecuteRequest, up *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
		if err := w.commit("text/event-stream", nil); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3}}}\n\n"); err != nil {
			return err
		}
		return errors.New("plugin crashed")
	}
	r := e.messages(body(testModel, true))
	require.Equal(t, 200, r.status)
	assert.Contains(t, string(r.body), "event: message_start")
	rec := e.record()
	assert.False(t, rec.Success)
	assert.Equal(t, errTypePluginUnavailable, rec.ErrorType)
	assert.Contains(t, rec.ErrorMessage, "plugin answer interrupted")
	assert.Equal(t, 1, rec.Attempts, "nothing is retried once bytes reached the client")
	assert.Empty(t, e.accounts.cooldowns)
}

// An upstream that breaks in mid-answer is the plugin's to report: it is
// fed the transport error and ends the answer in the declared protocol.
func TestPluginAnswerUpstreamBreaksInMidAnswer(t *testing.T) {
	e := newEnv(t, answeredByPlugin)
	e.up.set("acc-1", &upstreamRule{breakStream: true})
	r := e.messages(body(testModel, true))
	require.Equal(t, 200, r.status)
	assert.Contains(t, string(r.body), "event: message_start")
	assert.Contains(t, string(r.body), "event: error\n", "the plugin wrote the error event")
	rec := e.record()
	assert.False(t, rec.Success)
	assert.Equal(t, errTypeUpstream, rec.ErrorType)
	assert.Equal(t, reportedPrompt, promptSide(rec.Tokens))
}

// The administrator's upstream timeouts cut the upstream exchange alone;
// the plugin learns which one and still ends its answer.
func TestPluginAnswerUpstreamIdleTimeoutIsFedToThePlugin(t *testing.T) {
	e, hold := holdingEnv(t, core.DisconnectPrecharge, answeredByPlugin,
		withEnvironment(core.EnvironmentValues{core.EnvVarStreamingIdleTimeoutSeconds: 1}, nil))
	defer close(hold)
	r := e.messages(body(testModel, true))
	require.Equal(t, 200, r.status)
	assert.Contains(t, string(r.body), errStreamIdleTimeout.Error(), "the transport error names the timeout: %s", r.body)
	rec := e.record()
	assert.False(t, rec.Success)
	assert.Equal(t, errTypeUpstream, rec.ErrorType)
}

// An exchange that fails before any answer leaves the plugin nothing to
// turn into one: without its verdict the core's default applies, and the
// request moves on.
func TestPluginAnswerUpstreamUnreachable(t *testing.T) {
	e := newEnv(t, answeredByPlugin)
	e.plat.urlFor = func(acct *pluginv1.Account) string {
		if acct.GetId() == 1 {
			return "http://127.0.0.1:1"
		}
		return e.up.srv.URL
	}
	r := e.messages(body(testModel, false))
	require.Equal(t, 200, r.status, string(r.body))
	assert.EqualValues(t, 2, *e.record().AccountID)
}

// Under "continue" the plugin is told the client left and goes on: the
// answer is read to its end and billed what it reports.
func TestPluginAnswerClientLeavesAndIsReadOn(t *testing.T) {
	e, hold := holdingEnv(t, core.DisconnectContinue, answeredByPlugin)
	hangUpAfterStart(t, e)
	awaitUpstreamKept(t, e)
	require.Eventually(t, func() bool {
		cancels, _ := e.answering.calls()
		return len(cancels) == 1 && cancels[0].GetKeepReading() && cancels[0].GetReason() == pluginv1.ExecCancel_REASON_CLIENT_GONE
	}, 5*time.Second, 10*time.Millisecond, "the plugin was told the client left an answer that is read on")
	close(hold)
	wantReadOnBilledReported(t, e.record())
	_, ends := e.answering.calls()
	require.Len(t, ends, 1)
	assert.NoError(t, ends[0], "the plugin's call ran to its end")
}

// Under "precharge" nobody reads on: the upstream exchange and the plugin's
// call end at once.
func TestPluginAnswerClientLeavesAndIsCut(t *testing.T) {
	e, hold := holdingEnv(t, core.DisconnectPrecharge, answeredByPlugin)
	defer close(hold)
	hangUpAfterStart(t, e)
	awaitUpstreamCanceled(t, e, "when the client left")
	wantPrechargeWithReportedPrompt(t, e.record())
	cancels, ends := e.answering.calls()
	require.Len(t, ends, 1)
	// The plugin's call is cancelled, unless it answered the cut upstream
	// exchange first and returned on its own.
	if ends[0] != nil {
		assert.ErrorIs(t, ends[0], context.Canceled, "the plugin's call was cancelled")
	}
	for _, c := range cancels {
		assert.False(t, c.GetKeepReading())
	}
	assert.Empty(t, e.accounts.cooldowns, "a client leaving says nothing about the account")
}

// plugin_answer_idle_timeout_ms: a plugin that sends nothing while the core
// waits for it is the plugin's failure before the commit point (another
// account, nothing cooled) and an interrupted answer after it.
func TestPluginAnswerIdleLimit(t *testing.T) {
	limited := func(e *env) {
		gw := noQueueSettings()
		gw.PluginAnswerIdleTimeoutMs = 150
		e.setSettings(gw, StickySettings{})
	}
	hang := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}

	e := newEnv(t, answeredByPlugin)
	limited(e)
	e.answering.answer = func(ctx context.Context, in *pluginv1.ExecuteRequest, up *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
		if in.GetAccount().GetId() == 1 {
			return hang(ctx)
		}
		return e.answering.passAnswer(ctx, in, up, w)
	}
	r := e.messages(body(testModel, true))
	require.Equal(t, 200, r.status, string(r.body))
	assert.EqualValues(t, 2, *e.record().AccountID)
	assert.Empty(t, e.accounts.cooldowns)

	e = newEnv(t, answeredByPlugin)
	limited(e)
	e.answering.answer = func(ctx context.Context, _ *pluginv1.ExecuteRequest, _ *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
		if err := w.commit("text/event-stream", nil); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "event: ping\ndata: {\"type\":\"ping\"}\n\n"); err != nil {
			return err
		}
		return hang(ctx)
	}
	r = e.messages(body(testModel, true))
	require.Equal(t, 200, r.status)
	rec := e.record()
	assert.False(t, rec.Success)
	assert.Equal(t, errTypePluginUnavailable, rec.ErrorType)
	assert.Contains(t, rec.ErrorMessage, "plugin_answer_idle_timeout_ms")
	assert.Empty(t, e.accounts.cooldowns)
}

// Without the limit nothing times the plugin: a slow one is waited for.
func TestPluginAnswerHasNoTimeLimitByDefault(t *testing.T) {
	e := newEnv(t, answeredByPlugin)
	e.answering.answer = func(ctx context.Context, in *pluginv1.ExecuteRequest, up *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
		time.Sleep(300 * time.Millisecond)
		return e.answering.passAnswer(ctx, in, up, w)
	}
	r := e.messages(body(testModel, false))
	require.Equal(t, 200, r.status, string(r.body))
	assert.True(t, e.record().Success)
}

// Of the headers a plugin sets on its answer only those its manifest lists
// reach the client.
func TestPluginAnswerHeadersAreTheListedOnes(t *testing.T) {
	e := newEnv(t, answeredByPlugin, func(e *env) {
		e.gen.accountTypes[0].Type.Platforms[0].AnswerHeaders = []string{"x-plugin-trace"}
	})
	e.answering.answer = func(_ context.Context, _ *pluginv1.ExecuteRequest, up *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
		if err := w.commit("application/json", map[string]string{"x-plugin-trace": "t-1", "set-cookie": "a=b"}); err != nil {
			return err
		}
		_, err := io.Copy(w, up.body)
		return err
	}
	r := e.messages(body(testModel, false))
	require.Equal(t, 200, r.status, string(r.body))
	assert.Equal(t, "t-1", r.header.Get("x-plugin-trace"))
	assert.Empty(t, r.header.Get("set-cookie"))
}

// What the plugin states with done is recorded; usage it reports on an
// endpoint the host reads is not taken.
func TestPluginAnswerDoneIsRecorded(t *testing.T) {
	e := newEnv(t, answeredByPlugin)
	e.answering.answer = func(ctx context.Context, in *pluginv1.ExecuteRequest, up *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
		w.upstreamModel = "the-model-that-ran"
		return e.answering.passAnswer(ctx, in, up, w)
	}
	r := e.messages(body(testModel, false))
	require.Equal(t, 200, r.status, string(r.body))
	rec := e.record()
	assert.Equal(t, "the-model-that-ran", rec.UpstreamModel)
	assert.EqualValues(t, upOutput, rec.Tokens.Output)
}

// An answer that holds no usage is unreported, as a relayed one.
func TestPluginAnswerWithoutUsageIsUnreported(t *testing.T) {
	logs := captureWarnings(t)
	e := newEnv(t, answeredByPlugin)
	e.answering.answer = func(_ context.Context, _ *pluginv1.ExecuteRequest, _ *fakeUpstreamAnswer, w *fakeAnswerWriter) error {
		if err := w.commit("application/json", nil); err != nil {
			return err
		}
		_, err := fmt.Fprint(w, `{"type":"message","content":[{"type":"text","text":"hi"}]}`)
		return err
	}
	r := e.messages(body(testModel, false))
	require.Equal(t, 200, r.status, string(r.body))
	rec := e.record()
	assert.Equal(t, core.UsageErrorUnreported, rec.ErrorType)
	assert.False(t, rec.Billable)
	// The operator is told whose answer it was: the plugin's to fix.
	warned := logs.String()
	assert.Contains(t, warned, "the answer a plugin wrote holds no usage the declared protocol's rules can read")
	assert.Contains(t, warned, "protocol=anthropic.messages")
	assert.Contains(t, warned, "answer_bytes=58")
}

// The answer of a route converting through the IR is cut for what cut it,
// not for the error event its relay closed the client's stream with: the
// record of an upstream that went idle names the timeout.
func TestConvertedStreamCutNamesItsCause(t *testing.T) {
	e := newEnv(t, openAIClients, withEnvironment(core.EnvironmentValues{core.EnvVarStreamingIdleTimeoutSeconds: 1}, nil))
	hold := make(chan struct{})
	defer close(hold)
	e.up.set("acc-1", &upstreamRule{holdInContent: hold})
	path, input := openAIConversionInput("openai.chat", true)
	r := e.do(path, input, map[string]string{"authorization": "Bearer " + testKey})
	require.Contains(t, string(r.body), `"content":"first"`)
	rec := e.record()
	assert.Equal(t, 1, rec.Attempts, "content was out: nothing is retried")
	assert.False(t, rec.Success)
	assert.Equal(t, errTypeUpstream, rec.ErrorType)
	assert.True(t, strings.Contains(rec.ErrorMessage, errStreamIdleTimeout.Error()), rec.ErrorMessage)
}
