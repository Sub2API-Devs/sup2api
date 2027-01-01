package gateway

import (
	"cmp"
	"context"
	"log/slog"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// pick chooses the next account and takes its slots: the session's bound account
// (pickBound), else one of the candidates in order (pickInOrder), else the one
// whose queue the request waited in. It returns busy when candidates exist but
// none could be used right now.
func (c *call) pick(ctx context.Context, excluded map[int64]bool) (*core.AccountRef, func(), bool, *gwError) {
	cands, gwe := c.allowedCandidates(ctx)
	if gwe == nil {
		cands, gwe = c.widenPool(ctx, cands, excluded)
	}
	if gwe != nil {
		return nil, nil, false, gwe
	}
	ref, release, underLimits := c.pickBound(ctx, cands, excluded)
	switch {
	case ref != nil:
		return ref, release, false, nil
	case ctx.Err() != nil:
		// The client left, say while queueing for its bound account.
		return nil, nil, false, nil
	case c.sticky != nil && c.sticky.refused:
		// CONTRACTS §18.1: a stick rule does not leave a bound account that
		// has no room, it answers 429; nor does a request that queued for its
		// bound account and could not get in, whatever the rule.
		return nil, nil, true, nil
	}
	if cands, gwe = c.widenPool(ctx, cands, excluded); gwe != nil {
		return nil, nil, false, gwe
	}
	for ctx.Err() == nil {
		ref, release, full, busy := c.pickInOrder(ctx, cands, excluded, underLimits)
		if ref != nil {
			return ref, release, false, nil
		}
		target := c.queueTarget(ctx, full)
		if target == nil {
			return nil, nil, busy, nil
		}
		claim := c.accountClaim(target)
		claim.MaxWaiting = c.gw.QueueFallbackMaxWaiting
		release, _, w := c.waitForAccount(ctx, target, claim, c.gw.queueFallbackWait())
		if w != waitGranted {
			return nil, nil, true, nil
		}
		if c.confirmPick(ctx, target, release, excluded) {
			return target, release, false, nil
		}
		// Its plugin refused it after the wait: the others may have room by now.
	}
	return nil, nil, false, nil
}

// pickInOrder takes the first candidate that has room: by priority, higher
// first, and within a priority by route grade, native first (CONVERT-MATRIX
// §5.2), with weighted random order inside a (priority, grade) tier (CONTRACTS
// §18), over the priority/weight the scheduler.rank plugins left for this
// request (CONTRACTS §24). The account a bridged session was last on comes
// before all of them, those at a rate limit after; underLimits is an account
// known not to be at one for this session, whatever the shared usage says. A
// converting route converts the request only when one of its accounts comes up
// (usable). When none has room, full are those that could serve the request but
// for their slots, and busy adds those that could but for their limits: not the
// ones refused for their conversion or live availability.
func (c *call) pickInOrder(ctx context.Context, cands []core.AccountRef, excluded map[int64]bool, underLimits int64) (ref *core.AccountRef, release func(), full []core.AccountRef, busy bool) {
	exhausted := c.exhausted(ctx, cands, excluded)
	delete(exhausted, underLimits)
	ref, release = c.preferredAccount(ctx, cands, excluded, exhausted)
	if ref != nil || ctx.Err() != nil {
		return ref, release, nil, false
	}
	pool, limited := c.rankedPool(ctx, cands, excluded, exhausted)
	queued := c.queuedAccounts(ctx)
	pool = c.orderPick(pool, queued)
	ref, release = c.take(ctx, pool, excluded)
	if ref == nil && len(limited) > 0 && ctx.Err() == nil {
		// One of them may be under its limits again: only what is at them now
		// is busy.
		again := c.orderPick(c.underLimits(ctx, limited), queued)
		ref, release = c.take(ctx, again, excluded)
		pool = append(pool, again...)
	}
	if ref != nil || ctx.Err() != nil {
		return ref, release, nil, false
	}
	usable := func(r core.AccountRef) bool { return !excluded[r.ID] && c.usable(ctx, &r) }
	full = slices.DeleteFunc(pool, func(r core.AccountRef) bool { return !usable(r) })
	return nil, nil, full, len(full) > 0 || slices.ContainsFunc(limited, usable)
}

// rankedPool is cands without the accounts this request cannot or may not go
// to, those at a rate limit apart, with the priority/weight plugins rewrote for
// this request (CONTRACTS §24); everything after still gates them. A plugin's
// weight 0 takes the account out of this request for good: the ranking is
// computed once and reused by failover, so a zeroed account is not tried
// when its tier's weighted accounts failed, are rate-limited or busy, the
// request moves on to the next tier (§24.3). A plugin that
// wants a tier it zeroed entirely split evenly gives each account 1.
func (c *call) rankedPool(ctx context.Context, cands []core.AccountRef, excluded, exhausted map[int64]bool) (pool, limited []core.AccountRef) {
	over := c.rankOverrides(ctx, cands)
	c.readBalance(ctx, cands)
	pool = make([]core.AccountRef, 0, len(cands))
	for i := range cands {
		if excluded[cands[i].ID] {
			continue
		}
		if !c.routed(&cands[i]) {
			c.skipAccount(cands[i].ID, core.SchedConversionRefused, "")
			continue
		}
		ref := cands[i]
		if o, ok := over[ref.ID]; ok {
			if o.weight == 0 {
				c.skipAccount(ref.ID, core.SchedRankExcluded, "")
				continue
			}
			ref.Priority, ref.Weight = o.priority, o.weight
		}
		if exhausted[ref.ID] {
			c.skipAccount(ref.ID, core.SchedRateLimited, "")
			limited = append(limited, ref)
			continue
		}
		pool = append(pool, ref)
	}
	return pool, limited
}

// orderPick orders pool as orderPool does, the accounts others queue for
// last: admission lets the request in only where those queueing cannot use
// the room, say held back by their model's cap.
func (c *call) orderPick(pool []core.AccountRef, queued map[int64]int) []core.AccountRef {
	var last []core.AccountRef
	if len(queued) > 0 {
		waitedFor := func(r core.AccountRef) bool { return queued[r.ID] > 0 }
		last = slices.DeleteFunc(slices.Clone(pool), func(r core.AccountRef) bool { return !waitedFor(r) })
		pool = slices.DeleteFunc(pool, waitedFor)
	}
	c.orderPool(pool)
	c.orderPool(last)
	pool = append(pool, last...)
	if c.balance != nil && len(pool) > 0 {
		c.balance.recorded = true // later orderings of the request do not record
	}
	return pool
}

// take takes the first account of pool, in order, that has room and passes any
// live availability confirmation; nil when none has.
func (c *call) take(ctx context.Context, pool []core.AccountRef, excluded map[int64]bool) (*core.AccountRef, func()) {
	ref, release, skipped := c.tryAccounts(ctx, pool, pool, excluded, c.g.d.Slots.InUseMany)
	if ref == nil && len(skipped) > 0 && ctx.Err() == nil {
		// One of them may have just got room: only what is full now is busy.
		ref, release, _ = c.tryAccounts(ctx, skipped, pool, excluded, c.g.d.Slots.InUseNow)
	}
	return ref, release
}

// slotCounts reads the slots of kind in use of each of ids.
type slotCounts func(ctx context.Context, kind string, ids []int64) (map[int64]int, error)

// tryAccounts takes the first account of tries, in order, that has room and
// passes confirmPick. Once one was refused for concurrency it passes over those
// inUse finds full and returns them; when that cannot be read it tries every
// account. It asks for all of pool, not only what is left to try, so that
// requests picking from the same accounts ask the same question.
func (c *call) tryAccounts(ctx context.Context, tries, pool []core.AccountRef, excluded map[int64]bool, inUse slotCounts) (*core.AccountRef, func(), []core.AccountRef) {
	var skipped []core.AccountRef
	var full map[int64]bool
	asked := false
	for i := range tries {
		ref := &tries[i]
		if !c.usable(ctx, ref) {
			c.skipAccount(ref.ID, core.SchedConversionRefused, "")
			continue
		}
		if full[ref.ID] {
			c.skipAccount(ref.ID, core.SchedConcurrencyFull, "")
			skipped = append(skipped, *ref)
			continue
		}
		release, v := c.acquireAccount(ctx, ref)
		if v == core.AdmissionGranted {
			picked := *ref // not to keep the pool while the request runs
			if !c.confirmPick(ctx, &picked, release, excluded) {
				if ctx.Err() != nil {
					return nil, nil, nil
				}
				continue
			}
			return &picked, release, skipped
		}
		c.skipAccount(ref.ID, skipReason(v), "")
		if !asked && i+1 < len(tries) {
			asked = true
			full = c.fullAccounts(ctx, pool, inUse)
			skipped = make([]core.AccountRef, 0, len(full))
		}
	}
	return nil, nil, skipped
}

// fullAccounts are the accounts of pool with a slot the call's model needs at
// its cap, by inUse; none when that cannot be read.
func (c *call) fullAccounts(ctx context.Context, pool []core.AccountRef, inUse slotCounts) map[int64]bool {
	capped := map[string][]int64{}
	limits := map[string][]int{}
	for i := range pool {
		for _, s := range c.accountSlots(&pool[i]) {
			if s.Limit <= 0 {
				continue
			}
			capped[s.Kind] = append(capped[s.Kind], pool[i].ID)
			limits[s.Kind] = append(limits[s.Kind], s.Limit)
		}
	}
	full := map[int64]bool{}
	for kind, ids := range capped {
		used, err := inUse(ctx, kind, ids)
		if err != nil {
			slog.WarnContext(ctx, "gateway: read slots in use", "kind", kind, "err", err)
			return nil
		}
		for i, id := range ids {
			if used[id] < limits[kind][i] {
				continue
			}
			full[id] = true
		}
	}
	return full
}

// orderPool sorts the pool by priority, higher first, then by route grade,
// better first, each (priority, grade) tier in weighted random order over the
// weights the loads and the core balancing give it (balance.go).
func (c *call) orderPool(pool []core.AccountRef) {
	grade := func(r *core.AccountRef) convert.Grade { return c.route(r).grade }
	slices.SortStableFunc(pool, func(a, b core.AccountRef) int {
		return cmp.Or(cmp.Compare(b.Priority, a.Priority), cmp.Compare(grade(&a), grade(&b)))
	})
	for i := 0; i < len(pool); {
		j := i + 1
		for j < len(pool) && pool[j].Priority == pool[i].Priority && grade(&pool[j]) == grade(&pool[i]) {
			j++
		}
		weightedOrder(pool[i:j], c.tierWeights(pool[i:j]), c.g.randFloat)
		i = j
	}
}

// queuedAccounts are the accounts requests queue for, which a request without
// a binding tries last rather than add to their queue while other accounts
// have room. With both queues off nobody queues; a bound request, a retry on
// its account and a token count do not read them; a failed read leaves none
// out: admission has the last word.
func (c *call) queuedAccounts(ctx context.Context) map[int64]int {
	if c.tokenCounting() || c.failureState.same != nil || (c.sticky != nil && c.sticky.bound != 0) || !c.gw.queueing() {
		return nil
	}
	waiting, err := c.g.d.Queue.Waiting(ctx)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read account queues", "err", err)
		return nil
	}
	return waiting
}
