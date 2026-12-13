package modelcheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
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

// jobArgs are the arguments of one JobManual run.
type jobArgs struct {
	AccountID int64  `json:"account_id"`
	Model     string `json:"model"`
}

// uniqueKey keeps one waiting run per (account, model).
func uniqueKey(pr pair) string {
	k := strconv.FormatInt(pr.AccountID, 10) + ":" + pr.Model
	if len(k) <= 128 {
		return k
	}
	sum := sha256.Sum256([]byte(k))
	return hex.EncodeToString(sum[:])
}

// enqueue marks the pairs running and queues one JobManual run each; a
// pair that cannot be queued is put in the error state. It returns how
// many were queued.
func (p *Plugin) enqueue(ctx context.Context, s store, pairs []pair) (int, error) {
	if len(pairs) == 0 {
		return 0, nil
	}
	if err := s.markRunning(ctx, pairs); err != nil {
		return 0, err
	}
	queued := 0
	var firstErr error
	for _, pr := range pairs {
		err := p.tasks().Enqueue(ctx, JobManual, jobArgs{AccountID: pr.AccountID, Model: pr.Model}, pluginsdk.UniqueKey(uniqueKey(pr)))
		if err == nil {
			queued++
			continue
		}
		if firstErr == nil {
			firstErr = err
		}
		if serr := s.setError(ctx, pr.key(), "could not be queued: "+status.Convert(err).Message()); serr != nil {
			p.log.Warn("modelcheck: record a queueing failure failed", "error", serr.Error())
		}
	}
	if queued == 0 {
		return 0, firstErr
	}
	if firstErr != nil {
		p.log.Warn("modelcheck: some verifications could not be queued", "queued", queued, "of", len(pairs), "error", firstErr.Error())
	}
	return queued, nil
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
		pairs = append(pairs, e.pairs()...)
	}
	n, err := p.enqueue(ctx, s, pairs)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	return pluginsdk.JobResult{Count: n, Message: fmt.Sprintf("queued %d verification(s)", n)}, nil
}

// runManual verifies the (account, model) of its arguments.
func (p *Plugin) runManual(ctx context.Context, run pluginsdk.JobRun) (pluginsdk.JobResult, error) {
	var args jobArgs
	if err := json.Unmarshal(run.Args, &args); err != nil || args.AccountID <= 0 || args.Model == "" {
		return pluginsdk.JobResult{Message: "invalid arguments"}, nil
	}
	state, err := p.verifyPair(ctx, args.AccountID, args.Model)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	return pluginsdk.JobResult{Count: 1, Message: fmt.Sprintf("account %d %s: %s", args.AccountID, args.Model, state)}, nil
}

// verifyPair verifies one (account, model) now, stores the verdict and
// then reconciles the account's automatic state. It returns the state
// stored; an error means nothing was stored.
func (p *Plugin) verifyPair(ctx context.Context, accountID int64, modelName string) (string, error) {
	s, err := p.store(ctx)
	if err != nil {
		return "", err
	}
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return "", err
	}
	cat, err := p.catalog(ctx)
	if err != nil {
		return "", err
	}
	k := pairKey{accountID, modelName}
	acct := cat.byID[accountID]
	var target rules.Target
	if acct != nil {
		target = cfg.Config.Target(ruleAccount(acct))
	}
	mt, ok := target.Find(modelName)
	if !ok {
		// The configuration or the account changed since it was queued.
		return model.StateError, s.setError(ctx, k, "no longer verified by the configuration")
	}
	result := p.verify(ctx, cfg.Config, mt, accountID)
	// The verdict is stored even when the run's context ends meanwhile.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.saveResult(wctx, result); err != nil {
		return "", err
	}
	p.reconcile(wctx, s, cfg.Config, acct, target)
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
			return "", fmt.Errorf("probe failed (HTTP %d %s): %s", resp.GetStatusCode(), resp.GetErrorCode(), resp.GetErrorMessage())
		}
		return resp.GetText(), nil
	}
	verdict, err := v.Verify(ctx, mt.Model, cfg.Rounds, probe)
	r.Protocol = protocol
	if err != nil {
		r.Message = err.Error()
		return r
	}
	r.State = model.StateMismatched
	if verdict.Matched {
		r.State = model.StateMatched
	}
	r.TopModel, r.TopProbability, r.ProbabilityStatus = verdict.TopModel, verdict.TopProbability, verdict.ProbabilityStatus
	r.RoundsCompleted, r.Message = verdict.RoundsCompleted, verdict.Message
	candidates := verdict.TopCandidates
	if candidates == nil {
		candidates = []verifier.Candidate{}
	}
	r.TopCandidates, _ = json.Marshal(candidates)
	return r
}

// reconcile disables the account when one of its targets does not match
// (auto_disable_on_mismatch), and lifts the plugin's own disable once every
// target matches.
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
