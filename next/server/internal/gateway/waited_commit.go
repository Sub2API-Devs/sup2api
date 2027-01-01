package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// facts turns the report Execute returned into the commit, leaving the
// priced record in c.rec, and the answer to publish for a task (its
// upstream id replaced by the public one). A report of the wrong kind, or
// none, is no fact; nor is host_usage on an endpoint whose usage the plugin
// reads when the host's reading holds no usage (hostUsageChosen).
func (w *waitedRelay) facts(ctx context.Context, out *pluginv1.ExecuteResponse) (core.ExecutionCommit, []byte, error) {
	c, rt := w.x.c, w.x.rt
	c.rec = cloneUsage(w.base)
	commit := core.ExecutionCommit{ID: w.id, Operation: core.ExecutionOpUsage, Record: c.rec}
	var body []byte
	switch r := out.GetReport().(type) {
	case *pluginv1.ExecuteResponse_Usage:
		if c.ep.TaskSubmit() {
			return commit, nil, errors.New("usage reported for a task submission")
		}
		c.applyUsageReport(ctx, rt, rt.binding.Plugin.Key, r.Usage)
		commit.Digest = core.FactDigest(r.Usage)
	case *pluginv1.ExecuteResponse_HostUsage:
		if c.ep.TaskSubmit() {
			return commit, nil, errors.New("host_usage reported for a task submission")
		}
		if rt.pluginUsage {
			if err := c.hostUsageChosen(); err != nil {
				return commit, nil, err
			}
		}
		commit.Digest = core.FactDigest(nil)
	case *pluginv1.ExecuteResponse_Task:
		task, returned, err := w.task(ctx, r.Task)
		if err != nil {
			return commit, nil, err
		}
		commit.Operation, commit.Digest, commit.Task, body = core.ExecutionOpWatch, core.FactDigest(r.Task), task, returned
	default:
		return commit, nil, errors.New("no report")
	}
	c.finalizeBillability(ctx, c.rec, c.ep.Billing)
	commit.Record = c.rec
	if commit.Task != nil {
		commit.Task.Record = c.rec
	}
	return commit, body, nil
}

// task checks a task submission's facts against the answer and registers
// it under the request's public id.
func (w *waitedRelay) task(ctx context.Context, parsed *pluginv1.TaskSubmission) (*core.TaskRegistration, []byte, error) {
	c := w.x.c
	if !c.ep.TaskSubmit() {
		return nil, nil, errors.New("task reported for an endpoint that submits none")
	}
	ref := parsed.GetUpstreamRefId()
	if !refIDRe.MatchString(ref) {
		return nil, nil, errors.New("invalid task identity")
	}
	returned, err := protocol.RewriteTaskID(w.taskBody, c.ep.Task.IDPaths, ref, c.taskPublicID)
	if err != nil {
		return nil, nil, err
	}
	query, ok := c.taskQueryEndpoint()
	if !ok {
		return nil, nil, errors.New("missing task query contract")
	}
	snapshot := []byte(parsed.GetSnapshotJson())
	if _, err = protocol.RewriteTaskID(snapshot, query.Task.IDPaths, ref, c.taskPublicID); err != nil {
		return nil, nil, err
	}
	if rv := parsed.GetUsage().GetReserve(); rv != nil && rv.GetRefId() != ref {
		return nil, nil, errors.New("reservation identity mismatch")
	}
	if parsed.GetUsage() != nil {
		c.applyUsageReport(ctx, w.x.rt, c.plugin.Key, parsed.GetUsage())
	}
	return &core.TaskRegistration{PublicID: c.taskPublicID, UpstreamID: ref, Kind: c.ep.Task.Kind, Snapshot: snapshot, IDPaths: query.Task.IDPaths,
		NextCheckAfter: time.Duration(parsed.GetNextCheckAfterSec()) * time.Second, Deadline: time.Duration(parsed.GetDeadlineSec()) * time.Second}, returned, nil
}

// commitWithRetry commits, retrying a storage failure within
// commitTimeout; a conflict (other facts, or the execution closed
// meanwhile) and a refusal of the facts (core.ErrExecutionRefused) are
// final.
func (w *waitedRelay) commitWithRetry(ctx context.Context, commit core.ExecutionCommit) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	for {
		err := w.records.CommitExecution(cctx, commit)
		if err == nil || isConflict(err) || errors.Is(err, core.ErrExecutionRefused) {
			return err
		}
		select {
		case <-cctx.Done():
			return fmt.Errorf("commit failed: %w", err)
		case <-time.After(commitRetryDelay):
		}
	}
}

