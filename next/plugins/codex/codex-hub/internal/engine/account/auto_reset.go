package account

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

// TriggerAutoResetAsync evaluates and claims an automatic reset asynchronously off hot reader paths.
func (s *Service) TriggerAutoResetAsync(id, reset7dUnix int64) {
	if s == nil || id <= 0 || reset7dUnix <= 0 {
		return
	}
	policy := s.ResolvePolicy(id)
	if _, ok := qualifiesForAutoReset(policy, 100, reset7dUnix, s.now().Unix()); !ok {
		return
	}
	s.goBackground(func(bctx context.Context) {
		s.MaybeTriggerAutoReset(bctx, id, reset7dUnix)
	})
}

// MaybeTriggerAutoReset claims cross-node inflight lease via KVCompareAndSwap when
// account id's 7d window qualifies for automatic reset and launches the background worker.
func (s *Service) MaybeTriggerAutoReset(ctx context.Context, id, reset7dUnix int64) string {
	if s == nil {
		return ""
	}
	rec, _ := s.triggerOrInspectAutoReset(ctx, id, reset7dUnix, s.now().Unix())
	return rec.State
}

// ShouldShieldRateLimit429 reports whether account id currently has an active inflight
// automatic reset or is within the 15s post-done grace window (triggering auto_reset if
// a full 7d window was observed and the account's policy qualifies).
func (s *Service) ShouldShieldRateLimit429(ctx context.Context, id int64) bool {
	if s == nil || id <= 0 {
		return false
	}
	if s.localResetFlight(id) != nil {
		return true
	}
	nowUnix := s.now().Unix()
	states := s.loadAutoResetStates(ctx, []int64{id})
	if rec, ok := states[id]; ok && (rec.activeInflight(nowUnix) || rec.inPostDoneGrace(nowUnix)) {
		return true
	}
	if reset7dUnix, ok := s.observedFull7dResetUnix(id, nowUnix); ok {
		if _, suppress := s.triggerOrInspectAutoReset(ctx, id, reset7dUnix, nowUnix); suppress {
			return true
		}
	}
	return false
}

// triggerOrInspectAutoReset claims and starts a reset, or returns the record that blocked the claim as
// just read from KV. The bool reports whether a concurrent usage-limit 429 must not disable the account.
func (s *Service) triggerOrInspectAutoReset(ctx context.Context, id, reset7dUnix, nowUnix int64) (autoResetRecord, bool) {
	if s == nil || id <= 0 || s.host() == nil || s.shuttingDown.Load() {
		return autoResetRecord{}, false
	}
	policy := s.ResolvePolicy(id)
	remDays, ok := qualifiesForAutoReset(policy, 100, reset7dUnix, nowUnix)
	if !ok {
		return autoResetRecord{}, false
	}

	if s.localResetFlight(id) != nil {
		return autoResetRecord{State: autoResetStateInflight}, true
	}

	rec, claimed := s.tryClaimAutoReset(ctx, id, reset7dUnix, nowUnix)
	if !claimed {
		suppress := rec.activeInflight(nowUnix) ||
			(sameResetCycle(rec.CycleResetAt, reset7dUnix) && rec.inPostDoneGrace(nowUnix))
		return rec, suppress
	}
	doneCh := s.registerLocalResetFlight(id)
	if !s.goBackground(func(bctx context.Context) {
		defer s.finishLocalResetFlight(id, doneCh)
		s.runAutoResetWorker(bctx, id, rec, remDays)
	}) {
		s.finishLocalResetFlight(id, doneCh)
		return autoResetRecord{}, false
	}
	return rec, true
}

func (s *Service) tryClaimAutoReset(ctx context.Context, id, reset7dUnix, nowUnix int64) (autoResetRecord, bool) {
	kv, err := s.kv()
	if err != nil {
		return autoResetRecord{}, false
	}
	key := accountKey(id)
	for range 3 {
		raw, found, err := kv.Get(ctx, KVAutoResetNamespace, key)
		if err != nil {
			s.log().Warn("codex: read auto_reset state", "account_id", id, "error", err.Error())
			return autoResetRecord{}, false
		}
		var cur autoResetRecord
		validCur := found && len(raw) > 0 && json.Unmarshal(raw, &cur) == nil
		next, blocked := s.prepareAutoResetClaimCandidate(id, cur, validCur, reset7dUnix, nowUnix)
		if blocked {
			return cur, false
		}
		nextBytes, _ := json.Marshal(next)
		r, casErr := pluginsdk.KVCompareAndSwap(ctx, kv, KVAutoResetNamespace, key, pluginsdk.KVCASRequest{
			ExpectFound: found,
			Expect:      raw,
			Value:       nextBytes,
		})
		if casErr != nil {
			return s.recoverAutoResetCASClaim(ctx, kv, id, next.AttemptID, casErr)
		}
		if r.Swapped {
			s.setLocalResetState(id, next)
			s.publishAutoResetBroadcast(ctx, id)
			return next, true
		}
	}
	return autoResetRecord{}, false
}

