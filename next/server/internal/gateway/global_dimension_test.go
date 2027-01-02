package gateway

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The whole site is counted over every user and never capped: a user at its
// own cap is refused without counting there, and the others go on however
// much is in flight (CONTRACTS §60.5).
func TestGlobalDimensionCountsEveryUserAndCapsNone(t *testing.T) {
	const otherUser = testUser + 1
	e := newLimitsEnv(t, core.RateLimits{}, core.RateLimits{RPM: 1})
	e.auth.change(func(a *fakeAuth) { a.keys[otherKey].UserID = otherUser })
	site := func() core.RateUsage { return e.usage(core.GlobalSlots, core.GlobalSubjectID) }
	for range 50 {
		e.occupied(core.GlobalSlots, core.GlobalSubjectID)
	}

	used := int64(0)
	for _, key := range []string{testKey, otherKey, otherKey} {
		rec := e.served(key)
		used += rec.Tokens.Throughput(rec.UsageSemantics)
	}
	e.refused(testKey, msgPerMinute, "63")

	if u := site(); used == 0 || u.RPM != 3 || u.TPM != used {
		t.Fatalf("site %+v, want 3 requests and %d tokens", u, used)
	}
	if a, b := e.usage(core.UserSlots, testUser), e.usage(core.UserSlots, otherUser); a.RPM != 1 || b.RPM != 2 {
		t.Fatalf("users %+v %+v", a, b)
	}
	if n := e.inFlight(core.GlobalSlots, core.GlobalSubjectID); n != 50 {
		t.Fatalf("%d in flight, want the 50 from outside", n)
	}
}

// A request in flight shows on the whole site until it ends.
func TestGlobalDimensionShowsRequestsInFlight(t *testing.T) {
	e := newLimitsEnv(t, core.RateLimits{}, core.RateLimits{})
	hold := make(chan struct{})
	for _, key := range []string{"acc-1", "acc-2", "acc-3"} {
		e.up.set(key, &upstreamRule{hold: hold})
	}
	inFlight := func() int { return e.inFlight(core.GlobalSlots, core.GlobalSubjectID) }
	done := make(chan result, 2)
	for _, key := range []string{testKey, otherKey} {
		go func() {
			done <- e.do("/v1/messages", body(testModel, true), map[string]string{"x-api-key": key})
		}()
	}
	waitFor(t, func() bool { return inFlight() == 2 })
	close(hold)
	for range 2 {
		if r := <-done; r.status != 200 {
			t.Fatalf("%d %s", r.status, r.body)
		}
		e.record()
	}
	waitFor(t, func() bool { return inFlight() == 0 })
}
