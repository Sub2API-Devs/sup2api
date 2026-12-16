package modelcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// syncTasks registers JobManual (Enqueue only runs registered tasks) and
// registers or removes JobPeriodic as the configuration's schedule says.
func (p *Plugin) syncTasks(ctx context.Context, cfg rules.Config) error {
	t := p.tasks()
	errs := []error{t.Upsert(ctx, pluginsdk.Task{ID: JobManual, Timeout: taskTimeout})}
	periodic := pluginsdk.Task{ID: JobPeriodic, Timeout: taskTimeout}
	switch {
	case !cfg.Enabled || cfg.ScheduleMode == rules.ScheduleOff:
		if err := t.Delete(ctx, JobPeriodic); err != nil && !isAbsent(err) {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	case cfg.ScheduleMode == rules.ScheduleEvery:
		every, err := cfg.EveryDuration()
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		periodic.Every = every
	default:
		periodic.Cron = cfg.Cron
	}
	errs = append(errs, t.Upsert(ctx, periodic))
	return errors.Join(errs...)
}

// isAbsent is the error of deleting a task that is not there, or of a host
// without runtime tasks.
func isAbsent(err error) bool {
	c := status.Code(err)
	return c == codes.NotFound || c == codes.Unimplemented
}

// batchKey is the UniqueKey of every JobManual run: a run verifies every
// pair in the running state, so one waiting run covers whatever is marked
// meanwhile, and pairs marked while a run goes on join its next pass.
const batchKey = "batch"

// softStop is how long before its deadline a run stops starting
// verifications: it then continues in a new run (ContinueAfter) instead of
// being cut by the task timeout.
// A verification takes 2-3 minutes, more when it re-sends challenges
// (verifier.DefaultRetry: re-sends start within 4 minutes, then the rounds
// left run), so this leaves room for the longest.
const softStop = 10 * time.Minute

// enqueue marks the pairs running and queues the JobManual run that
// verifies them; if it cannot be queued they are put in the error state.
// It returns how many were queued.
func (p *Plugin) enqueue(ctx context.Context, s store, pairs []pair) (int, error) {
	if len(pairs) == 0 {
		return 0, nil
	}
	if err := s.markRunning(ctx, pairs); err != nil {
		return 0, err
	}
	err := p.tasks().Enqueue(ctx, JobManual, struct{}{}, pluginsdk.UniqueKey(batchKey))
	if err == nil {
		return len(pairs), nil
	}
	if serr := s.setErrors(ctx, pairs, "could not be queued: "+status.Convert(err).Message()); serr != nil {
		p.log.Warn("modelcheck: record a queueing failure failed", "error", serr.Error())
	}
	return 0, err
}

// runPeriodic queues a verification of every target.
func (p *Plugin) runPeriodic(ctx context.Context, _ pluginsdk.JobRun) (pluginsdk.JobResult, error) {
	s, err := p.store(ctx)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	if !cfg.Config.Enabled {
		return pluginsdk.JobResult{Message: "verification is disabled"}, nil
	}
	cat, err := p.catalog(ctx)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	var pairs []pair
	for _, e := range plan(cfg.Config, cat) {
		pairs = append(pairs, e.probePairs()...)
	}
	n, err := p.enqueue(ctx, s, pairs)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	return pluginsdk.JobResult{Count: n, Message: fmt.Sprintf("queued %d verification(s)", n)}, nil
}

// runManual verifies every pair in the running state, in passes until none
// is left; the run's arguments are ignored (a 0.1.0 run names one pair,
// which is running too). Near its deadline it stops and continues in a new
// run. A verdict that cannot be stored leaves its pair running and fails
// the run once the rest is done, so the retry verifies only what is left.
func (p *Plugin) runManual(ctx context.Context, _ pluginsdk.JobRun) (pluginsdk.JobResult, error) {
	s, err := p.store(ctx)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	t := &tally{failed: map[pairKey]error{}}
	stopAt := stopTime(ctx)
	for {
		b, err := p.nextBatch(ctx, s, t.failedOn)
		switch {
		case err != nil || b == nil:
			return t.result(), errors.Join(err, t.err())
		case ctx.Err() != nil:
			return t.result(), ctx.Err()
		case due(stopAt):
			res := t.result()
			res.ContinueAfter = time.Second
			return res, nil
		}
		p.runBatch(ctx, b, stopAt, t)
	}
}

// stopTime is when a run stops starting verifications (zero: never).
func stopTime(ctx context.Context) time.Time {
	d, ok := ctx.Deadline()
	if !ok {
		return time.Time{}
	}
	return d.Add(-softStop)
}

func due(stopAt time.Time) bool { return !stopAt.IsZero() && !time.Now().Before(stopAt) }

// batch is one pass of a run: the configuration and the account directory,
// read once, and the running pairs by account.
type batch struct {
	s        store
	cfg      rules.Config
	accounts [][]pairKey

	mu     sync.Mutex // guards cat and readAt
	cat    *catalog
	readAt time.Time
}

// catalogMaxAge is how old the batch's account directory may be when a
// pair starts: older, it is read again, so that an account disabled while
// the batch runs is not probed.
const catalogMaxAge = time.Minute

// account is account id from a directory at most catalogMaxAge old (nil
// when it is gone). A failed read keeps the copy at hand.
func (b *batch) account(ctx context.Context, p *Plugin, id int64) *pluginv1.InspectableAccount {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now := p.now(); now.Sub(b.readAt) >= catalogMaxAge {
		if cat, err := p.catalog(ctx); err == nil {
			b.cat, b.readAt = cat, now
		} else {
			p.log.Warn("modelcheck: read the account directory failed; using the batch's copy", "error", err.Error())
		}
	}
	return b.cat.byID[id]
}

// nextBatch reads the running pairs but those skip refuses; nil when none.
func (p *Plugin) nextBatch(ctx context.Context, s store, skip func(pairKey) bool) (*batch, error) {
	keys, err := s.running(ctx)
	if err != nil {
		return nil, err
	}
	if keys = slices.DeleteFunc(keys, skip); len(keys) == 0 {
		return nil, nil
	}
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return nil, err
	}
	cat, err := p.catalog(ctx)
	if err != nil {
		return nil, err
	}
	return &batch{s: s, cfg: cfg.Config, cat: cat, readAt: p.now(), accounts: byAccount(keys)}, nil
}