func (s *Service) prepareAutoResetClaimCandidate(id int64, cur autoResetRecord, validCur bool, reset7dUnix, nowUnix int64) (autoResetRecord, bool) {
	if !validCur {
		s.clearLocalResetState(id)
	}
	redeemReqID := ""
	failCount := 0
	if validCur {
		s.setLocalResetState(id, cur)
		if cur.blocksCycleClaim(reset7dUnix, nowUnix) {
			return autoResetRecord{}, true
		}
		if sameResetCycle(cur.CycleResetAt, reset7dUnix) {
			switch cur.State {
			case autoResetStateInflight:
				redeemReqID, failCount = cur.RedeemRequestID, cur.FailCount
			case autoResetStateFailed:
				failCount = cur.effectiveFailCount()
			}
		}
	}
	if redeemReqID == "" {
		redeemReqID = codexprim.NewUUIDv4()
	}
	return autoResetRecord{
		CycleResetAt:    reset7dUnix,
		State:           autoResetStateInflight,
		AttemptID:       codexprim.NewUUIDv4(),
		RedeemRequestID: redeemReqID,
		LeaseUntil:      nowUnix + autoResetLeaseSec,
		UpdatedAt:       nowUnix,
		FailCount:       failCount,
	}, false
}

func (s *Service) recoverAutoResetCASClaim(ctx context.Context, kv pluginsdk.KV, id int64, attemptID string, casErr error) (autoResetRecord, bool) {
	if chk, ok := s.readAutoResetFromKV(ctx, kv, id); ok && chk.AttemptID == attemptID {
		s.setLocalResetState(id, chk)
		s.publishAutoResetBroadcast(ctx, id)
		return chk, true
	}
	s.log().Warn("codex: claim auto_reset lease", "account_id", id, "error", casErr.Error())
	return autoResetRecord{}, false
}

func (s *Service) runAutoResetWorker(parentCtx context.Context, id int64, claim autoResetRecord, remDays float64) {
	wctx, cancel := context.WithTimeout(parentCtx, resetLockTTL)
	defer cancel()

	if !sleepWithCtx(wctx, s.autoResetDelay) {
		return
	}
	if s.executeResetConsume == nil {
		s.releaseInflightAutoResetClaim(wctx, id, claim.AttemptID)
		return
	}

	res, err := s.executeAutoResetWithRetry(wctx, id, claim.RedeemRequestID)
	if res.Busy {
		s.releaseInflightAutoResetClaim(wctx, id, claim.AttemptID)
		return
	}
	if err != nil {
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateFailed, HistoryKindResetFailed, "", 0, remDays, textutil.Clip(err.Error(), 200))
		return
	}

	switch res.Outcome {
	case OutcomeReset, OutcomeAlreadyRedeemed:
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateDone, HistoryKindResetOK, res.Outcome, res.WindowsReset, remDays, "")
	case OutcomeNoCredit:
		s.StoreResetCount(wctx, id, 0)
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateNoCredit, HistoryKindResetNoCredit, OutcomeNoCredit, 0, remDays, "")
	case OutcomeNothingToReset:
		s.clearObservedWindows(id)
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateNothing, HistoryKindResetNothing, OutcomeNothingToReset, 0, remDays, "")
	default:
		clipped := textutil.Clip(res.Outcome, 64)
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateFailed, HistoryKindResetFailed, clipped, 0, remDays, "unknown reset outcome: "+clipped)
	}
}

func (s *Service) executeAutoResetWithRetry(ctx context.Context, id int64, redeemReqID string) (AutoResetConsumeResult, error) {
	res, err := s.executeResetConsume(ctx, id, redeemReqID)
	if err != nil || !res.Busy || s.autoResetDelay <= 0 {
		return res, err
	}
	for range 2 {
		if !sleepWithCtx(ctx, 150*time.Millisecond) {
			return AutoResetConsumeResult{Busy: true}, nil
		}
		res, err = s.executeResetConsume(ctx, id, redeemReqID)
		if err != nil || !res.Busy {
			return res, err
		}
	}
	return res, err
}

func (s *Service) finishAutoResetAttempt(
	ctx context.Context,
	id int64,
	claim autoResetRecord,
	newState, histKind, outcome string,
	windows int,
	remDays float64,
	detail string,
) {
	nowUnix := s.now().Unix()
	failCount := 0
	if newState == autoResetStateFailed {
		failCount = claim.FailCount + 1
	}
	rec := autoResetRecord{
		CycleResetAt:    claim.CycleResetAt,
		State:           newState,
		AttemptID:       claim.AttemptID,
		RedeemRequestID: claim.RedeemRequestID,
		LeaseUntil:      0,
		UpdatedAt:       nowUnix,
		QuotaRecovered:  newState == autoResetStateDone && s.observed7dKnownUnder100(id, nowUnix),
		FailCount:       failCount,
	}
	s.storeAutoResetState(ctx, id, rec)
	s.AppendAutoHistory(ctx, id, AutoHistoryEntry{
		TS:            nowUnix,
		Kind:          histKind,
		Outcome:       outcome,
		WindowsReset:  windows,
		CycleResetAt:  claim.CycleResetAt,
		RemainingDays: round1(remDays),
		Detail:        detail,
	})
}
