package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
)

// The relay that waits (design §4.3): an endpoint whose usage the plugin
// reads, or a task submission. The request is sent inside the plugin's
// Execute call (ExecutionClient.Relay, on the runtime's goroutine while the
// handler's waits in Execute); the plugin gets the observation and
// states the facts in Execute's return value. The execution's records make
// those facts durable before anything is published: BeginExecution before
// the send, ObserveExecution with the core's reading once the exchange
// ended, then CommitExecution with the facts or CloseExecutionUnreported
// without them (a free record, nothing billed).
// When the plugin gives up its call meanwhile the upstream is cut.

// commitTimeout bounds the records' writes of one execution, a commit with
// its retries included.
const commitTimeout = core.ExecutionFinishTimeout

// commitRetryDelay spaces the retries of a failed commit.
const commitRetryDelay = 250 * time.Millisecond

// relayState is how the exchange of a relay that waits ended, which decides
// how the attempt settles once Execute returned (settle).
type relayState int

const (
	// relaySent: nothing came back to settle - the execution could not be
	// recorded, the request failed without an answer for the plugin, a task
	// answer could not be received. The attempt is what send decided.
	relaySent relayState = iota
	// relayFailed: the upstream's error answer was handed to the plugin;
	// its classification decides.
	relayFailed
	// relayObserved: a 2xx answer was relayed and the core's reading of it
	// stored (ObserveExecution); the facts Execute returns decide.
	relayObserved
	// relayUnconfirmed: a 2xx answer was relayed but the core's reading
	// could not be stored: the execution owns no usage and the request's
	// own free record is submitted.
	relayUnconfirmed
)

// waitedRelay is the exchange of one relay that waits.
type waitedRelay struct {
	x       *execution
	ctx     context.Context // the plugin's host call; its end cuts the upstream
	id      string
	records core.ExecutionRecords
	state   relayState
	// result is what send decided: the attempt's in state relaySent, the
	// cause in relayUnconfirmed.
	result attemptResult
	// relayFailed: the upstream's error answer handed to the plugin, with
	// the parts kept for the client.
	failure   *pluginv1.ClassifyErrorRequest
	header    http.Header
	raw       []byte
	errorBody *upstreamErrorBody
	// relayObserved: the observation the plugin reads, the core's reading,
	// the answer held back until the facts commit, and a task submission's
	// answer.
	observation *pluginv1.ExtractUsageRequest
	base        *core.UsageRecord
	spool       *bufferedResponse
	taskBody    []byte
	// committing is the record of the facts handed to CommitExecution: the
	// request's once the commit is found to have landed.
	committing *core.UsageRecord
	// alive renews the observed execution until it ends (heartbeat).
	alive heartbeat
}

// errClientLeft is a relay that waits asked for after the client left: it
// is not sent.
var errClientLeft = errors.New("the client left before the relay was sent")

// relay is ExecutionClient.Relay: send req now and hand the plugin exactly
// one of the observation and the upstream's error, or an error when the
// exchange ended without either. From here on the client leaving no longer
// cancels the Execute call (execution.run).
func (x *execution) relay(ctx context.Context, req *pluginv1.UpstreamRequest) (*pluginv1.RelayUpstreamResponse, error) {
	if !x.detach() {
		// The client left before anything was sent: the call is cancelled.
		return nil, errClientLeft
	}
	c := x.c
	w := &waitedRelay{x: x, ctx: ctx, id: uuid.NewString()}
	x.waited = w
	records, ok := c.g.d.Settler.(core.ExecutionRecords)
	if !ok {
		w.result = attemptResult{kind: attemptReturn, err: fromCore(core.ErrUnavailable.WithMessage("execution records unavailable"), errTypeInternal)}
		return nil, errors.New(w.result.err.Message)
	}
	w.records = records
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	err := records.BeginExecution(bctx, core.ExecutionIntent{TaskSubmit: c.ep.TaskSubmit(), ID: w.id, RequestID: c.rid,
		PluginKey: x.rt.binding.Plugin.Key, AccountID: x.acc.ID, Attempt: c.rec.Attempts})
	cancel()
	if err != nil {
		w.result = attemptResult{kind: attemptReturn, err: fromCore(core.ErrUnavailable.WithMessage("execution could not be recorded").WithCause(err), errTypeInternal)}
		return nil, err
	}
	w.result = c.send(x.network, x, req)
	switch {
	case w.state == relayFailed:
		return &pluginv1.RelayUpstreamResponse{Error: w.failure}, nil
	case w.state == relayObserved:
		return &pluginv1.RelayUpstreamResponse{Observation: w.observation}, nil
	case w.result.err != nil:
		return nil, errors.New(w.result.err.Message)
	}
	return nil, errors.New("the upstream exchange ended without an answer")
}

