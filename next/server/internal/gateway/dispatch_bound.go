package gateway

import (
	"cmp"
	"context"
	"log/slog"
	"math"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// pickBound honours the session's binding, once per request and binding: its
// account, nil when there is none to honour or it does not serve now. A bound
// account that is absent from the schedulable set for this request loses the
// binding unless it is merely cooling down, and so does one its plugin refuses
// live. underLimits is the bound account when the shared usage has it at a
// limit that does not hold for this session, say because it already counts in a
// full session cap; else 0.
func (c *call) pickBound(ctx context.Context, cands []core.AccountRef, excluded map[int64]bool) (ref *core.AccountRef, release func(), underLimits int64) {
	s := c.sticky
	if s == nil || s.tried {
		return nil, nil, 0
	}
	s.tried = true
	if s.bound == 0 || excluded[s.bound] {
		return nil, nil, 0
	}
	if i := slices.IndexFunc(cands, func(r core.AccountRef) bool { return r.ID == s.bound }); i >= 0 {
		ref = &cands[i]
	} else {
		ref = c.boundNow(ctx, s)
	}
	// An unusable type (request not convertible, or refused by the
	// account's loss policy) keeps the binding; an exhausted rate window
	// counts as "no free slot".
	if ref == nil || !c.usable(ctx, ref) {
		return nil, nil, 0
	}
	if c.exhausted(ctx, []core.AccountRef{*ref}, nil)[ref.ID] {
		if c.stillExhausted(ctx, ref) {
			c.skipAccount(ref.ID, core.SchedRateLimited, "")
			s.refused = s.rule.OnFailure == onFailureStick
			return nil, nil, 0
		}
		underLimits = ref.ID
	}
	if release = c.takeBound(ctx, ref, excluded); release == nil {
		return nil, nil, underLimits
	}
	if c.confirmPick(ctx, ref, release, excluded) {
		s.hit = ref.ID
		return ref, release, underLimits
	}
	if ctx.Err() == nil {
		c.dropBinding(ctx, s)
	}
	return nil, nil, underLimits
}

// takeBound takes the slots of the session's bound account, queueing for them
// where that is on; nil when the request did not get them.
func (c *call) takeBound(ctx context.Context, bound *core.AccountRef, excluded map[int64]bool) func() {
	claim := c.accountClaim(bound)
	claim.MaxWaiting = c.gw.QueueStickyMaxWaiting
	// A WebSocket turn cannot wait, nor go to another account mid-session.
	claim.IgnoreQueue = claim.IgnoreQueue || c.ep.WebSocket()
	release, v, w := c.waitForAccount(ctx, bound, claim, c.gw.queueStickyWait())
	switch w {
	case waitGranted:
		return release
	case waitUnavailable:
		c.skipAccount(bound.ID, core.SchedNotSchedulable, "")
		excluded[bound.ID] = true
	default:
		c.skipAccount(bound.ID, skipReason(v), "")
		// A request that queued for its account and could not get in (the
		// queue was full, the wait ran out, the node began draining)
		// answers 429 whatever the rule: the session stays where its
		// prompt cache is (2026-12-22).
		c.sticky.refused = w.gaveUp() || c.sticky.rule.OnFailure == onFailureStick
	}
	return nil
}

// boundNow is the session's account when the request was not offered it but
// would be now, its cooldown over. Otherwise, unless it is merely cooling
// down, the account is out of the set for this request: disabled, deleted,
// unschedulable, moved, out of quota, or of a type that cannot serve this
// endpoint. The next account takes the session; only the binding keeps its
// requests from scattering, and a request that overflows does not move it.
func (c *call) boundNow(ctx context.Context, s *stickySession) *core.AccountRef {
	if cooling, err := c.g.d.Accounts.IsCoolingDown(ctx, s.bound); err != nil || cooling {
		return nil
	}
	ref, err := c.offeredNow(ctx, s.bound)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read the bound account again", "account", s.bound, "err", err)
		return nil
	}
	if ref == nil {
		c.dropBinding(ctx, s)
	}
	return ref
}

