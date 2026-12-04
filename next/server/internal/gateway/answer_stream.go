package gateway

// The answer a plugin writes (ARCHITECTURE 6.6, CONTRACTS §151): an account
// type whose upstream does not answer in the protocol it declares (manifest
// answer "plugin") is served through PlatformService.ExecuteStream, one
// stream per attempt. The plugin sends the final upstream request; the core
// checks and sends it exactly like a relay's (send) and feeds the upstream's
// answer back as it reads it, uninterpreted, an error answer included; the
// plugin writes the answer in the declared protocol, which enters the reply
// pipeline as an answer like the upstream's own (answer.go).
//
//   - The commit point is the plugin's head frame. Before it the plugin may
//     end the attempt with failed and its classification, applied like the
//     classification of an upstream failure: the exchange is cut at once
//     and the request moves to another account. A stream that breaks before
//     it (a crash, an error, a frame out of order, the idle limit) is the
//     plugin's failure, never the account's.
//   - After it the answer goes the pipeline's way: usage is read from the
//     plugin's bytes with the declared protocol's rules, the head of a
//     converted answer is still held, and a stream that breaks ends the
//     client's as an interrupted one.
//   - Two contexts. The upstream exchange is cut by the administrator's
//     upstream timeouts alone, which the plugin learns as a transport error
//     and answers in the protocol. The plugin's call is ended by the
//     attempt's end, by a client that left an answer nobody reads on for
//     (the disconnect policy, disconnect.go) and by the idle limit; a client
//     that left an answer being read on for its usage is only announced
//     (cancel, keep_reading).
//   - No buffer: a frame is taken from the plugin when the pipeline reads,
//     and from the upstream when the plugin took the one before, so a slow
//     client slows the plugin and the upstream through the stream's flow
//     control alone.
//   - Nothing times the plugin unless the administrator set
//     plugin_answer_idle_timeout_ms: the longest the plugin may send no
//     frame while the core waits for its next one.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/pluginanswer"
)

// answerExchange is one ExecuteStream call: the attempt of an account type
// whose plugin writes the answer.
type answerExchange struct {
	x *execution
	// ctx is the plugin's call; cancel ends it, with the cause.
	ctx    context.Context
	cancel context.CancelCauseFunc
	// unwatch ends the watch of the client that covers the call until the
	// upstream request is sent.
	unwatch func() bool
	// s is the stream, from the moment the plugin serves it; it is the body
	// of the plugin's answer.
	s *pluginanswer.Session
	// written meters the plugin's answer as the pipeline reads it.
	written *meter
}

// pluginAnswerError is the failure of the plugin writing an answer, never
// the account's.
type pluginAnswerError = pluginanswer.Error

// answersByPlugin reports whether the attempts of route rt go through
// ExecuteStream: the type's plugin writes the answer of the endpoint, and
// the request is neither of the forms that wait in Execute (an endpoint
// whose usage the plugin reads, a task submission).
//
// A WebSocket turn never comes here: it asks the plugin for its relay with
// Execute directly (wsSession.executeTurn) and relays the upstream's frames,
// and a manifest may not declare answer "plugin" for a WebSocket endpoint
// (sdk/manifest/check answer_websocket), so no route of one has it.
func (c *call) answersByPlugin(rt *typeRoute) bool {
	return rt.answer == manifest.AnswerPlugin && !rt.pluginUsage && !c.ep.TaskSubmit()
}