// fail keeps an upstream failure for the plugin to classify; the attempt's
// result waits for its classification (settle).
func (w *waitedRelay) fail(status int, header http.Header, raw []byte, transportErr string) attemptResult {
	x := w.x
	w.state, w.header, w.raw = relayFailed, header, raw
	w.failure = &pluginv1.ClassifyErrorRequest{Meta: x.c.metaFor(x.rt), Account: x.acct, Status: int32(status),
		Headers: execfetch.FirstHeaderValues(header), BodyPrefix: core.ClassifyPrefix(raw), TransportError: transportErr}
	return attemptResult{kind: attemptReturn}
}

// answer relays a 2xx answer for the plugin to read, then stores the core's
// reading of it.
func (w *waitedRelay) answer(ctx context.Context, ans *answer) attemptResult {
	if w.x.c.ep.TaskSubmit() {
		if res, ok := w.receiveTask(ctx, ans); !ok {
			return res
		}
	} else {
		w.forward(ctx, ans)
	}
	return w.read(ctx, ans)
}

// receiveTask reads a task submission's answer whole and keeps it, with the
// task's receipt; ok is false when it cannot (the attempt's end).
func (w *waitedRelay) receiveTask(ctx context.Context, ans *answer) (_ attemptResult, ok bool) {
	x, c := w.x, w.x.c
	c.rec.StatusCode = ans.Status
	raw, err := io.ReadAll(io.LimitReader(ans.Body, protocol.MaxTaskSnapshotBytes+1))
	if err != nil || len(raw) > protocol.MaxTaskSnapshotBytes {
		return c.taskFailure(ctx, "task response incomplete", err), false
	}
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	err = c.g.d.Tasks.ReceiveTask(bctx, c.rid, ans.Status, raw, "")
	cancel()
	if err != nil {
		return c.taskFailure(ctx, "task response receipt failed", err), false
	}
	w.taskBody = raw
	c.armUsageExtraction(x.rt, x.acct, ans, &usageCapture{body: raw}, x.body)
	c.rec.Success = true
	return attemptResult{}, true
}

// forward relays the answer to the client: an event stream as it comes,
// anything else into the spool, published once the facts commit. The
// attempt's result is settled from the facts, not from the forwarding.
func (w *waitedRelay) forward(ctx context.Context, ans *answer) {
	x, c := w.x, w.x.c
	original := c.c.Writer
	if !ans.sse() {
		w.spool = newBufferedResponse(original)
		c.c.Writer = w.spool
	}
	defer func() { c.c.Writer = original }()
	c.forward(ctx, x.rt, x.acct, ans, x.body, newUsageCapture(x.rt))
}

// read builds the observation the plugin reads from the answer and stores
// the core's reading: relayObserved, or relayUnconfirmed when it could not
// be stored.
func (w *waitedRelay) read(ctx context.Context, ans *answer) attemptResult {
	x, c := w.x, w.x.c
	if p := c.usage; p != nil {
		w.observation = &pluginv1.ExtractUsageRequest{Meta: p.meta, Account: p.account, Status: int32(p.status), Headers: p.headers,
			Body: p.cap.body, Events: p.cap.events, Fields: p.fields}
	} else {
		w.observation = &pluginv1.ExtractUsageRequest{Meta: c.metaFor(x.rt), Account: x.acct, Status: int32(ans.Status)}
	}
	c.usage = nil
	c.rec.LatencyMs = int(c.g.now().Sub(c.start) / time.Millisecond)
	c.stampSticky()
	w.base = cloneUsage(c.rec)
	if err := w.observe(ctx); err != nil {
		w.state = relayUnconfirmed
		return attemptResult{kind: attemptReturn, err: fromCore(core.ErrUnavailable.WithMessage("usage recording could not be confirmed").WithCause(err), errTypeInternal)}
	}
	w.state = relayObserved
	return attemptResult{kind: attemptDone}
}

// observe stores the core's reading of the answer: the record the
// execution is closed with when no facts come.
func (w *waitedRelay) observe(ctx context.Context) error {
	c := w.x.c
	reading := cloneUsage(w.base)
	if w.x.rt.pluginUsage {
		reading.UsageExtract = core.UsageExtractFallback
	}
	c.finalizeBillability(ctx, reading, c.ep.Billing)
	o := w.observation
	summary, _ := json.Marshal(map[string]any{"status": c.rec.StatusCode, "body_bytes": len(o.GetBody()), "event_count": len(o.GetEvents()),
		"task_submission": c.ep.TaskSubmit()})
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	if err := w.records.ObserveExecution(bctx, w.id, reading, summary); err != nil {
		return err
	}
	w.alive.start(ctx, w.records, w.id, cmp.Or(c.g.renewInterval, core.ExecutionRenewInterval))
	return nil
}

// heartbeat renews an observed execution (ExecutionRecords.RenewExecution)
// so that the recovery sweep knows its gateway is alive, however long the
// execution takes. It runs from the stored observation until stop - which
// execute defers for the whole attempt, so every exit (commit, close, an
// error, a panic) ends it - or until a renewal finds the row no longer
// observed. One timer per execution: waited executions are rare.
type heartbeat struct {
	mu      sync.Mutex
	timer   *time.Timer
	stopped bool
}