// offeredNow is account id as the request would be offered it now, nil when
// it would not.
func (c *call) offeredNow(ctx context.Context, id int64) (*core.AccountRef, error) {
	refs, err := c.g.d.Accounts.Candidates(ctx, c.principal.Group.ID, c.routeKeys)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(refs, func(r core.AccountRef) bool { return r.ID == id })
	if i < 0 || !c.candidateEligible(&refs[i]) {
		return nil, nil
	}
	// The precheck of the request's accounts did not see this one; its trace
	// stays that of those. An earlier verdict of this request does not count:
	// the session may have moved here because the account came back.
	verdict := c.judgeAvailability(ctx, refs[i:i+1])[id]
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if verdict.blocked {
		return nil, nil
	}
	// The failure policy may keep a retry off it.
	allowed, err := c.policyCandidates(ctx, refs[i:i+1])
	if err != nil || len(allowed) == 0 {
		return nil, err
	}
	picked := allowed[0]
	return &picked, nil
}

// exhausted asks the limiter which candidates reached a rate limit. Limiter
// failures do not block scheduling.
func (c *call) exhausted(ctx context.Context, cands []core.AccountRef, excluded map[int64]bool) map[int64]bool {
	lim := c.g.d.Limiter
	if lim == nil || c.tokenCounting() {
		return nil
	}
	var limited []core.AccountRef
	for i := range cands {
		if cands[i].Limited() && !excluded[cands[i].ID] {
			limited = append(limited, cands[i])
		}
	}
	if len(limited) == 0 {
		return nil
	}
	out, err := lim.Exhausted(ctx, limited, c.model, c.session)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read rate limits", "err", err)
		return nil
	}
	return out
}

// stillExhausted asks again, for what happened since exhausted did, whether
// ref reached a limit. When that cannot be read, admission has the last word.
func (c *call) stillExhausted(ctx context.Context, ref *core.AccountRef) bool {
	out, err := c.g.d.Limiter.ExhaustedNow(ctx, []core.AccountRef{*ref}, c.model, c.session)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read rate limits", "account", ref.ID, "err", err)
	}
	return out[ref.ID]
}

// underLimits are the accounts of limited that are under their limits by now.
func (c *call) underLimits(ctx context.Context, limited []core.AccountRef) []core.AccountRef {
	out, err := c.g.d.Limiter.ExhaustedNow(ctx, limited, c.model, c.session)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read rate limits", "err", err)
		return nil
	}
	return slices.DeleteFunc(slices.Clone(limited), func(r core.AccountRef) bool { return out[r.ID] })
}

// weightedDraw is an account's sort key in weightedOrder and the index the
// account comes from.
type weightedDraw struct {
	key  float64
	from int
}

// weightedOrder reorders grp by weighted random sampling without
// replacement: an account is drawn first with probability proportional to
// its weight w[i] (> 0). rnd yields [0,1).
//
// Each account gets an exponential variate of rate w[i], and the smallest of
// those is account i's with probability w[i] over the sum, at every rank, so
// one sort stands for all the draws (Efraimidis and Spirakis).
func weightedOrder(grp []core.AccountRef, w []float64, rnd func() float64) {
	if len(grp) < 2 {
		return
	}
	draws := make([]weightedDraw, len(grp))
	for i := range draws {
		// Log1p keeps the digits of a small u that 1-u would round away.
		draws[i] = weightedDraw{key: -math.Log1p(-rnd()) / w[i], from: i}
	}
	// Equal keys keep the input order.
	slices.SortFunc(draws, func(a, b weightedDraw) int {
		return cmp.Or(cmp.Compare(a.key, b.key), cmp.Compare(a.from, b.from))
	})
	// Moved in place, one cycle at a time: a second slice of these large
	// structs would be garbage on every pick.
	for i := range draws {
		first, at := grp[i], i
		for draws[at].from != i {
			next := draws[at].from
			grp[at], draws[at].from = grp[next], at
			at = next
		}
		grp[at], draws[at].from = first, at
	}
}