// executeStream runs the attempt through the plugin's ExecuteStream.
func (x *execution) executeStream(ctx context.Context, upModel string, n int) attemptResult {
	c := x.c
	plugin, ok := x.rt.binding.Client.(core.AnswerPlugin)
	if !ok {
		return x.pluginFailed(ctx, errors.New("the plugin's runtime does not serve ExecuteStream"))
	}
	sctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancel(nil)
	a := &answerExchange{x: x, ctx: sctx, cancel: cancel}
	// Until the upstream request is sent the client leaving ends the call;
	// from then on the watcher of the exchange decides (abort).
	a.unwatch = context.AfterFunc(ctx, func() { cancel(context.Canceled) })
	defer a.unwatch()
	x.answering = a
	// What is converted outside the upstream exchange - the error body of a
	// verdict given before the upstream request - is converted under the
	// plugin's call; inside it, under the exchange's reply (send).
	c.replying = sctx
	defer func() { c.replying = nil }()
	var res *attemptResult
	err := plugin.ExecuteStream(sctx, x.request(upModel, n), core.ExecutionClient{Check: x.check, Fetch: x.fetch}, func(s core.AnswerStream) {
		a.s = pluginanswer.New(sctx, cancel, s, c.gw.pluginAnswerIdle())
		r := a.run(ctx)
		res = &r
	})
	if res == nil {
		return a.broken(ctx, err)
	}
	return *res
}

// run drives the stream from the plugin's first frame: its upstream
// request, or the failure of building one.
func (a *answerExchange) run(ctx context.Context) attemptResult {
	f, err := a.s.Recv()
	if err != nil {
		return a.broken(ctx, err)
	}
	switch k := f.GetKind().(type) {
	case *pluginv1.ExecPluginFrame_Upstream:
		return a.x.c.send(ctx, a.x, k.Upstream)
	case *pluginv1.ExecPluginFrame_Failed:
		return a.failed(ctx, k.Failed, nil, "")
	}
	return a.broken(ctx, pluginanswer.OutOfOrder(f, "before its upstream request"))
}

// broken ends an attempt whose plugin gave no answer and no verdict: the
// client left, the core refused the upstream request, or the plugin failed
// - which is never the account's failure (pluginFailed).
func (a *answerExchange) broken(ctx context.Context, err error) attemptResult {
	x := a.x
	switch {
	case ctx.Err() != nil:
		return attemptResult{kind: attemptCanceled, err: canceledErr()}
	case x.refused != nil:
		return attemptResult{kind: attemptFailover, err: x.refused}
	case err == nil:
		err = errors.New("ExecuteStream ended without an answer")
	}
	return x.pluginFailed(ctx, err)
}

// abort is what cuts the exchange for the watcher of the client (send): the
// upstream request and the plugin's call together, the plugin told why on
// the way out. An upstream timeout cuts the upstream alone (ucancel), and
// the plugin answers the transport error it is fed.
func (a *answerExchange) abort(ucancel context.CancelCauseFunc) context.CancelCauseFunc {
	a.unwatch()
	return func(cause error) {
		ucancel(cause)
		reason := pluginv1.ExecCancel_REASON_CLIENT_GONE
		if errors.Is(cause, errServerClosing) {
			reason = pluginv1.ExecCancel_REASON_DRAIN
		}
		a.announce(reason, false, func() { a.cancel(cause) })
	}
}

// clientKept tells the plugin that the client left an answer the core reads
// on for its usage: nothing changes for the plugin.
func (a *answerExchange) clientKept() {
	a.announce(pluginv1.ExecCancel_REASON_CLIENT_GONE, true, func() {})
}

// announce sends a cancel frame without holding its caller up (a Send waits
// for the frames before it), then runs then.
func (a *answerExchange) announce(reason pluginv1.ExecCancel_Reason, keep bool, then func()) {
	if a.s == nil {
		then()
		return
	}
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		a.s.Cancel(reason, keep)
	}()
	if keep {
		return
	}
	// A plugin that is not reading must not delay the end of its call.
	go func() {
		select {
		case <-sent:
		case <-time.After(cancelFrameGrace):
		}
		then()
	}()
}

// cancelFrameGrace is how long the end of the plugin's call waits for its
// cancel frame to be written.
const cancelFrameGrace = 100 * time.Millisecond

