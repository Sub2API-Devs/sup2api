package ratelimit

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// base starts a segment of every window used here: 3 s for 60 s, 15 s for
// 300 s (12:00:00 UTC is a multiple of both since the Unix epoch).
var base = time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)

// newMinute is a scope of an empty server whose clock at sets: a miniredis
// told the time, or the server of TEST_REDIS_URL (Valkey or Redis) under the
// test clock.
func newMinute(t *testing.T, scope string) (*Minute, redis.UniversalClient, func(time.Duration)) {
	t.Helper()
	rdb, mr := testRedis(t)
	m := NewMinute(rdb, scope)
	at := func(d time.Duration) {
		if mr != nil {
			mr.SetTime(base.Add(d))
			return
		}
		m.Now = func() time.Time { return base.Add(d) }
	}
	at(0)
	return m, rdb, at
}

// testRedis is the server of TEST_REDIS_URL without windows, else a
// miniredis (nil for the former).
func testRedis(t *testing.T) (*redis.Client, *miniredis.Miniredis) {
	t.Helper()
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		mr := miniredis.RunT(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rdb.Close() })
		return rdb, mr
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(opts)
	clean := func() {
		if keys, _ := rdb.Keys(context.Background(), "rl:*").Result(); len(keys) > 0 {
			rdb.Del(context.Background(), keys...)
		}
	}
	clean()
	t.Cleanup(func() { clean(); _ = rdb.Close() })
	return rdb, nil
}

