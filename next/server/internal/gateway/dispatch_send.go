package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"

	"github.com/Sub2API-Devs/sup2api/next/sdk/observation"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
)

// send makes the request the plugin relayed for x: after Execute returned,
// or inside the plugin's call for a relay that waits (x.waited).
func (c *call) send(ctx context.Context, x *execution, req *pluginv1.UpstreamRequest) attemptResult {
	rt, acc := x.rt, x.acc
	if m := req.GetUpstreamModel(); m != "" {
		c.rec.UpstreamModel = m
	}
	target, refused := x.targetOf(ctx, req)
	if refused != nil {
		return attemptResult{kind: attemptFailover, err: refused}
	}
	client := x.egress.Client

	// The upstream request does not hang off ctx: when the client goes the
	// watcher cancels it - at once, or not at all when the answer is being
	// read to its end for billing, within the timeouts below
	// (disconnect.go). A relay that waits is kept alike; the plugin giving
	// up its call cuts the exchange as an upstream interruption, never as a
	// hang-up. Task submissions settle on their own and are never kept.
	// The cause names what cut the request (forward records it).
	uctx, ucancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer ucancel(nil)
	// The reply is converted until the attempt ends, or nobody is left to
	// read it: a timeout that cuts the exchange leaves the conversion its
	// stream, so the client's protocol still gets its error event.
	rctx, rcancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer rcancel(nil)
	c.drain = x.watchClient(ctx, func(cause error) {
		ucancel(cause)
		rcancel(cause)
	})
	defer c.drain.stop()
	defer func(outer context.Context) { c.replying = outer }(c.replying)
	c.replying = rctx
	if w := x.waited; w != nil {
		stop := context.AfterFunc(w.ctx, func() { ucancel(errExecutionAborted) })
		defer stop()
	}
	hreq, err := c.upstreamRequest(uctx, req, target, acc, rt)
	if err != nil {
		return attemptResult{kind: attemptFailover, err: fromCore(core.ErrInternal.WithCause(err), errTypeInternal)}
	}
	if c.ep.TaskSubmit() {
		if err := c.beginTask(ctx); err != nil {
			return attemptResult{kind: attemptReturn, err: fromCore(core.ErrUnavailable.WithMessage("task registration unavailable").WithCause(err), errTypeInternal)}
		}
	}

	forced := c.forcesStream(rt)
	headerWait, total := c.upstreamTimeouts(c.stream || forced)
	// The relay timeout covers the upstream exchange, not the local
	// preparation above, so it starts with the header timer.
	if total > 0 {
		relayTimer := time.AfterFunc(total, func() { ucancel(errRelayTimeout) })
		defer relayTimer.Stop()
	}
	timer := time.AfterFunc(headerWait, func() { ucancel(errHeaderTimeout) })
	var requestWritten atomic.Bool
	if c.failurePolicy != nil {
		hreq = hreq.WithContext(httptrace.WithClientTrace(hreq.Context(), &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { requestWritten.Store(true) }}))
	}
	resp, err := execfetch.NoRedirects(client).Do(hreq)
	timer.Stop()
	if err != nil {
		if c.failurePolicy != nil {
			c.failureState.unsafeTransport = requestWritten.Load()
		}
		if c.ep.TaskSubmit() {
			return c.taskFailure(ctx, "task submission outcome is uncertain", err)
		}
		if ctx.Err() != nil {
			return attemptResult{kind: attemptCanceled, err: canceledErr()}
		}
		if errors.Is(err, core.ErrUpstreamTransportLocal) {
			// The transport bridge refused before sending (its limits, its
			// shared state): another account, the account not blamed, and
			// the plugin not asked (CONTRACTS §157.9).
			return localTransportFailure(ctx, c, acc.ID, err)
		}
		msg := exchangeError(uctx, err)
		if a := x.answering; a != nil {
			return a.exchange(ctx, uctx, ucancel, nil, msg)
		}
		return c.classifyUpstream(ctx, x, 0, nil, nil, msg)
	}
	if c.stream || forced {
		resp.Body = newIdleBody(resp.Body, c.streamIdle(), ucancel)
	}
	defer resp.Body.Close()
	if c.g.d.Observations != nil {
		rec := *c.rec
		rec.StatusCode = resp.StatusCode
		c.observeRequest(observation.ResponseStarted, &rec)
	}
	c.g.observeQuota(rt, acc.ID, resp.StatusCode, resp.Header)
	c.g.recordBoundHeaders(ctx, rt, acc.ID, resp.Header)

	if a := x.answering; a != nil {
		// The plugin writes the answer, of an upstream error too.
		return a.exchange(ctx, uctx, ucancel, resp, "")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, readErr := c.readUpstreamError(resp.Body)
		if readErr != nil {
			if ctx.Err() != nil {
				return attemptResult{kind: attemptCanceled, err: canceledErr()}
			}
			return attemptResult{kind: attemptReturn, err: &gwError{Status: http.StatusBadGateway, Code: "upstream_response_incomplete",
				RecordType: errTypeUpstream, Message: "Could not read the complete upstream error response"}}
		}
		return c.upstreamFailure(ctx, x, resp.StatusCode, resp.Header, body)
	}
	return c.deliver(ctx, uctx, x, passthroughAnswer(resp))
}

