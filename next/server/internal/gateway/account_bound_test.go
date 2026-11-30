package gateway

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// The account-bound headers are handed to attempts on the owner's account
// (a retry on it included) ONLY when boundHeaderTracker positively confirms
// that account issued the header value, and stripped on any other account or
// when untracked (fail-closed).
func TestAttemptHeadersAccountBound(t *testing.T) {
	gc, _ := newTestContext(map[string]string{"X-Turn": "t1", "X-Other": "o1"})
	rt := &typeRoute{passHeaders: []string{"x-turn", "x-other"}, boundHeaders: []string{"X-Turn"}}

	g := &Gateway{boundHeaders: newBoundHeaderTracker(nil, time.Now)}
	g.boundHeaders.Record(context.Background(), "X-Turn", "t1", 1)

	for _, tc := range []struct {
		name     string
		owner    int64
		accounts []int64
		want     []bool
	}{
		{"request", 0, []int64{1, 1, 2, 1}, []bool{true, true, false, true}},
		{"session reconnected elsewhere", 1, []int64{2, 2}, []bool{false, false}},
		{"session on its owner", 1, []int64{1}, []bool{true}},
		{"cross-turn scheduled directly on non-owner", 0, []int64{2}, []bool{false}},
	} {
		c := &call{g: g, c: gc, firstAccount: tc.owner}
		for i, id := range tc.accounts {
			h := c.attemptHeaders(rt, id)
			if _, has := h["x-turn"]; has != tc.want[i] || h["x-other"] != "o1" {
				t.Errorf("%s: attempt %d on %d: %v", tc.name, i, id, h)
			}
		}
	}

	// Untracked header value fails closed even on firstAccount.
	untrackedGC, _ := newTestContext(map[string]string{"X-Turn": "forged-token", "X-Other": "o1"})
	cUntracked := &call{g: g, c: untrackedGC}
	if h := cUntracked.attemptHeaders(rt, 1); h["x-turn"] != "" || h["x-other"] != "o1" {
		t.Fatalf("expected untracked bound header to be stripped (fail-closed), got %v", h)
	}
}

// boundCodexTurnState has the fixture's account type receive x-codex-turn-state
// and declare it account-bound.
func boundCodexTurnState(e *env) {
	ap := &e.gen.accountTypes[0].Type.Platforms[0]
	ap.PassHeaders = []string{"x-codex-turn-state"}
	ap.AccountBoundHeaders = []string{"x-codex-turn-state"}
}

// TestCrossTurnOwnerBoundCodexTurnState verifies all 4 fail-closed invariants:
//  1. Turn 1 on Account A returns x-codex-turn-state: ts-A; Turn 2 with ts-A on Account A keeps ts-A;
//  2. Turn 2 with ts-A scheduled directly on Account B strips ts-A (even though Account B is firstAccount of Turn 2);
//  3. Intra-request failover from Account A to Account B strips ts-A;
//  4. Unknown/untracked x-codex-turn-state from client is stripped (fail-closed).
func TestCrossTurnOwnerBoundCodexTurnState(t *testing.T) {
	// Case 4: Unknown/untracked x-codex-turn-state from client is stripped on Account 1!
	e := newEnv(t, boundCodexTurnState)
	e.accounts.mu.Lock()
	for _, acc := range e.accounts.accounts {
		acc.HeaderPassthrough = []string{"*"} // Even wildcard passthrough must not leak bound headers!
	}
	e.accounts.mu.Unlock()
	e.up.set("acc-1", &upstreamRule{headers: map[string]string{"X-Codex-Turn-State": "ts-A"}})

	r1 := e.do("/v1/messages", body(testModel, false), map[string]string{"x-codex-turn-state": "unknown-untracked"})
	if r1.status != 200 {
		t.Fatalf("turn 1 status %d %s", r1.status, r1.body)
	}
	if got := r1.header.Get("X-Codex-Turn-State"); got != "ts-A" {
		t.Fatalf("expected X-Codex-Turn-State=ts-A relayed to client, got %q", got)
	}
	e.plat.mu.Lock()
	if _, has := e.plat.builds[0].GetInboundHeaders()["x-codex-turn-state"]; has {
		e.plat.mu.Unlock()
		t.Fatalf("untracked x-codex-turn-state leaked to plugin on Turn 1: %v", e.plat.builds[0].GetInboundHeaders())
	}
	e.plat.mu.Unlock()
	if got := e.up.last().header.Get("X-Codex-Turn-State"); got != "" {
		t.Fatalf("untracked x-codex-turn-state leaked via wildcard passthrough: %q", got)
	}
	e.record()

	// Case 1: Turn 2 with ts-A scheduled on Account 1 keeps ts-A!
	r2 := e.do("/v1/messages", body(testModel, false), map[string]string{"x-codex-turn-state": "ts-A"})
	if r2.status != 200 {
		t.Fatalf("turn 2 on owner status %d %s", r2.status, r2.body)
	}
	e.plat.mu.Lock()
	if got := e.plat.builds[1].GetInboundHeaders()["x-codex-turn-state"]; got != "ts-A" {
		e.plat.mu.Unlock()
		t.Fatalf("expected owner Account 1 to keep ts-A on Turn 2, got %q", got)
	}
	e.plat.mu.Unlock()
	if got := e.up.last().header.Get("X-Codex-Turn-State"); got != "ts-A" {
		t.Fatalf("expected upstream on Account 1 to receive ts-A, got %q", got)
	}
	e.record()

	// Case 3: Intra-request failover from Account 1 to Account 2 keeps ts-A on attempt 1 (Account 1)
	// and strips ts-A on attempt 2 (Account 2)!
	e.up.set("acc-1", &upstreamRule{status: 500})
	r3 := e.do("/v1/messages", body(testModel, false), map[string]string{"x-codex-turn-state": "ts-A"})
	if r3.status != 200 {
		t.Fatalf("turn 3 failover status %d %s", r3.status, r3.body)
	}
	e.plat.mu.Lock()
	if len(e.plat.builds) != 4 {
		e.plat.mu.Unlock()
		t.Fatalf("expected 4 total builds, got %d", len(e.plat.builds))
	}
	if got := e.plat.builds[2].GetInboundHeaders()["x-codex-turn-state"]; got != "ts-A" {
		e.plat.mu.Unlock()
		t.Fatalf("expected attempt on owner Account 1 before failover to keep ts-A, got %q", got)
	}
	if _, has := e.plat.builds[3].GetInboundHeaders()["x-codex-turn-state"]; has {
		e.plat.mu.Unlock()
		t.Fatalf("intra-request failover to Account 2 leaked ts-A: %v", e.plat.builds[3].GetInboundHeaders())
	}
	e.plat.mu.Unlock()
	if got := e.up.last().header.Get("X-Codex-Turn-State"); got != "" {
		t.Fatalf("intra-request failover to Account 2 leaked ts-A upstream: %q", got)
	}
	e.record()

	// Case 2: Account 1 is now cooling down after the 500 error above, so Turn 4 starts
	// DIRECTLY on Account 2 (Account 2 is firstAccount of Turn 4) — must STILL strip ts-A!
	r4 := e.do("/v1/messages", body(testModel, false), map[string]string{"x-codex-turn-state": "ts-A"})
	if r4.status != 200 {
		t.Fatalf("turn 4 direct on Account 2 status %d %s", r4.status, r4.body)
	}
	e.plat.mu.Lock()
	lastBuild := e.plat.builds[len(e.plat.builds)-1]
	e.plat.mu.Unlock()
	if lastBuild.GetAccount().GetId() != 2 {
		t.Fatalf("expected Turn 4 to start directly on Account 2, got account %d", lastBuild.GetAccount().GetId())
	}
	if _, has := lastBuild.GetInboundHeaders()["x-codex-turn-state"]; has {
		t.Fatalf("cross-turn Turn 4 on Account 2 leaked Account 1's ts-A: %v", lastBuild.GetInboundHeaders())
	}
	if got := e.up.last().header.Get("X-Codex-Turn-State"); got != "" {
		t.Fatalf("cross-turn Turn 4 on Account 2 leaked ts-A upstream: %q", got)
	}
	e.record()
}

