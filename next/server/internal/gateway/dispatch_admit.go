package gateway

import (
	"context"
	"log/slog"
	"strings"

	"github.com/google/uuid"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// tokenCounting reports a token counting request. It generates nothing, so it
// consumes nothing: no key or account concurrency, no RPM or TPM, no quota, and
// a failed count says nothing about the account, which keeps its state
// (2026-11-04). An account that is cooling or disabled still does not serve it.
// It has nothing to do with sticky sessions: the account is picked by weight,
// and no binding is read or written (resolveSticky).
func (c *call) tokenCounting() bool {
	return strings.HasSuffix(c.ep.Protocol, ".count_tokens")
}

// accountSlots are the slots a request for the call's model takes on ref:
// the account's, that of the model list holding the model (CONTRACTS §68),
// and the model's own, uncapped, which only counts it for the per-model
// breakdown of GET /accounts/:id/rate-models.
func (c *call) accountSlots(ref *core.AccountRef) []core.SlotSpec {
	out := []core.SlotSpec{{Kind: "account", Limit: ref.MaxConcurrency}}
	if l := ref.ModelLimitFor(c.model); l != nil {
		out = append(out, core.SlotSpec{Kind: core.ModelLimitSlots(l.Key()), Limit: l.MaxConcurrency})
	}
	if c.model != "" {
		out = append(out, core.SlotSpec{Kind: core.ModelSlots(c.model)})
	}
	return out
}

// accountClaim is a new claim to ref's slots. A retry on the account the
// request was just on had its turn: it does not queue behind others.
func (c *call) accountClaim(ref *core.AccountRef) core.AccountClaim {
	return core.AccountClaim{ID: c.rid + ":" + uuid.NewString(), AccountID: ref.ID, Slots: c.accountSlots(ref),
		IgnoreQueue: c.failureState.same != nil && c.failureState.same.ID == ref.ID}
}

// acquireAccount takes ref's slots unless one is full or the room belongs to
// requests queueing for it.
func (c *call) acquireAccount(ctx context.Context, ref *core.AccountRef) (func(), core.AdmissionVerdict) {
	release, adm, _ := c.admit(ctx, c.accountClaim(ref))
	return release, adm.Verdict
}

// admit asks for claim's slots and keeps the context of their lease. A claim
// whose answer failed is given up: the slots it may have taken go back.
func (c *call) admit(ctx context.Context, claim core.AccountClaim) (func(), core.Admission, error) {
	if c.tokenCounting() {
		c.slotCtx = ctx
		return func() {}, core.Admission{Verdict: core.AdmissionGranted}, nil
	}
	adm, err := c.g.d.Queue.Acquire(ctx, claim)
	if err != nil {
		slog.WarnContext(ctx, "gateway: acquire account slots", "account", claim.AccountID, "err", err)
		c.g.d.Queue.Leave(claim)
		return nil, adm, err
	}
	if adm.Verdict != core.AdmissionGranted {
		return nil, adm, nil
	}
	c.slotCtx = adm.Lease
	return adm.Release, adm, nil
}

// skipReason is the scheduling trace's reason for an account not admitted.
func skipReason(v core.AdmissionVerdict) string {
	if v == core.AdmissionQueued {
		return core.SchedQueued
	}
	return core.SchedConcurrencyFull
}

// admitRate asks the limiter to admit one request of the call's model and
// session on ref, reserving its estimated tokens where a TPM cap applies, and
// keeps the hold its tokens settle against.
func (c *call) admitRate(ref *core.AccountRef) (bool, error) {
	if c.g.d.Limiter == nil || c.tokenCounting() {
		return true, nil
	}
	c.releaseAccountHold(c.slotCtx)
	tokens := int64(0)
	if l := ref.ModelLimitFor(c.model); ref.TPMLimit > 0 || (l != nil && l.TPMLimit > 0) {
		tokens = c.rateTokens(c.slotCtx)
	}
	hold, ok, err := c.g.d.Limiter.Reserve(c.slotCtx, *ref, c.model, c.session, tokens)
	if ok && err == nil {
		c.accountHold, c.sessionAt = &hold, hold.At
	}
	return ok, err
}
