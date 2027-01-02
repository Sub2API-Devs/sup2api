package gateway

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/ratelimit"
)

// otherKey is a second key of testUser.
const otherKey = "sk-s2a-other-key"

// limitsEnv is a gateway on the cluster's slots and windows, whose testUser
// has the keys 5 (testKey) and 6 (otherKey).
type limitsEnv struct{ *env }

func newLimitsEnv(t *testing.T, user, key core.RateLimits) limitsEnv {
	t.Helper()
	e := limitsEnv{newEnv(t, func(e *env) { e.cslots, e.cqueue = clusterQueue(e.rdb, fakeNode{}) })}
	e.at(0)
	p := *e.auth.keys[testKey]
	p.KeyID = 6
	e.auth.keys[otherKey] = &p
	e.limit(user, key)
	return e
}

// limit sets the caps of the user, which both of its keys carry, and those of
// testKey.
func (e limitsEnv) limit(user, key core.RateLimits) {
	e.auth.change(func(a *fakeAuth) {
		for _, p := range a.keys {
			p.UserLimits = user
		}
		a.keys[testKey].KeyLimits = key
	})
}

// at sets the time of Redis to sec seconds after the start of a segment.
func (e limitsEnv) at(sec int) {
	e.mr.SetTime(time.Date(2026, 10, 26, 12, 0, 15+sec, 0, time.UTC))
}

func (e limitsEnv) as(key string) result {
	e.t.Helper()
	return e.do("/v1/messages", body(testModel, false), map[string]string{"x-api-key": key})
}

func (e limitsEnv) served(key string) *core.UsageRecord {
	e.t.Helper()
	if r := e.as(key); r.status != 200 {
		e.t.Fatalf("%s: %d %s", key, r.status, r.body)
	}
	return e.record()
}

func (e limitsEnv) refused(key, msg, retry string) {
	e.t.Helper()
	r := e.as(key)
	if r.status != 429 || r.json().Get("error.message").String() != msg || r.header.Get("Retry-After") != retry {
		e.t.Fatalf("want 429 %q after %s: %d after %s %s", msg, retry, r.status, r.header.Get("Retry-After"), r.body)
	}
	if rec := e.record(); rec.ErrorType != errTypeRateLimited {
		e.t.Fatalf("record error type %q", rec.ErrorType)
	}
}

func (e limitsEnv) usage(scope string, id int64) core.RateUsage {
	e.t.Helper()
	u, err := ratelimit.NewMinute(e.rdb, scope).Usage(context.Background(), []int64{id})
	if err != nil {
		e.t.Fatal(err)
	}
	return u[id]
}