// byAccount splits keys sorted by account into one slice per account.
func byAccount(keys []pairKey) [][]pairKey {
	var out [][]pairKey
	for i, k := range keys {
		if i == 0 || k.AccountID != keys[i-1].AccountID {
			out = append(out, nil)
		}
		out[len(out)-1] = append(out[len(out)-1], k)
	}
	return out
}

// runBatch verifies every account of the batch at once, each on its own
// goroutine; an account's models go one after the other, as concurrent
// probes on one account easily overload it.
func (p *Plugin) runBatch(ctx context.Context, b *batch, stopAt time.Time, t *tally) {
	var wg sync.WaitGroup
	for _, keys := range b.accounts {
		wg.Go(func() { p.verifyAccount(ctx, b, keys, stopAt, t) })
	}
	wg.Wait()
}

// verifyAccount verifies the pairs of one account one after the other.
func (p *Plugin) verifyAccount(ctx context.Context, b *batch, keys []pairKey, stopAt time.Time, t *tally) {
	for _, k := range keys {
		if ctx.Err() != nil || due(stopAt) {
			return
		}
		state, err := p.verifyPair(ctx, b, k)
		if err != nil {
			p.log.Warn("modelcheck: store a verification failed", "account_id", k.AccountID, "model", k.Model, "error", err.Error())
		}
		t.add(k, state, err)
	}
}

// tally is what a run did.
type tally struct {
	mu      sync.Mutex
	done    counts
	skipped int
	failed  map[pairKey]error
}

func (t *tally) add(k pairKey, state string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case err != nil:
		t.failed[k] = err
	case state == stateSkipped:
		t.skipped++
	default:
		t.done.add(state)
	}
}

func (t *tally) failedOn(k pairKey) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.failed[k]
	return ok
}

func (t *tally) result() pluginsdk.JobResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.done
	msg := fmt.Sprintf("verified %d: %d matched, %d mismatched, %d insufficient, %d error", c.Total, c.Matched, c.Mismatched, c.Insufficient, c.Error)
	if t.skipped > 0 {
		msg += fmt.Sprintf("; skipped %d of disabled accounts", t.skipped)
	}
	return pluginsdk.JobResult{Count: c.Total, Message: msg}
}

// err is the failure of the run: verdicts it could not store.
func (t *tally) err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	errs := make([]error, 0, len(t.failed))
	for k, err := range t.failed {
		errs = append(errs, fmt.Errorf("account %d %s: %w", k.AccountID, k.Model, err))
	}
	return errors.Join(errs...)
}

// stateSkipped is what verifyPair returns for a pair of an account that
// may not be probed (it stores it as an error).
const stateSkipped = "skipped"