func TestMinuteWindows(t *testing.T) {
	keys, rdb, at := newMinute(t, "apikey")
	ctx := t.Context()
	accounts := NewMinute(rdb, "account")

	for range 2 {
		if ok, _, err := keys.Admit(ctx, 1, 2, 0); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	// The third request waits for the segment of the first two to leave:
	// a whole segment after their 60 seconds.
	ok, retry, err := keys.Admit(ctx, 1, 2, 0)
	if ok || err != nil || retry != 63*time.Second {
		t.Fatal("third request in the window", ok, retry, err)
	}
	// Scopes do not share windows.
	if ok, _, _ := accounts.Admit(ctx, 1, 1, 0); !ok {
		t.Fatal("account 1 shares the window of key 1")
	}
	keys.AddTokens(ctx, 2, 50)
	if ok, _, _ := keys.Admit(ctx, 2, 0, 50); ok {
		t.Fatal("tokens over the cap admitted")
	}
	reached, err := keys.Reached(ctx, []Limits{{ID: 1, RPM: 2}, {ID: 2, TPM: 100}, {ID: 3}}, Session{})
	if err != nil || !reached[1] || reached[2] || reached[3] {
		t.Fatal(reached, err)
	}
	u, err := keys.Usage(ctx, []int64{1, 2})
	if err != nil || u[1].RPM != 2 || u[2].TPM != 50 {
		t.Fatal(u, err)
	}
	// Keys live for the window and one segment.
	if ttl := rdb.TTL(ctx, Key("apikey", 1, Requests)).Val(); ttl != 63*time.Second {
		t.Fatal("ttl", ttl)
	}
	// 59 seconds later both requests still count.
	at(59 * time.Second)
	if ok, _, _ := keys.Admit(ctx, 1, 2, 0); ok {
		t.Fatal("the window still holds two requests")
	}
	at(63 * time.Second)
	if u, _ := keys.Usage(ctx, []int64{1}); u[1].RPM != 0 {
		t.Fatal("requests of a segment that left still counted", u)
	}
	if ok, _, _ := keys.Admit(ctx, 1, 2, 0); !ok {
		t.Fatal("an empty window refused")
	}
	if ok, _, err := NewMinute(nil, "apikey").Admit(ctx, 1, 1, 1); !ok || err != nil {
		t.Fatal("without Redis everything is admitted", ok, err)
	}
}

// Strict: the oldest of the 21 segments counts until it has wholly left, so
// a request counts for 60 to 63 seconds and no 60 seconds pass more than the
// cap, wherever the requests fall.
func TestStrictWindowBoundary(t *testing.T) {
	m, _, at := newMinute(t, "account")
	ctx := t.Context()
	at(2900 * time.Millisecond) // the end of the first segment
	if ok, _, _ := m.Admit(ctx, 1, 1, 0); !ok {
		t.Fatal("first request refused")
	}
	// 60 seconds later the segment is the oldest of the window: still counted.
	at(62900 * time.Millisecond)
	if ok, retry, _ := m.Admit(ctx, 1, 1, 0); ok || retry != time.Second {
		t.Fatal("the 21st segment no longer counts", ok, retry)
	}
	at(63 * time.Second)
	if ok, _, _ := m.Admit(ctx, 1, 1, 0); !ok {
		t.Fatal("refused once the segment left")
	}
}

// No boundary burst: a cap of one passes one request in any 60 seconds.
func TestNoBurstAcrossAMinute(t *testing.T) {
	m, _, at := newMinute(t, "account")
	ctx := t.Context()
	at(59900 * time.Millisecond) // segment 19, ends at 60 s
	if ok, _, _ := m.Admit(ctx, 1, 1, 0); !ok {
		t.Fatal("first request refused")
	}
	at(60100 * time.Millisecond)
	if ok, retry, _ := m.Admit(ctx, 1, 1, 0); ok || retry != time.Minute {
		t.Fatal("second request passed across the minute", ok, retry)
	}
	at(time.Minute + 59900*time.Millisecond)
	if ok, _, _ := m.Admit(ctx, 1, 1, 0); ok {
		t.Fatal("admitted 60 seconds after the first while its segment counts")
	}
	at(2 * time.Minute)
	if ok, _, _ := m.Admit(ctx, 1, 1, 0); !ok {
		t.Fatal("refused after the segment left")
	}
}

// The segment that frees enough room decides when a refused request can
// retry, rounded up to the second.
func TestRetryAfterRequests(t *testing.T) {
	m, _, at := newMinute(t, "account")
	ctx := t.Context()
	m.Admit(ctx, 1, 0, 0)
	at(20 * time.Second) // segment 6, leaves at 81 s
	m.Admit(ctx, 1, 0, 0)
	at(30500 * time.Millisecond)
	if ok, retry, _ := m.Admit(ctx, 1, 2, 0); ok || retry != 33*time.Second {
		t.Fatal("cap 2", ok, retry)
	}
	if ok, retry, _ := m.Admit(ctx, 1, 1, 0); ok || retry != 51*time.Second {
		t.Fatal("cap 1 waits for both", ok, retry)
	}
}

// However many requests a window admits, a count is at most 21 segments.
func TestCountsStaySmall(t *testing.T) {
	m, rdb, at := newMinute(t, "account")
	ctx := t.Context()
	for i := range 600 {
		at(time.Duration(i) * 500 * time.Millisecond)
		if ok, _, err := m.AdmitAll(ctx, []Limits{{ID: 1, RPM: 1000, SPM: 1000}}, Session{Key: "s"}); !ok || err != nil {
			t.Fatal(i, ok, err)
		}
		m.AddTokens(ctx, 1, 10)
	}
	counts, members := SessionKeys("account", 1, "", 60)
	for _, k := range []string{Key("account", 1, Requests), Key("account", 1, Tokens), counts} {
		if n, _ := rdb.HLen(ctx, k).Result(); n > Segments+1 {
			t.Fatal("stale segments kept", k, n)
		}
	}
	if n, _ := rdb.ZCard(ctx, members).Result(); n != 1 {
		t.Fatal("members", n)
	}
	u, _ := m.UsageOf(ctx, []Limits{{ID: 1}})
	// 299.5 s: segments 79 to 99, from 237 s, hold 126 requests.
	if u[0].RPM != 126 || u[0].TPM != 1260 || u[0].Sessions != 1 {
		t.Fatal(u)
	}
}

func TestAdmitAllSubCounters(t *testing.T) {
	m, _, _ := newMinute(t, "account")
	ctx := t.Context()
	own, list := Limits{ID: 7, RPM: 3}, Limits{ID: 7, Sub: "m:a", RPM: 1}
	if ok, _, err := m.AdmitAll(ctx, []Limits{own, list}, Session{}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	// The list is at its cap: nothing is counted, not even on the account.
	if ok, _, _ := m.AdmitAll(ctx, []Limits{own, list}, Session{}); ok {
		t.Fatal("list cap ignored")
	}
	// Another list of the account is counted apart.
	if ok, _, _ := m.AdmitAll(ctx, []Limits{own, {ID: 7, Sub: "m:b", RPM: 1}}, Session{}); !ok {
		t.Fatal("lists share counters")
	}
	m.AddSubTokens(ctx, 7, "m:a", 40)
	m.AddTokens(ctx, 7, 40)
	u, err := m.UsageOf(ctx, []Limits{own, list, {ID: 7, Sub: "m:b"}})
	if err != nil || u[0].RPM != 2 || u[0].TPM != 40 || u[1].RPM != 1 || u[1].TPM != 40 || u[2].RPM != 1 || u[2].TPM != 0 {
		t.Fatal(u, err)
	}
	reached, _ := m.Reached(ctx, []Limits{{ID: 7, Sub: "m:a", TPM: 40}}, Session{})
	if !reached[7] {
		t.Fatal("list tokens cap not reached", reached)
	}
}

// Three requests at the end of a minute still show as three 40 seconds later.
func TestUsageForBurstyTraffic(t *testing.T) {
	m, _, at := newMinute(t, "account")
	ctx := t.Context()
	at(59 * time.Second)
	for range 3 {
		if ok, _, _ := m.Admit(ctx, 1, 0, 0); !ok {
			t.Fatal("refused")
		}
	}
	at(time.Minute + 40*time.Second)
	if u, _ := m.Usage(ctx, []int64{1}); u[1].RPM != 3 {
		t.Fatal(u)
	}
}