// deliver takes an answer of the account type's protocol to the client, the
// upstream's or the plugin's alike (the reply pipeline, answer.go): the
// stages that may still end the attempt for another account, then forward.
// xctx is the context of the exchange producing the answer.
func (c *call) deliver(ctx, xctx context.Context, x *execution, ans *answer) attemptResult {
	rt, uctx := x.rt, xctx
	forced := c.forcesStream(rt)
	if c.stream || forced {
		ans.sniffEventStream()
	}
	switch {
	case forced:
		if res, failed := c.collectStreamOnly(ctx, uctx, x, ans); failed {
			return res
		}
	case c.answersInForm():
		// The answer takes the form the client asked for, whatever form
		// the upstream answered in (formfit.go).
		if res, failed := c.fitAnswerForm(ctx, uctx, x, ans); failed {
			return res
		}
	}
	if res, failed := c.holdStreamHead(ctx, uctx, x, ans); failed {
		return res
	}
	if res, failed := c.holdConvertedHead(ctx, uctx, x, ans); failed {
		return res
	}
	c.hookFieldCache = nil // no more hooks: not kept while the answer streams
	if w := x.waited; w != nil {
		return w.answer(ctx, ans)
	}
	return c.forward(ctx, rt, x.acct, ans, x.body, nil)
}

// classifyUpstream decides what an upstream failure of x means: the
// plugin's ClassifyError now, or for a relay that waits the plugin's
// classification in Execute's return value (waitedRelay.fail).
func (c *call) classifyUpstream(ctx context.Context, x *execution, status int, header http.Header, body []byte, transportErr string) attemptResult {
	if err := x.answering.failure(); err != nil && status == 0 {
		// The answer that broke was the plugin's, not the upstream's.
		return x.pluginFailed(ctx, err)
	}
	if w := x.waited; w != nil {
		return w.fail(status, header, body, transportErr)
	}
	return c.classify(ctx, x.rt, x.acct, status, header, body, transportErr)
}

// upstreamFailure classifies an upstream error answer - an HTTP error status,
// or the error event of a stream-only upstream (CONTRACTS §83) - and keeps
// its body for the client.
func (c *call) upstreamFailure(ctx context.Context, x *execution, status int, header http.Header, body *upstreamErrorBody) attemptResult {
	raw := body.prefix
	ct := header.Get("Content-Type")
	if status >= 500 {
		// A server error names no cause in the usage log; who answered
		// (a proxy on the way or the upstream itself) is in these.
		slog.WarnContext(ctx, "gateway: upstream server error", "request_id", c.rid, "plugin", x.rt.binding.Plugin.Key,
			"account", x.acc.ID, "status", status, "content_type", ct, "server", header.Get("Server"),
			"upstream_request_id", header.Get("Request-Id"), "body", truncateUTF8(string(raw), 300))
	}
	if w := x.waited; w != nil {
		w.errorBody = body
	}
	res := c.classifyUpstream(ctx, x, status, header, raw, "")
	if c.ep.TaskSubmit() {
		c.recordTaskFailure(ctx, status, raw, "upstream rejected task submission")
		res.kind = attemptReturn
	}
	c.preserveHTTPError(res.err, status, header, body, x.rt)
	return res
}

// observeQuota hands the response headers to the quota observer when the
// account type declares quota headers (CONTRACTS §44). The observer reads a
// few headers and queues the write; types without the declaration (API keys)
// cost one nil check.
func (g *Gateway) observeQuota(rt *typeRoute, accountID int64, status int, h http.Header) {
	if g.d.Quota == nil || rt == nil {
		return
	}
	if q := rt.binding.Type.Quota; q != nil && len(q.Headers) > 0 {
		g.d.Quota.ObserveQuotaHeaders(accountID, q.Headers, status, h)
	}
}

// unlessLeft is e, why no account was chosen, or that the client left, which
// may well be the cause: present is done once it did.
func unlessLeft(present context.Context, e *gwError) *gwError {
	if present.Err() != nil {
		return canceledErr()
	}
	return e
}

func canceledErr() *gwError {
	return &gwError{Status: statusClientClosed, Message: "client canceled", RecordType: errTypeClientCanceled}
}