func (e limitsEnv) inFlight(scope string, id int64) int {
	e.t.Helper()
	n, err := e.cslots.InUse(context.Background(), scope, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// occupied takes a slot of scope outside the gateway; the result frees it.
func (e limitsEnv) occupied(scope string, id int64) func() {
	e.t.Helper()
	release, ok, err := e.cslots.Acquire(context.Background(), scope, id, 0, "outside")
	if err != nil || !ok {
		e.t.Fatalf("occupy %s %d: %v %v", scope, id, ok, err)
	}
	return release
}

// requireUntouched checks that a refused request left nothing in scope.
func (e limitsEnv) requireUntouched(scope string, id int64) {
	e.t.Helper()
	if n := e.inFlight(scope, id); n != 0 {
		e.t.Fatalf("%s holds %d slots", scope, n)
	}
	for _, key := range e.mr.Keys() {
		if strings.HasPrefix(key, "rl:"+scope+":") || strings.HasPrefix(key, "slot:"+scope+":") {
			e.t.Fatalf("a refused request wrote %s", key)
		}
	}
}

// The caps of a user hold over its keys together (CONTRACTS §60.5).
func TestUserCapsCoverAllKeys(t *testing.T) {
	t.Run("requests per minute", func(t *testing.T) {
		e := newLimitsEnv(t, core.RateLimits{RPM: 2}, core.RateLimits{})
		e.served(testKey)
		e.served(otherKey)
		e.refused(testKey, msgPerMinute, "63")
		e.refused(otherKey, msgPerMinute, "63")
		if u, a, b := e.usage(core.UserSlots, testUser), e.usage(core.KeySlots, 5), e.usage(core.KeySlots, 6); u.RPM != 2 || a.RPM != 1 || b.RPM != 1 {
			t.Fatalf("user %+v keys %+v %+v", u, a, b)
		}
	})
	t.Run("tokens per minute", func(t *testing.T) {
		e := newLimitsEnv(t, core.RateLimits{TPM: 1}, core.RateLimits{})
		rec := e.served(testKey)
		want := rec.Tokens.Throughput(rec.UsageSemantics)
		if u, k := e.usage(core.UserSlots, testUser), e.usage(core.KeySlots, 5); want == 0 || u.TPM != want || k.TPM != want {
			t.Fatalf("user %+v key %+v, used %d", u, k, want)
		}
		e.refused(otherKey, msgPerMinute, "63")
	})
	t.Run("requests in flight", func(t *testing.T) {
		e := newLimitsEnv(t, core.RateLimits{Concurrency: 1}, core.RateLimits{})
		hold := make(chan struct{})
		for _, key := range []string{"acc-1", "acc-2", "acc-3"} {
			e.up.set(key, &upstreamRule{hold: hold})
		}
		done := make(chan result, 1)
		go func() { done <- e.messages(body(testModel, true)) }()
		waitFor(t, func() bool { return e.inFlight(core.UserSlots, testUser) == 1 && e.inFlight(core.KeySlots, 5) == 1 })
		e.refused(otherKey, msgConcurrency, "5")
		if n := e.inFlight(core.KeySlots, 6); n != 0 {
			t.Fatalf("the refused key holds %d slots", n)
		}
		close(hold)
		if r := <-done; r.status != 200 {
			t.Fatalf("first: %d %s", r.status, r.body)
		}
		e.record()
		waitFor(t, func() bool { return e.inFlight(core.UserSlots, testUser) == 0 && e.inFlight(core.KeySlots, 5) == 0 })
	})
}

// A request one level refuses takes and counts nothing at the other.
func TestCallerRefusalCountsAtNoLevel(t *testing.T) {
	one := core.RateLimits{RPM: 1, Concurrency: 1}
	for name, tc := range map[string]struct {
		user, key      core.RateLimits
		full           string
		fullID         int64
		untouched      string
		untouchedOther int64
	}{
		"key full":  {core.RateLimits{RPM: 9, TPM: 90000, Concurrency: 9}, one, core.KeySlots, 5, core.UserSlots, testUser},
		"user full": {one, core.RateLimits{RPM: 9, TPM: 90000, Concurrency: 9}, core.UserSlots, testUser, core.KeySlots, 5},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLimitsEnv(t, tc.user, tc.key)
			free := e.occupied(tc.full, tc.fullID)
			e.refused(testKey, msgConcurrency, "5")
			e.requireUntouched(tc.untouched, tc.untouchedOther)
			e.requireUntouched(core.GlobalSlots, core.GlobalSubjectID)
			free()

			if ok, _, err := ratelimit.NewMinute(e.rdb, tc.full).Admit(context.Background(), tc.fullID, 0, 0); !ok || err != nil {
				t.Fatal(ok, err)
			}
			e.refused(testKey, msgPerMinute, "63")
			for _, key := range e.mr.Keys() {
				if strings.HasPrefix(key, "rl:"+tc.untouched+":") {
					t.Fatalf("a refused request wrote %s", key)
				}
			}
			if a, b := e.inFlight(core.UserSlots, testUser), e.inFlight(core.KeySlots, 5); a != 0 || b != 0 {
				t.Fatalf("slots kept: user %d key %d", a, b)
			}
			if len(e.up.keys()) != 0 {
				t.Fatal("a refused request reached an upstream")
			}
		})
	}
}

// With both levels at their caps the client is told the longer wait.
func TestCallerRetryAfterIsTheLongest(t *testing.T) {
	for name, tc := range map[string]struct {
		first, second string
		user, key     int
		alone         core.RateLimits // the level with the shorter wait, alone
	}{
		"the user's": {testKey, otherKey, 1, 1, core.RateLimits{}},
		"the key's":  {otherKey, testKey, 2, 1, core.RateLimits{RPM: 2}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLimitsEnv(t, core.RateLimits{}, core.RateLimits{})
			e.served(tc.first) // 12:00:15, out of the window at 12:01:18
			e.at(15)
			e.served(tc.second) // 12:00:30, out at 12:01:33
			if tc.alone.RPM > 0 {
				e.limit(tc.alone, core.RateLimits{})
			} else {
				e.limit(core.RateLimits{}, core.RateLimits{RPM: tc.key})
			}
			e.refused(testKey, msgPerMinute, "48")
			e.limit(core.RateLimits{RPM: tc.user}, core.RateLimits{RPM: tc.key})
			e.refused(testKey, msgPerMinute, "63")
		})
	}
}