// exchange takes over from send once the upstream answered (resp) or the
// exchange failed in transport (resp nil): the answer is fed to the plugin
// and the plugin's answer delivered. ucancel cuts the upstream exchange.
func (a *answerExchange) exchange(ctx, uctx context.Context, ucancel context.CancelCauseFunc, resp *http.Response, transportErr string) (res attemptResult) {
	var up *meter
	if resp != nil {
		up = &meter{ReadCloser: resp.Body, sum: sha256.New()}
		resp.Body = up
	}
	fed := make(chan struct{})
	go func() {
		defer close(fed)
		a.s.Feed(resp, transportErr, func(err error) string { return exchangeError(uctx, err) })
	}()
	// Whatever ends the attempt ends the exchange and the plugin's call; the
	// feed is joined, so nothing reads the upstream once send returned.
	defer func() {
		ucancel(nil)
		a.cancel(nil)
		<-fed
		a.trace(res, resp, up)
	}()
	f, err := a.s.Recv()
	if err != nil {
		return a.broken(ctx, err)
	}
	switch k := f.GetKind().(type) {
	case *pluginv1.ExecPluginFrame_Head:
		ans, err := a.answer(k.Head, resp)
		if err != nil {
			return a.broken(ctx, err)
		}
		return a.settle(ctx, a.x.c.deliver(ctx, a.ctx, a.x, ans))
	case *pluginv1.ExecPluginFrame_Failed:
		// The exchange is over with the verdict: nothing of the upstream is
		// read while the account's recovery or classification runs.
		ucancel(nil)
		return a.failed(ctx, k.Failed, resp, transportErr)
	}
	return a.broken(ctx, pluginanswer.OutOfOrder(f, "before the head of its answer"))
}

// exchangeError names what broke an upstream exchange: the timeout that cut
// it, else the transport's error.
func exchangeError(uctx context.Context, err error) string {
	if cause := context.Cause(uctx); errors.Is(cause, errRelayTimeout) || errors.Is(cause, errHeaderTimeout) ||
		errors.Is(cause, errStreamIdleTimeout) || errors.Is(cause, errExecutionAborted) {
		return cause.Error()
	}
	return err.Error()
}

// answer is the plugin's answer from its head on: an answer of the declared
// protocol like the upstream's own. The headers the core relays or reads
// are the upstream's; of the plugin's, only the names its manifest lists
// reach the client (answerHeaders).
func (a *answerExchange) answer(head *pluginv1.AnswerHead, resp *http.Response) (*answer, error) {
	if s := head.GetStatus(); s < 200 || s > 299 {
		return nil, &pluginAnswerError{Err: fmt.Errorf("the head of an answer has a 2xx status, not %d", s)}
	}
	contentType := head.GetContentType()
	if contentType == "" {
		return nil, &pluginAnswerError{Err: errors.New("the head of an answer names no content type")}
	}
	h := http.Header{}
	if resp != nil {
		h = resp.Header.Clone()
	}
	for _, name := range []string{"Content-Length", "Content-Encoding"} {
		h.Del(name)
	}
	h.Set("Content-Type", contentType)
	a.written = &meter{ReadCloser: a.s}
	ans := &answer{Status: int(head.GetStatus()), Header: h, Body: a.written, Source: answerPlugin, ctx: a.ctx}
	for name, value := range head.GetHeaders() {
		if !a.x.rt.answerHeaders[strings.ToLower(name)] {
			continue
		}
		if ans.Extra == nil {
			ans.Extra = http.Header{}
		}
		ans.Extra.Set(name, value)
	}
	return ans, nil
}

// trace records, on a request the plugin's answer served (res), that the
// plugin wrote it and what the core read of the upstream's answer it was
// written from (core.AnswerTrace): the size and digest of the body fed to
// the plugin, next to the size of the plugin's answer. It runs once the
// feed has ended, so the figures are final.
func (a *answerExchange) trace(res attemptResult, resp *http.Response, up *meter) {
	rec := a.x.c.rec
	if res.kind != attemptDone || rec == nil || a.written == nil {
		return
	}
	t := &core.AnswerTrace{Source: core.AnswerSourcePlugin, AnswerBytes: a.written.n}
	if resp != nil {
		t.UpstreamStatus, t.UpstreamBytes = resp.StatusCode, up.n
		t.UpstreamSHA256 = hex.EncodeToString(up.sum.Sum(nil))
	}
	rec.Answer = t
}