// Without the declaration every attempt is handed the same headers.
func TestFailoverKeepsHeadersNotBound(t *testing.T) {
	e := newEnv(t, func(e *env) { e.gen.accountTypes[0].Type.Platforms[0].PassHeaders = []string{"x-turn"} })
	e.up.set("acc-1", &upstreamRule{status: 500})
	e.do("/v1/messages", body(testModel, false), map[string]string{"x-turn": "turn-1"})
	e.plat.mu.Lock()
	defer e.plat.mu.Unlock()
	if len(e.plat.builds) != 2 || e.plat.builds[1].GetInboundHeaders()["x-turn"] != "turn-1" {
		t.Fatalf("builds: %v", e.plat.builds)
	}
}

func TestBoundHeaderTrackerTTLBoundedRingAndRedisClusterSharing(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	now := time.Unix(1_700_000_000, 0)
	node1 := newBoundHeaderTracker(rdb, func() time.Time { return now })
	node2 := newBoundHeaderTracker(rdb, func() time.Time { return now })

	ctx := context.Background()
	node1.Record(ctx, "X-Codex-Turn-State", "tok-cluster", 77)

	// Node 2 (empty local memory) resolves ownership from Redis s2a:bh:<hex>!
	if !node2.Allows(ctx, "x-codex-turn-state", "tok-cluster", 77) {
		t.Fatal("expected node2 to allow owner account 77 via Redis")
	}
	if node2.Allows(ctx, "x-codex-turn-state", "tok-cluster", 88) {
		t.Fatal("expected node2 to deny non-owner account 88")
	}

	// TTL expiry in local memory fails closed.
	localOnly := newBoundHeaderTracker(nil, func() time.Time { return now })
	localOnly.Record(ctx, "x-codex-turn-state", "tok-ttl", 5)
	if !localOnly.Allows(ctx, "x-codex-turn-state", "tok-ttl", 5) {
		t.Fatal("expected fresh entry to be allowed")
	}
	now = now.Add(boundHeaderTTL + time.Second)
	if localOnly.Allows(ctx, "x-codex-turn-state", "tok-ttl", 5) {
		t.Fatal("expected expired entry to be denied (fail-closed)")
	}

	// Ring eviction bounds map size to boundHeaderMaxEntries.
	ringTracker := newBoundHeaderTracker(nil, time.Now)
	for i := 0; i < boundHeaderMaxEntries+100; i++ {
		ringTracker.Record(ctx, "x-codex-turn-state", "tok-"+strconv.Itoa(i), 1)
	}
	ringTracker.mu.Lock()
	nEntries := len(ringTracker.entries)
	ringTracker.mu.Unlock()
	if nEntries != boundHeaderMaxEntries {
		t.Fatalf("expected bounded map size %d, got %d", boundHeaderMaxEntries, nEntries)
	}
	if ringTracker.Allows(ctx, "x-codex-turn-state", "tok-0", 1) {
		t.Fatal("expected oldest entry tok-0 to be evicted after ring wrap")
	}
	if !ringTracker.Allows(ctx, "x-codex-turn-state", "tok-"+strconv.Itoa(boundHeaderMaxEntries+99), 1) {
		t.Fatal("expected newest entry to remain present")
	}
}