// Counting tokens costs the caller nothing at any level.
func TestTokenCountingIsFreeAtEveryLevel(t *testing.T) {
	one := core.RateLimits{RPM: 1, TPM: 1, Concurrency: 1}
	e := newLimitsEnv(t, one, one)
	for range 3 {
		if r := e.do("/v1/messages/count_tokens", body(testModel, false), nil); r.status != 200 {
			t.Fatalf("%d %s", r.status, r.body)
		}
		e.record()
	}
	e.requireUntouched(core.UserSlots, testUser)
	e.requireUntouched(core.KeySlots, 5)
	e.requireUntouched(core.GlobalSlots, core.GlobalSubjectID)
	e.served(testKey)
}

// A level more is one entry of the declaration: its slots, windows and
// settlement come with it.
func TestDeclaredDimensionsNeedNothingElse(t *testing.T) {
	groupCaps := core.RateLimits{}
	e := newLimitsEnv(t, core.RateLimits{}, core.RateLimits{})
	e.gw.callers = append(append([]CallerDimension(nil), CallerDimensions...),
		CallerDimension{Scope: "group", Resolve: func(p *core.APIKeyPrincipal) (int64, core.RateLimits, bool) {
			return p.Group.ID, groupCaps, true
		}},
		CallerDimension{Scope: "segment", Resolve: func(p *core.APIKeyPrincipal) (int64, core.RateLimits, bool) {
			return 8, core.RateLimits{RPM: 100, TPM: 100000, Concurrency: 100}, true
		}},
		CallerDimension{Scope: "none", Resolve: func(*core.APIKeyPrincipal) (int64, core.RateLimits, bool) { return 0, core.RateLimits{RPM: 1}, false }})
	levels := map[string]int64{core.UserSlots: testUser, core.KeySlots: 5, core.GlobalSlots: core.GlobalSubjectID, "group": testGroup, "segment": 8}
	requireAll := func(rpm, tpm int64) {
		t.Helper()
		for scope, id := range levels {
			if u := e.usage(scope, id); u.RPM != rpm || u.TPM != tpm {
				t.Fatalf("%s counts %+v, want %d and %d", scope, u, rpm, tpm)
			}
			if n := e.inFlight(scope, id); n != 0 {
				t.Fatalf("%s holds %d slots", scope, n)
			}
		}
	}
	rec := e.served(testKey)
	used := rec.Tokens.Throughput(rec.UsageSemantics)
	requireAll(1, used)

	groupCaps = core.RateLimits{RPM: 1}
	e.refused(testKey, msgPerMinute, "63")
	requireAll(1, used)
	groupCaps = core.RateLimits{Concurrency: 1}
	free := e.occupied("group", testGroup)
	e.refused(testKey, msgConcurrency, "5")
	free()
	requireAll(1, used)

	groupCaps = core.RateLimits{}
	for _, key := range []string{"acc-1", "acc-2", "acc-3"} {
		e.up.set(key, &upstreamRule{status: 503})
	}
	if r := e.as(testKey); r.status == 200 {
		t.Fatalf("status %d", r.status)
	}
	e.record()
	requireAll(2, used) // what the failed request reserved went back everywhere
}

// Many requests of both keys at once stay under the user's caps, and when
// they are over every level counts the same and holds nothing.
func TestUserCapsUnderContention(t *testing.T) {
	const rpm, requests = 15, 60
	e := newLimitsEnv(t, core.RateLimits{RPM: rpm}, core.RateLimits{})
	var served, limited atomic.Int64
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() {
			key := testKey
			if i%2 == 0 {
				key = otherKey
			}
			switch r := e.as(key); r.status {
			case 200:
				served.Add(1)
			case 429:
				limited.Add(1)
			default:
				t.Errorf("%d %s", r.status, r.body)
			}
		})
	}
	wg.Wait()
	used := int64(0)
	for range requests {
		rec := e.record()
		used += rec.Tokens.Throughput(rec.UsageSemantics)
	}
	if served.Load() != rpm || limited.Load() != requests-rpm {
		t.Fatalf("served %d limited %d", served.Load(), limited.Load())
	}
	u, a, b := e.usage(core.UserSlots, testUser), e.usage(core.KeySlots, 5), e.usage(core.KeySlots, 6)
	if u.RPM != rpm || a.RPM+b.RPM != rpm || u.TPM != used || a.TPM+b.TPM != used {
		t.Fatalf("user %+v keys %+v %+v, used %d", u, a, b, used)
	}
	waitFor(t, func() bool { return e.inFlight(core.UserSlots, testUser) == 0 })
}