// failure is why the plugin's answer broke, nil while it has not.
func (a *answerExchange) failure() error {
	if a == nil || a.s == nil {
		return nil
	}
	return a.s.Err()
}

// failed applies the verdict the plugin gave before the commit point, like
// the classification of an upstream failure: the account's effect, another
// account or the reply. What the client gets when none is left is the
// plugin's status and body, in the declared protocol - an upstream error
// answer to everything after this point. Without a classification the
// core's default for the upstream's status stands. resp is the upstream's
// answer, nil when there was none. A client that left gets none of it: the
// verdict of an attempt nobody waits for moves no request and touches no
// account.
func (a *answerExchange) failed(ctx context.Context, f *pluginv1.AttemptFailed, resp *http.Response, transportErr string) attemptResult {
	x, c := a.x, a.x.c
	if ctx.Err() != nil {
		return attemptResult{kind: attemptCanceled, err: canceledErr()}
	}
	status, header := int(f.GetStatus()), http.Header{}
	if resp != nil {
		header = jsonHeader(resp.Header)
		if status == 0 {
			status = resp.StatusCode
		}
	}
	body := f.GetBody()
	if status == 0 && transportErr == "" {
		transportErr = "upstream request failed before an answer"
	}
	if c.recoverUnauthorized(ctx, x.rt, x.acct, status) || c.retryRejectedSignature(ctx, x.rt, x.acct, status, body) {
		return attemptResult{kind: attemptRecovered}
	}
	cls := f.GetClassification()
	if cls == nil {
		cls = defaultClassification(status)
	}
	res := c.applyClassification(ctx, x.rt, x.acct, status, header, body, transportErr, cls)
	if len(body) > 0 {
		c.preserveHTTPError(res.err, status, header, &upstreamErrorBody{prefix: body}, x.rt)
	}
	return res
}

// settle ends an attempt whose answer was delivered (res): what the plugin
// stated with done is recorded, and a request served whose answer holds no
// usage is unreported, as a relay's (sendParked).
func (a *answerExchange) settle(ctx context.Context, res attemptResult) attemptResult {
	x, c := a.x, a.x.c
	if res.kind != attemptDone {
		return res
	}
	if d := a.s.Done(); d != nil {
		if m := d.GetUpstreamModel(); m != "" && m != c.model {
			c.rec.UpstreamModel = m
		}
		if detail := d.GetDetailJson(); len(detail) > 0 {
			c.rec.PluginDetail = pluginDetail(ctx, c.rid, x.rt.binding.Plugin.Key, string(detail))
		}
		if d.GetUsage() != nil {
			// Only an endpoint whose usage the plugin reads takes the
			// plugin's numbers, and those wait in Execute: here the answer
			// was read with the declared rules, which stand.
			slog.WarnContext(ctx, "gateway: plugin reported usage on an endpoint the host reads, ignored", "request_id", c.rid,
				"plugin", x.rt.binding.Plugin.Key, "account", x.acc.ID)
		}
	}
	why := c.readingEmpty()
	if why != nil {
		// The usage billed is whatever the declared protocol's rules read
		// from the plugin's bytes: an answer they read nothing from is the
		// plugin's to fix, whatever the upstream reported.
		slog.WarnContext(ctx, "gateway: the answer a plugin wrote holds no usage the declared protocol's rules can read",
			"request_id", c.rid, "plugin", x.rt.binding.Plugin.Key, "account", x.acc.ID, "account_type", c.rec.AccountType,
			"protocol", x.rt.upstream, "stream", c.stream, "answer_bytes", a.written.n)
	}
	c.endUnreported(ctx, x.acc.ID, why)
	return res
}

// nameSet is the set of the lower-cased names.
func nameSet(names []string) map[string]bool {
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[strings.ToLower(n)] = true
	}
	return set
}
