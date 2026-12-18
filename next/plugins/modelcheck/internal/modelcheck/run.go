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

// runWindow is how long before its deadline a run stops starting
// verifications of rounds rounds: the longest such a verification takes,
// so that one started in time is never cut by the run's end. The run then
// continues in a new run (ContinueAfter) with the pairs left running.
//
// Each round's first sends go at once and take at most probeTimeoutMax;
// its re-sends, the waits between them included, start and end within the
// round's own retry budget (verifier.DefaultRetry.Budget), which begins
// when the first sends ended: a round takes at most probeTimeoutMax +
// Budget, a verification rounds times that, plus a minute for the analysis
// and probeStoreMargin to store it.
func runWindow(rounds int) time.Duration {
	perRound := probeTimeoutMax + verifier.DefaultRetry.Budget
	return time.Duration(verifier.ClampRounds(rounds))*perRound + time.Minute + probeStoreMargin
}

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
	for {
		b, err := p.nextBatch(ctx, s, t.failedOn)
		var stopAt time.Time
		if b != nil {
			stopAt = stopTime(ctx, b.cfg.Rounds)
		}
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

// stopTime is when a run stops starting verifications of rounds rounds
// (zero: never).
func stopTime(ctx context.Context, rounds int) time.Time {
	d, ok := ctx.Deadline()
	if !ok {
		return time.Time{}
	}
	return d.Add(-runWindow(rounds))
}

// runEnding reports a run whose end cuts what it is doing: its context is
// done, or its probes are already bounded by its deadline (probeTimeout).
func runEnding(ctx context.Context) bool {
	d, ok := ctx.Deadline()
	return ctx.Err() != nil || ok && time.Until(d) <= probeStoreMargin+5*time.Second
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
	cut     int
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
	case state == stateCut:
		t.cut++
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
	msg := fmt.Sprintf("verified %d: %d matched, %d mismatched, %d low confidence, %d insufficient, %d error",
		c.Total, c.Matched, c.Mismatched, c.LowConfidence, c.Insufficient, c.Error)
	if t.skipped > 0 {
		msg += fmt.Sprintf("; skipped %d of disabled accounts", t.skipped)
	}
	if t.cut > 0 {
		msg += fmt.Sprintf("; %d cut by the run's end, verified again next", t.cut)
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
// may not be probed (it stores it as an error); stateCut for a
// verification the run's end cut, left running for the next run.
const (
	stateSkipped = "skipped"
	stateCut     = "cut"
)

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
	done := p.verify(ctx, b.cfg, mt, k.AccountID)
	// The verdict is stored even when the run's context ends meanwhile.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if done.result.State == model.StateError && runEnding(ctx) {
		// Cut by the run's end, not failed: its rounds go into the history
		// and the pair stays running, verified again by the next run.
		if done.run != nil {
			if err := b.s.saveRun(wctx, *done.run); err != nil {
				p.log.Warn("modelcheck: store the verification's history failed", "account_id", k.AccountID, "model", k.Model, "error", err.Error())
			}
		}
		return stateCut, nil
	}
	if err := b.s.saveResult(wctx, done.result); err != nil {
		return "", err
	}
	if done.run != nil {
		if err := b.s.saveRun(wctx, *done.run); err != nil {
			p.log.Warn("modelcheck: store the verification's history failed", "account_id", k.AccountID, "model", k.Model, "error", err.Error())
		}
	}
	p.reconcile(wctx, b.s, b.cfg, acct, target)
	p.publish(wctx)
	return done.result.State, nil
}

// verification is what verify found: the result row and the run of the
// history (none when the verifier did not run).
type verification struct {
	result model.Result
	run    *model.Run
}

// runSummary is the verdict of a run of the history (model.Run.Summary).
type runSummary struct {
	Verifier          string               `json:"verifier"`
	Protocol          string               `json:"protocol"`
	TopModel          string               `json:"top_model"`
	TopProbability    float64              `json:"top_probability"`
	ProbabilityStatus string               `json:"probability_status"`
	TopCandidates     []verifier.Candidate `json:"top_candidates"`
	RoundsCompleted   int                  `json:"rounds_completed"`
	ValidSamples      int                  `json:"valid_samples"`
	Votes             verifier.Votes       `json:"votes"`
	Message           string               `json:"message"`
}

// verify runs the verifier of mt on the account.
func (p *Plugin) verify(ctx context.Context, cfg rules.Config, mt rules.ModelTarget, accountID int64) verification {
	now := p.now().UTC()
	r := model.Result{AccountID: accountID, Model: mt.Model, Verifier: mt.Verifier, State: model.StateError, CheckedAt: &now}
	v, err := p.verifiers.Get(mt.Verifier)
	if err != nil {
		r.Message = err.Error()
		return verification{result: r}
	}
	var mu sync.Mutex // the probes of a round run at once
	var protocol string
	probe := func(ctx context.Context, prompt string) (verifier.Answer, error) {
		resp, err := pluginsdk.ProbeAccountModel(ctx, p.host, probeRequest(accountID, mt.Model, prompt, probeTimeout(ctx, time.Now())))
		if err != nil {
			return verifier.Answer{}, fmt.Errorf("probe: %s", status.Convert(err).Message())
		}
		if resp.GetProtocol() != "" {
			mu.Lock()
			protocol = resp.GetProtocol()
			mu.Unlock()
		}
		ans := answerOf(resp)
		if !resp.GetOk() {
			return ans, &verifier.ProbeError{StatusCode: int(resp.GetStatusCode()), Code: resp.GetErrorCode(), Message: resp.GetErrorMessage()}
		}
		return ans, nil
	}
	verdict, err := v.Verify(ctx, mt.Model, cfg.Rounds, probe)
	r.Protocol = protocol
	r.TopModel, r.TopProbability, r.ProbabilityStatus = verdict.TopModel, verdict.TopProbability, verdict.ProbabilityStatus
	r.RoundsCompleted, r.ValidSamples, r.Message = verdict.RoundsCompleted, verdict.ValidSamples, verdict.Message
	r.RoundsPlanned, r.VotesMatched, r.VotesMismatched = verdict.Votes.Rounds(), verdict.Votes.Matched, verdict.Votes.Mismatched
	r.MismatchModel, r.MismatchProbability = verdict.Votes.MismatchModel, verdict.Votes.MismatchProbability
	r.ReferenceBuiltAt = verdict.ReferenceVersion
	if err != nil {
		r.Message = err.Error()
	} else {
		r.State = verdict.Decision
	}
	candidates := verdict.TopCandidates
	if candidates == nil {
		candidates = []verifier.Candidate{}
	}
	r.TopCandidates, _ = json.Marshal(candidates)
	if len(verdict.Rounds) == 0 {
		return verification{result: r}
	}
	summary, _ := json.Marshal(runSummary{
		Verifier: r.Verifier, Protocol: r.Protocol, TopModel: r.TopModel, TopProbability: r.TopProbability,
		ProbabilityStatus: r.ProbabilityStatus, TopCandidates: candidates, RoundsCompleted: r.RoundsCompleted,
		ValidSamples: r.ValidSamples, Votes: verdict.Votes, Message: r.Message,
	})
	rounds, _ := json.Marshal(verdict.Rounds)
	return verification{result: r, run: &model.Run{AccountID: accountID, Model: mt.Model, State: r.State,
		ReferenceBuiltAt: r.ReferenceBuiltAt, Summary: summary, Rounds: rounds, CheckedAt: now}}
}

const (
	// probeTimeoutMax is how long one probe may take at most (the user's
	// 3 minutes; the core allows 15). An answer that would not stop is cut
	// there and re-sent within its round's retry budget.
	probeTimeoutMax = 3 * time.Minute
	// probeStoreMargin is the time a probe leaves before the run's
	// deadline, to store the verdict.
	probeStoreMargin = 30 * time.Second
)

// probeTimeout is the time limit of a probe sent with ctx at now:
// probeTimeoutMax, no more than what is left of a re-send's round budget
// (verifier.ProbeLimit) and no later than probeStoreMargin before the run's
// deadline.
func probeTimeout(ctx context.Context, now time.Time) time.Duration {
	d := probeTimeoutMax
	if left, ok := verifier.ProbeLimit(ctx); ok {
		d = min(d, left)
	}
	if end, ok := ctx.Deadline(); ok {
		d = min(d, end.Add(-probeStoreMargin).Sub(now))
	}
	return d
}

// probeRequest is the probe of one challenge within timeout, in whole
// seconds, at least one (0 would take the core's default).
func probeRequest(accountID int64, model, prompt string, timeout time.Duration) *pluginv1.ProbeAccountModelRequest {
	secs := max(int64((timeout+time.Second-1)/time.Second), 1)
	return &pluginv1.ProbeAccountModelRequest{AccountId: accountID, Model: model, Prompt: prompt, TimeoutSeconds: secs}
}

// answerOf is the answer of a probe, kept in the history: its text, how it
// ended and its usage. The core fails an answer that did not end normally
// with incomplete_answer and a probe past its timeout with probe_timeout,
// both re-sent (verifier.Retryable); their partial text is kept too.
func answerOf(resp *pluginv1.ProbeAccountModelResponse) verifier.Answer {
	return verifier.Answer{Text: resp.GetText(), FinishReason: resp.GetFinishReason(),
		InputTokens: resp.GetInputTokens(), OutputTokens: resp.GetOutputTokens()}
}

// mismatchReason is the reason of the automatic disable for mismatched
// result r: the model its mismatched rounds named (a result from before
// 0.3.0 has only its top model).
func mismatchReason(r model.Result) string {
	if r.MismatchModel == "" {
		return fmt.Sprintf("fingerprint mismatch on %s (top match: %s %.1f%%)", r.Model, r.TopModel, r.TopProbability*100)
	}
	return fmt.Sprintf("fingerprint mismatch on %s (detected as %s in %d of %d rounds, %.1f%%)",
		r.Model, r.MismatchModel, r.VotesMismatched, r.RoundsPlanned, r.MismatchProbability*100)
}

// reconcile disables the account when one of its targets does not match
// (auto_disable_on_mismatch), and lifts the plugin's own disable once every
// target matches. An insufficient or low_confidence verdict does neither.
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
		req.Reason = mismatchReason(r)
	case len(mismatched) == 0 && matched == len(target.Models):
		req.Action = pluginv1.AccountAutomaticState_ACTION_CLEAR
	default:
		return
	}
	if _, err := pluginsdk.SetInspectedAccountAutoState(ctx, p.host, req); err != nil {
		p.log.Warn("modelcheck: set the account's automatic state failed", "account_id", acct.GetId(), "action", req.Action.String(), "error", err.Error())
	}
}