// verifyPair verifies one (account, model) of the batch now, stores the
// verdict and then reconciles the account's automatic state. An account
// disabled meanwhile is not probed: the pair is put in the error state and
// stateSkipped returned. It returns the state stored; an error means
// nothing was stored.
func (p *Plugin) verifyPair(ctx context.Context, b *batch, k pairKey) (string, error) {
	acct := b.account(ctx, p, k.AccountID)
	if acct != nil && !probeable(acct) {
		return stateSkipped, b.s.setError(ctx, k, "skipped: the account is "+acct.GetStatus())
	}
	var target rules.Target
	if acct != nil {
		target = b.cfg.Target(ruleAccount(acct))
	}
	mt, ok := target.Find(k.Model)
	if !ok {
		// The configuration or the account changed since it was queued.
		return model.StateError, b.s.setError(ctx, k, "no longer verified by the configuration")
	}
	result := p.verify(ctx, b.cfg, mt, k.AccountID)
	// The verdict is stored even when the run's context ends meanwhile.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := b.s.saveResult(wctx, result); err != nil {
		return "", err
	}
	p.reconcile(wctx, b.s, b.cfg, acct, target)
	p.publish(wctx)
	return result.State, nil
}

// verify runs the verifier of mt on the account and returns the result row.
func (p *Plugin) verify(ctx context.Context, cfg rules.Config, mt rules.ModelTarget, accountID int64) model.Result {
	now := p.now().UTC()
	r := model.Result{AccountID: accountID, Model: mt.Model, Verifier: mt.Verifier, State: model.StateError, CheckedAt: &now}
	v, err := p.verifiers.Get(mt.Verifier)
	if err != nil {
		r.Message = err.Error()
		return r
	}
	var protocol string
	probe := func(ctx context.Context, prompt string) (string, error) {
		resp, err := pluginsdk.ProbeAccountModel(ctx, p.host, &pluginv1.ProbeAccountModelRequest{AccountId: accountID, Model: mt.Model, Prompt: prompt})
		if err != nil {
			return "", fmt.Errorf("probe: %s", status.Convert(err).Message())
		}
		if resp.GetProtocol() != "" {
			protocol = resp.GetProtocol()
		}
		if !resp.GetOk() {
			return "", &verifier.ProbeError{StatusCode: int(resp.GetStatusCode()), Code: resp.GetErrorCode(), Message: resp.GetErrorMessage()}
		}
		return resp.GetText(), nil
	}
	verdict, err := v.Verify(ctx, mt.Model, cfg.Rounds, probe)
	r.Protocol = protocol
	if err != nil {
		r.Message = err.Error()
		return r
	}
	r.State = verdictState(verdict)
	r.TopModel, r.TopProbability, r.ProbabilityStatus = verdict.TopModel, verdict.TopProbability, verdict.ProbabilityStatus
	r.RoundsCompleted, r.ValidSamples, r.Message = verdict.RoundsCompleted, verdict.ValidSamples, verdict.Message
	candidates := verdict.TopCandidates
	if candidates == nil {
		candidates = []verifier.Candidate{}
	}
	r.TopCandidates, _ = json.Marshal(candidates)
	return r
}

// verdictState is the result state of a verdict: insufficient without a
// calibrated probability, else matched or mismatched.
func verdictState(v verifier.Verdict) string {
	switch {
	case v.Insufficient:
		return model.StateInsufficient
	case v.Matched:
		return model.StateMatched
	}
	return model.StateMismatched
}

// reconcile disables the account when one of its targets does not match
// (auto_disable_on_mismatch), and lifts the plugin's own disable once every
// target matches. An insufficient verdict does neither.
func (p *Plugin) reconcile(ctx context.Context, s store, cfg rules.Config, acct *pluginv1.InspectableAccount, target rules.Target) {
	results, err := s.results(ctx, []int64{acct.GetId()})
	if err != nil {
		p.log.Warn("modelcheck: read the account's results failed", "account_id", acct.GetId(), "error", err.Error())
		return
	}
	var mismatched []model.Result
	matched := 0
	for _, mt := range target.Models {
		r, ok := results[pairKey{acct.GetId(), mt.Model}]
		switch {
		case !ok:
		case r.State == model.StateMismatched:
			mismatched = append(mismatched, r)
		case r.State == model.StateMatched:
			matched++
		}
	}
	req := &pluginv1.SetInspectedAccountAutoStateRequest{AccountId: acct.GetId()}
	switch {
	case len(mismatched) > 0 && cfg.AutoDisableOnMismatch:
		slices.SortFunc(mismatched, func(a, b model.Result) int { return strings.Compare(a.Model, b.Model) })
		r := mismatched[0]
		req.Action = pluginv1.AccountAutomaticState_ACTION_DISABLE
		req.Reason = fmt.Sprintf("fingerprint mismatch on %s (top match: %s %.1f%%)", r.Model, r.TopModel, r.TopProbability*100)
	case len(mismatched) == 0 && matched == len(target.Models):
		req.Action = pluginv1.AccountAutomaticState_ACTION_CLEAR
	default:
		return
	}
	if _, err := pluginsdk.SetInspectedAccountAutoState(ctx, p.host, req); err != nil {
		p.log.Warn("modelcheck: set the account's automatic state failed", "account_id", acct.GetId(), "action", req.Action.String(), "error", err.Error())
	}
}
