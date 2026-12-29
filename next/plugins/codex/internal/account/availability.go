package account

import (
	"context"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	availReasonCreditsDisabled  = "credits_disabled"
	availReasonCreditsExhausted = "credits_exhausted"
)

// CheckModelAvailability answers for models whose own quota is used up on an account first, then
// shields accounts from silent Credits deductions when
// auto_credits is disabled and skips 100%-full accounts whose Credits balance
// is known to be exhausted.
func (s *Service) CheckModelAvailability(
	ctx context.Context,
	in *pluginv1.CheckModelAvailabilityRequest,
) (*pluginv1.CheckModelAvailabilityResponse, error) {
	candidates := in.GetCandidates()
	if len(candidates) == 0 {
		return &pluginv1.CheckModelAvailabilityResponse{}, nil
	}
	now := s.now()
	nowUnix := in.GetNowUnix()
	if nowUnix <= 0 {
		nowUnix = now.Unix()
	}
	out := s.hub.Gate.EvaluateCandidates(ctx, in, now)
	free := make([]int64, 0, len(candidates))
	for i, c := range candidates {
		if id := c.GetAccountId(); id > 0 && !gateBlocked(out.GetResults()[i]) {
			free = append(free, id)
		}
	}
	if len(free) > 0 && s.needsPolicySync(free, now) {
		s.SyncAccountPolicies(ctx)
	}
	for i, c := range candidates {
		if !gateBlocked(out.GetResults()[i]) {
			out.Results[i] = s.evaluateCandidateAvailability(ctx, c, nowUnix)
		}
	}
	return out, nil
}

func gateBlocked(r *pluginv1.ModelAvailability) bool {
	return r.GetState() == pluginv1.ModelAvailability_UNAVAILABLE
}

func (s *Service) evaluateCandidateAvailability(
	ctx context.Context,
	c *pluginv1.ModelAvailabilityCandidate,
	nowUnix int64,
) *pluginv1.ModelAvailability {
	id := c.GetAccountId()
	w5h, w7d := s.effectiveCandidateWindows(id, c.GetQuota(), nowUnix)
	full5h := isWindowFull(w5h, nowUnix)
	full7d := isWindowFull(w7d, nowUnix)
	if !full5h && !full7d {
		return availabilityAnswer(c, pluginv1.ModelAvailability_AVAILABLE, "", 0)
	}

	blockingResetUnix := int64(0)
	if full5h {
		blockingResetUnix = w5h.ResetsAtUnix
	}
	if full7d && w7d.ResetsAtUnix > blockingResetUnix {
		blockingResetUnix = w7d.ResetsAtUnix
	}

	policy := s.ResolvePolicy(id)
	if full7d && policy.EffectiveAutoReset {
		s.triggerFull7dAutoResetRefreshAsync(id, nowUnix)
	}
	if !policy.EffectiveAutoCredits {
		s.recordCreditsModeEventAsync(id, HistoryKindCreditsShielded, blockingResetUnix, nowUnix)
		return availabilityAnswer(c, pluginv1.ModelAvailability_UNAVAILABLE, availReasonCreditsDisabled, blockingResetUnix)
	}
	if snap, ok := s.loadAccountCredits(ctx, id); ok && !snap.Usable() {
		return availabilityAnswer(c, pluginv1.ModelAvailability_UNAVAILABLE, availReasonCreditsExhausted, blockingResetUnix)
	}
	s.recordCreditsModeEventAsync(id, HistoryKindCreditsActive, blockingResetUnix, nowUnix)
	return availabilityAnswer(c, pluginv1.ModelAvailability_AVAILABLE, "", 0)
}

func (s *Service) triggerFull7dAutoResetRefreshAsync(id, nowUnix int64) {
	if s == nil || id <= 0 || s.host() == nil {
		return
	}
	s.shieldMu.Lock()
	if s.shieldRefreshInflight[id] {
		s.shieldMu.Unlock()
		return
	}
	if lastAt, ok := s.autoResetRefreshAt[id]; ok && nowUnix-lastAt < autoResetRefreshDebounce {
		s.shieldMu.Unlock()
		return
	}
	s.autoResetRefreshAt[id] = nowUnix
	s.shieldRefreshInflight[id] = true
	s.shieldMu.Unlock()

	if !s.goBackground(func(bctx context.Context) {
		defer s.clearShieldRefreshFlight(id)
		if !sleepWithCtx(bctx, s.shieldRefreshDelay) {
			return
		}
		s.clearObservedWindows(id)
		_ = s.RefreshUsage(bctx, id)
	}) {
		s.clearShieldRefreshFlight(id)
	}
}

func isWindowFull(w *observedWindow, nowUnix int64) bool {
	return w != nil && !w.UtilizationUnknown && w.Utilization >= 100 && w.ResetsAtUnix > nowUnix
}

func (s *Service) effectiveCandidateWindows(
	id int64,
	snap *pluginv1.AccountQuotaSnapshot,
	nowUnix int64,
) (w5h, w7d *observedWindow) {
	snapUpdatedAt := snap.GetUpdatedAtUnix()
	var cand5h, cand7d *observedWindow
	for _, w := range snap.GetWindows() {
		if w == nil {
			continue
		}
		ow := &observedWindow{
			Key:                w.GetKey(),
			Utilization:        w.GetUtilization(),
			UtilizationUnknown: w.GetUtilizationUnknown(),
			ResetsAtUnix:       w.GetResetsAtUnix(),
			ObservedAtUnix:     snapUpdatedAt,
		}
		switch w.GetKey() {
		case "5h":
			cand5h = ow
		case "7d":
			cand7d = ow
		}
	}

	var mem5h, mem7d *observedWindow
	if s != nil && id > 0 {
		s.obsMu.RLock()
		if wm := s.observedWindows[id]; wm != nil {
			if v, ok := wm["5h"]; ok {
				cp := v
				mem5h = &cp
			}
			if v, ok := wm["7d"]; ok {
				cp := v
				mem7d = &cp
			}
		}
		s.obsMu.RUnlock()
	}
	return mergeCandidateAndObservedWindow(cand5h, mem5h, nowUnix), mergeCandidateAndObservedWindow(cand7d, mem7d, nowUnix)
}

func mergeCandidateAndObservedWindow(cand, mem *observedWindow, nowUnix int64) *observedWindow {
	if mem == nil || (mem.ResetsAtUnix > 0 && mem.ResetsAtUnix <= nowUnix) {
		return cand
	}
	if cand == nil || cand.UtilizationUnknown {
		return mem
	}
	if mem.ObservedAtUnix > 0 && cand.ObservedAtUnix > 0 && mem.ObservedAtUnix >= cand.ObservedAtUnix {
		return mem
	}
	if (cand.ResetsAtUnix == 0 || sameResetCycle(cand.ResetsAtUnix, mem.ResetsAtUnix)) && mem.Utilization > cand.Utilization {
		return mem
	}
	return cand
}

func availabilityAnswer(
	c *pluginv1.ModelAvailabilityCandidate,
	state pluginv1.ModelAvailability_State,
	reason string,
	retryAtUnix int64,
) *pluginv1.ModelAvailability {
	return &pluginv1.ModelAvailability{
		AccountId:   c.GetAccountId(),
		Model:       c.GetModel(),
		State:       state,
		Reason:      reason,
		RetryAtUnix: retryAtUnix,
	}
}
