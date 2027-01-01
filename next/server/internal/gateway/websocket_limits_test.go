package gateway

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/ratelimit"
)

// newWSLimitsEnv is a WebSocket gateway on the cluster's slots and windows.
func newWSLimitsEnv(t *testing.T) (*wsEnv, limitsEnv) {
	t.Helper()
	e := newWSEnv(t)
	e.cslots, _ = clusterQueue(e.rdb, fakeNode{})
	e.gw.d.Slots = e.cslots
	e.gw.d.KeyWindows = ratelimit.NewMinute(e.rdb, core.KeySlots)
	l := limitsEnv{e.env}
	l.at(0)
	return e, l
}

// A session takes the caller's slots for its turns only; each turn is
// counted and settled at every level.
func TestWebSocketTurnsCountAtEveryLevel(t *testing.T) {
	e, l := newWSLimitsEnv(t)
	slots := func() [4]int {
		return [4]int{l.inFlight(core.GlobalSlots, core.GlobalSubjectID), l.inFlight(core.UserSlots, testUser), l.inFlight(core.KeySlots, 5), l.inFlight("ws", 5)}
	}
	c := e.mustDial()
	waitFor(t, func() bool { return slots() == [4]int{0, 0, 0, 1} })
	first := e.turn(c, "first")
	waitFor(t, func() bool { return slots() == [4]int{0, 0, 0, 1} })

	hold := make(chan struct{})
	e.wsUp.mu.Lock()
	e.wsUp.hold = hold
	e.wsUp.mu.Unlock()
	c.send(create(wsModel, "hold"))
	c.until("response.created")
	if got := slots(); got != [4]int{1, 1, 1, 1} {
		t.Fatalf("slots during a turn: %v", got)
	}
	close(hold)
	c.until("response.completed")
	second := e.record()
	waitFor(t, func() bool { return slots() == [4]int{0, 0, 0, 1} })

	used := first.Tokens.Throughput(first.UsageSemantics) + second.Tokens.Throughput(second.UsageSemantics)
	for scope, id := range map[string]int64{core.GlobalSlots: core.GlobalSubjectID, core.UserSlots: testUser, core.KeySlots: 5} {
		if u := l.usage(scope, id); used == 0 || u.RPM != 2 || u.TPM != used {
			t.Fatalf("%s: %+v, used %d", scope, u, used)
		}
	}
}

// The caps an administrator sets on the user during a session hold for its
// next turn: an error frame, without a reconnect, and the session goes on
// once they are lifted.
func TestWebSocketTurnUsesFreshUserLimits(t *testing.T) {
	e, l := newWSLimitsEnv(t)
	c := e.mustDial()
	e.turn(c, "first")
	refused := func(msg string) {
		t.Helper()
		c.send(create(wsModel, "over"))
		ev := c.until("error")
		if last := ev[len(ev)-1]; last.Get("status").Int() != 429 || last.Get("error.code").String() != core.ErrRateLimited.Code || last.Get("error.message").String() != msg {
			t.Fatalf("turn over the user's cap: %v", ev)
		}
		if r := e.record(); r.ErrorType != errTypeRateLimited {
			t.Fatalf("record: %+v", r)
		}
		if u, k := l.inFlight(core.UserSlots, testUser), l.inFlight(core.KeySlots, 5); k != 0 || u > 1 {
			t.Fatalf("a refused turn kept slots: user %d key %d", u, k)
		}
		if k := l.usage(core.KeySlots, 5); k.RPM != 1 {
			t.Fatalf("a refused turn counted for the key: %+v", k)
		}
	}
	l.limit(core.RateLimits{RPM: 1}, core.RateLimits{})
	refused(msgPerMinute)
	l.limit(core.RateLimits{TPM: 1}, core.RateLimits{})
	refused(msgPerMinute)
	l.limit(core.RateLimits{Concurrency: 1}, core.RateLimits{})
	free := l.occupied(core.UserSlots, testUser) // a request of another key
	refused(msgConcurrency)
	free()
	if r := e.turn(c, "again"); !r.Success {
		t.Fatalf("turn with a free slot: %+v", r)
	}
	if keys, _ := e.wsUp.snapshot(); len(keys) != 1 {
		t.Fatalf("session did not keep its upstream connection: %v", keys)
	}
}

// A turn bridged to HTTP is admitted by the request it becomes and nowhere
// else: it counts once at every level with the tokens it used, and one over
// the user's cap is refused with an error event, its slots given back.
func TestWebSocketBridgedTurnCountsOnceAtEveryLevel(t *testing.T) {
	l := newLimitsEnv(t, core.RateLimits{RPM: 2, TPM: 1_000_000, Concurrency: 1}, core.RateLimits{})
	b := addBridge(t, l.env)
	b.addAccount(21, 1, upChat)
	c := b.dial()
	levels := map[string]int64{core.GlobalSlots: core.GlobalSubjectID, core.UserSlots: testUser, core.KeySlots: 5}
	settled := func(rpm, tpm int64) {
		t.Helper()
		for scope, id := range levels {
			waitFor(t, func() bool { return l.inFlight(scope, id) == 0 })
			if u := l.usage(scope, id); tpm == 0 || u.RPM != rpm || u.TPM != tpm {
				t.Fatalf("%s: %+v, want %d requests, %d tokens", scope, u, rpm, tpm)
			}
		}
	}

	var used int64
	prev := ""
	for n := int64(1); n <= 2; n++ {
		c.send(turn("hello", prev))
		_, resp := c.completedTurn()
		prev = resp.Get("id").String()
		r := b.record()
		used += r.Tokens.Throughput(r.UsageSemantics)
		settled(n, used)
	}

	c.send(turn("over", prev))
	ev := c.until("error")
	if last := ev[len(ev)-1]; last.Get("status").Int() != 429 || last.Get("error.code").String() != core.ErrRateLimited.Code || last.Get("error.message").String() != msgPerMinute {
		t.Fatalf("turn over the user's cap: %v", ev)
	}
	if r := b.record(); r.ErrorType != errTypeRateLimited {
		t.Fatalf("record: %+v", r)
	}
	settled(2, used)
	if n := len(b.bup.requests(upChat)); n != 2 {
		t.Fatalf("upstream requests: %d", n)
	}

	l.limit(core.RateLimits{RPM: 3, Concurrency: 1}, core.RateLimits{}) // the session goes on
	c.send(turn("again", prev))
	c.completedTurn()
	if r := b.record(); !r.Success {
		t.Fatalf("turn under the raised cap: %+v", r)
	}
}