// confirmTask establishes what a task commit that failed (err) left behind
// before the submission is reported as failed: the last try may have landed
// after the deadline, the task registered and its reserve charged. The
// execution is closed unreported unless it turns out committed, which is
// nil: the task stands and its answer is delivered. Closed, its free record
// is the request's; a close that fails leaves the free record to submit.
// A conflict is final as it is.
func (w *waitedRelay) confirmTask(ctx context.Context, err error) error {
	if isConflict(err) {
		return err
	}
	committed, cerr := w.close(ctx, err.Error())
	if committed {
		return nil
	}
	if cerr == nil {
		w.x.c.executionOwnsUsage = true
	}
	return err
}

// unreported ends an execution whose answer reached the upstream but whose
// facts did not come (or could not be committed). A task is not registered:
// taskFailure leaves the free record for submit (the records' recovery
// never touches a task submission). Any other request whose observation is
// stored is closed without facts - a free record, nothing billed - and its
// records own the request's usage; one whose observation could not be
// confirmed has no execution record to own it, so submit writes the same
// free record (the settler retries it) at once. An answer held back is not published (503), one
// already streamed ends abruptly.
func (w *waitedRelay) unreported(ctx context.Context, reason string, cause error) attemptResult {
	c := w.x.c
	c.usage = nil
	if c.ep.TaskSubmit() {
		return c.taskFailure(ctx, "task execution could not be confirmed", cause)
	}
	recordType := errTypeInternal
	switch {
	case w.state != relayObserved:
		recordType = core.UsageErrorUnreported
		c.rec.SetUnreported(reason)
	case w.closed(ctx, reason):
		// Committed meanwhile by a retry that timed out here: the facts
		// stand, and so does their record (the rate limits count it).
		c.rec, c.executionOwnsUsage = w.committing, true
		return w.deliver(ctx)
	default:
		c.executionOwnsUsage = true
	}
	if c.c.Writer.Written() {
		panic(http.ErrAbortHandler)
	}
	return attemptResult{kind: attemptReturn, err: fromCore(core.ErrUnavailable.WithMessage("usage recording could not be confirmed").WithCause(cause), recordType)}
}

// close closes the execution unreported; it reports whether it turned out
// to be committed already (ErrConflict), else the close's error.
func (w *waitedRelay) close(ctx context.Context, reason string) (committed bool, err error) {
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	err = w.records.CloseExecutionUnreported(bctx, core.ExecutionUnreported{ID: w.id, Reason: reason})
	if isConflict(err) {
		return true, nil
	}
	if err != nil {
		slog.ErrorContext(ctx, "gateway: close unreported execution", "request_id", w.x.c.rid, "execution", w.id, "err", err)
	}
	return false, err
}

// closed is close reporting only whether the execution was committed.
func (w *waitedRelay) closed(ctx context.Context, reason string) (committed bool) {
	committed, _ = w.close(ctx, reason)
	return committed
}

// isConflict reports core.ErrConflict.
func isConflict(err error) bool {
	var ce *core.Error
	return errors.As(err, &ce) && ce.Code == core.ErrConflict.Code
}

// release frees the held-back answer.
func (w *waitedRelay) release() {
	if w.spool != nil {
		w.spool.close()
	}
}

// cloneUsage is a deep copy of r, the host's cache evidence included.
func cloneUsage(r *core.UsageRecord) *core.UsageRecord {
	raw, _ := json.Marshal(r)
	var out core.UsageRecord
	_ = json.Unmarshal(raw, &out)
	out.KeyCapped = r.KeyCapped // not in the JSON
	out.Metrics = preserveHostCacheEvidence(r.Metrics, out.Metrics)
	for i := range out.Additional {
		out.Additional[i].Metrics = preserveHostCacheEvidence(r.Additional[i].Metrics, out.Additional[i].Metrics)
	}
	for i := range out.Replacement {
		out.Replacement[i].Metrics = preserveHostCacheEvidence(r.Replacement[i].Metrics, out.Replacement[i].Metrics)
	}
	return &out
}
