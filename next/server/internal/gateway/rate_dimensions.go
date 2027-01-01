package gateway

import "github.com/Sub2API-Devs/sup2api/next/server/internal/core"

// CallerDimension is one level the callers of the gateway are limited by:
// Resolve names the subject of Scope the request counts for and its caps (0 =
// unlimited); false when the request has none there.
type CallerDimension struct {
	Scope   string
	Resolve func(p *core.APIKeyPrincipal) (id int64, caps core.RateLimits, ok bool)
}

// CallerDimensions are the levels every request is counted and capped at
// before its hooks run (rate_tracker.go, CONTRACTS §60.5). A level more is a
// line more here: its slots and minute windows are taken, given back and
// settled with the others, in the same scripts. Resolve sees the
// authenticated key only and a subject is an integer ID, so this covers levels
// the principal carries or can carry (user, apikey, later group, segment or
// owner); one named by a string or by the request, such as the client IP,
// first needs more input to Resolve and another kind of ID. A subject without
// caps is counted too, so the console shows its current use.
var CallerDimensions = []CallerDimension{
	{Scope: core.UserSlots, Resolve: func(p *core.APIKeyPrincipal) (int64, core.RateLimits, bool) {
		return p.UserID, p.UserLimits, p.UserID > 0
	}},
	{Scope: core.KeySlots, Resolve: func(p *core.APIKeyPrincipal) (int64, core.RateLimits, bool) {
		return p.KeyID, p.KeyLimits, p.KeyID > 0
	}},
	// The whole site, for the operator's dashboard: counted, never capped.
	{Scope: core.GlobalSlots, Resolve: func(p *core.APIKeyPrincipal) (int64, core.RateLimits, bool) {
		return core.GlobalSubjectID, core.RateLimits{}, p != nil
	}},
}

// callerTargets are the subjects of dims that p's requests count for.
func callerTargets(dims []CallerDimension, p *core.APIKeyPrincipal) []core.RateTarget {
	targets := make([]core.RateTarget, 0, len(dims))
	for _, d := range dims {
		if id, caps, ok := d.Resolve(p); ok {
			targets = append(targets, core.RateTarget{Scope: d.Scope, ID: id, RateLimits: caps})
		}
	}
	return targets
}

// slotTargets are the slots of the requests in flight of targets.
func slotTargets(targets []core.RateTarget) []core.SlotTarget {
	slots := make([]core.SlotTarget, len(targets))
	for i, t := range targets {
		slots[i] = core.SlotTarget{Kind: t.Scope, ID: t.ID, Limit: t.Concurrency}
	}
	return slots
}