func (h *heartbeat) start(ctx context.Context, records core.ExecutionRecords, id string, every time.Duration) {
	ctx = context.WithoutCancel(ctx) // the execution outlives a client that left
	var renew func()
	renew = func() {
		rctx, cancel := context.WithTimeout(ctx, every)
		err := records.RenewExecution(rctx, id)
		cancel()
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case h.stopped:
		case errors.Is(err, core.ErrExecutionNotObserved):
			h.stopped = true // committed or closed: nothing left to keep alive
		default:
			if err != nil {
				slog.WarnContext(ctx, "gateway: execution renewal failed", "execution", id, "err", err)
			}
			h.timer = time.AfterFunc(every, renew)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.stopped {
		h.timer = time.AfterFunc(every, renew)
	}
}

// stop ends the renewals; a renewal already running does not schedule
// another.
func (h *heartbeat) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = true
	if h.timer != nil {
		h.timer.Stop()
	}
}

// settle ends the attempt once Execute returned: the upstream's error with
// the plugin's classification, the facts of an observed answer, or what
// send decided when neither came.
func (w *waitedRelay) settle(ctx context.Context, res core.ExecutionResult, err error) attemptResult {
	switch w.state {
	case relayFailed:
		return w.classified(ctx, res.Response.GetClassification())
	case relayUnconfirmed:
		return w.unreported(ctx, "observation not stored", errors.New(w.result.err.Message))
	case relayObserved:
		switch {
		case err != nil:
			return w.unreported(ctx, "execute failed: "+err.Error(), err)
		case w.spool != nil && w.spool.err != nil:
			// The held-back answer cannot be delivered (its temp file
			// failed): nothing is committed for an answer the client never
			// gets.
			return w.unreported(ctx, "response not deliverable: "+w.spool.err.Error(), w.spool.err)
		}
		return w.commit(ctx, res.Response)
	}
	return w.result
}

// classified applies the plugin's classification of the upstream's error,
// the default one when it gave none. A task submission is never retried.
func (w *waitedRelay) classified(ctx context.Context, cls *pluginv1.ClassifyErrorResponse) attemptResult {
	x, f := w.x, w.failure
	if x.c.recoverUnauthorized(ctx, x.rt, x.acct, int(f.GetStatus())) ||
		x.c.retryRejectedSignature(ctx, x.rt, x.acct, int(f.GetStatus()), w.raw) {
		return attemptResult{kind: attemptRecovered}
	}
	if cls == nil {
		cls = defaultClassification(int(f.GetStatus()))
	}
	res := x.c.applyClassification(ctx, x.rt, x.acct, int(f.GetStatus()), w.header, w.raw, f.GetTransportError(), cls)
	if x.c.ep.TaskSubmit() {
		res.kind = attemptReturn
	}
	x.c.preserveHTTPError(res.err, int(f.GetStatus()), w.header, w.errorBody, x.rt)
	return res
}

// commit validates and prices the facts Execute returned and commits them,
// retrying the same commit within commitTimeout (it is idempotent); then the
// held-back answer is published.
func (w *waitedRelay) commit(ctx context.Context, out *pluginv1.ExecuteResponse) attemptResult {
	c := w.x.c
	previous := c.rec
	commit, body, err := w.facts(ctx, out)
	if err == nil {
		w.committing = commit.Record
		err = w.commitWithRetry(ctx, commit)
		if err != nil && c.ep.TaskSubmit() {
			err = w.confirmTask(ctx, err)
		}
	}
	if err != nil {
		c.rec = previous
		return w.unreported(ctx, err.Error(), err)
	}
	c.executionOwnsUsage = true
	if body != nil && w.spool == nil {
		w.spool = newBufferedResponse(c.c.Writer)
		w.spool.Header().Set("Content-Type", "application/json")
		w.spool.WriteHeader(c.rec.StatusCode)
		_, _ = w.spool.Write(body)
	}
	return w.deliver(ctx)
}

// deliver publishes the held-back answer of a committed execution. Whether
// it can depends only on the forwarding itself (w.base, the reading taken
// before the plugin's report): an error the plugin read out of a complete
// 2xx answer makes the record a failure, but the client keeps the bytes.
func (w *waitedRelay) deliver(ctx context.Context) attemptResult {
	c := w.x.c
	if w.spool == nil {
		return attemptResult{kind: attemptDone}
	}
	if w.spool.err != nil || !w.base.Success {
		// The usage is committed although the buffered answer is incomplete;
		// dispatch counts no tokens for an attempt that is not done.
		c.countTokens(context.WithoutCancel(ctx), w.x.acc.ID)
		e := fromCore(core.ErrUnavailable.WithMessage("upstream response incomplete"), errTypeUpstream)
		e.LocalFailure = w.spool.err != nil // the spool failed here, not the account
		return attemptResult{kind: attemptReturn, err: e}
	}
	if err := w.spool.publish(); err != nil {
		slog.WarnContext(ctx, "gateway: committed response delivery failed", "request_id", c.rid, "err", err)
	}
	return attemptResult{kind: attemptDone}
}
