package ratelimit

import (
	"testing"
	"time"
)

func TestAdmitSessions(t *testing.T) {
	m, rdb, at := newMinute(t, "account")
	ctx := t.Context()
	own := []Limits{{ID: 9, SPM: 2}}
	admit := func(sets []Limits, session Session) (bool, time.Duration) {
		t.Helper()
		ok, retry, err := m.AdmitAll(ctx, sets, session)
		if err != nil {
			t.Fatal(err)
		}
		return ok, retry
	}
	counts, members := SessionKeys("account", 9, "", 60)
	segments := func() int64 {
		t.Helper()
		n, _ := rdb.HLen(ctx, counts).Result()
		return n
	}

	if ok, _ := admit(own, Session{Key: "s1"}); !ok {
		t.Fatal("first session refused")
	}
	at(10 * time.Second) // segment 3
	if ok, _ := admit(own, Session{Key: "s2"}); !ok {
		t.Fatal("second session refused")
	}
	// A new session over the cap waits for the oldest segment to leave.
	at(20 * time.Second) // segment 6
	if ok, retry := admit(own, Session{Key: "s3"}); ok || retry != 43*time.Second {
		t.Fatal("third session", ok, retry)
	}
	// A session in the window is always admitted and moves to the current
	// segment: it is counted once.
	if ok, _ := admit(own, Session{Key: "s1"}); !ok {
		t.Fatal("held session refused at the cap")
	}
	if u, _ := m.UsageOf(ctx, own); u[0].Sessions != 2 || segments() != 2 {
		t.Fatal("a session that moved is counted twice", u, segments())
	}
	// A request that is its own session is a new session.
	if ok, _ := admit(own, Session{Key: "req:1", Once: true}); ok {
		t.Fatal("a request alone passed the cap")
	}
	// Requests without a session are neither limited nor counted.
	if ok, _ := admit(own, Session{}); !ok {
		t.Fatal("request without a session limited")
	}
	if u, err := m.UsageOf(ctx, own); err != nil || u[0].Sessions != 2 || u[0].RPM != 4 {
		t.Fatal(u, err)
	}
	reached, err := m.ReachedNow(ctx, own, Session{Key: "s1"})
	if err != nil || reached[9] {
		t.Fatal("precheck refused a held session", reached, err)
	}
	if reached, _ = m.Reached(ctx, own, Session{Key: "s9"}); !reached[9] {
		t.Fatal("precheck admitted a new session over the cap")
	}
	if reached, _ = m.ReachedNow(ctx, own, Session{Key: "s1", Once: true}); !reached[9] {
		t.Fatal("precheck let a request alone hold a remembered session")
	}
	if reached, _ = m.Reached(ctx, own, Session{}); reached[9] {
		t.Fatal("precheck limited a request without a session")
	}
	if ttl := rdb.TTL(ctx, members).Val(); ttl != 63*time.Second {
		t.Fatal("ttl", ttl)
	}
	// s2 (segment 3) leaves at 72 s; s1 moved to segment 6.
	at(70 * time.Second)
	if ok, retry := admit(own, Session{Key: "s3"}); ok || retry != 2*time.Second {
		t.Fatal("s2 left the window early", ok, retry)
	}
	at(72 * time.Second)
	if ok, _ := admit(own, Session{Key: "s3"}); !ok {
		t.Fatal("expired session still counted")
	}
	if u, _ := m.UsageOf(ctx, own); u[0].Sessions != 2 {
		t.Fatal("sessions in the window", u)
	}
	if n, _ := rdb.ZCard(ctx, members).Result(); n != 2 {
		t.Fatal("expired sessions not pruned", n)
	}
}

// A request alone is counted where it is admitted, every time, and never
// remembered: releasing it takes it off the segment of its hold's time, once
// that segment is still in the window.
func TestAdmitOnceSessions(t *testing.T) {
	m, rdb, at := newMinute(t, "account")
	ctx := t.Context()
	own := []Limits{{ID: 4, SPM: 3}}
	holds := map[string]time.Time{}
	for i, s := range []string{"req:a", "req:b", "req:a"} {
		at(time.Duration(i) * 10 * time.Second)
		hold, ok, _, _ := m.ReserveAll(ctx, own, Session{Key: s, Once: true}, 0)
		if !ok {
			t.Fatal("refused", s)
		}
		holds[s] = hold.At
	}
	if ok, _, _ := m.AdmitAll(ctx, own, Session{Key: "req:c", Once: true}); ok {
		t.Fatal("a fourth session admitted")
	}
	if u, _ := m.UsageOf(ctx, own); u[0].Sessions != 3 {
		t.Fatal(u)
	}
	counts, members := SessionKeys("account", 4, "", 60)
	if rdb.Exists(ctx, counts).Val() != 1 || rdb.Exists(ctx, members).Val() != 0 {
		t.Fatal("requests alone remembered")
	}
	m.ReleaseSession(ctx, own, Session{Key: "req:a", Once: true}, time.Time{})
	if u, _ := m.UsageOf(ctx, own); u[0].Sessions != 3 {
		t.Fatal("released without its admission time", u)
	}
	// req:a's second admission (20 s) leaves its segment; the first (0 s)
	// and req:b (10 s) stay.
	m.ReleaseSession(ctx, own, Session{Key: "req:a", Once: true}, holds["req:a"])
	if n, _ := rdb.HKeys(ctx, counts).Result(); len(n) != 2 {
		t.Fatal("segments after the release", n)
	}
	if ok, _, _ := m.AdmitAll(ctx, own, Session{Key: "req:c", Once: true}); !ok {
		t.Fatal("released slot not free")
	}
	// A segment that left the window is not taken off again: req:b's (10 s)
	// left at 72 s; req:c (20 s) stays counted.
	at(75 * time.Second)
	m.ReleaseSession(ctx, own, Session{Key: "req:b", Once: true}, holds["req:b"])
	if u, _ := m.UsageOf(ctx, own); u[0].Sessions != 1 {
		t.Fatal("released a segment out of the window", u)
	}
}

func TestAdmitSessionLevelsAreIndependent(t *testing.T) {
	m, _, _ := newMinute(t, "account")
	ctx := t.Context()
	own, listA, listB := Limits{ID: 5, SPM: 5}, Limits{ID: 5, Sub: "m:a", SPM: 1}, Limits{ID: 5, Sub: "m:b", SPM: 1}
	a, c := Session{Key: "a"}, Session{Key: "c"}
	if ok, _, _ := m.AdmitAll(ctx, []Limits{own, listA}, a); !ok {
		t.Fatal("first session refused")
	}
	// c holds a slot of the account, not of list a: the list still refuses it.
	if ok, _, _ := m.AdmitAll(ctx, []Limits{own}, c); !ok {
		t.Fatal("account session refused")
	}
	if ok, retry, _ := m.AdmitAll(ctx, []Limits{own, listA}, c); ok || retry != 63*time.Second {
		t.Fatal("holding the account's slot passed the list's cap", ok, retry)
	}
	if ok, _, _ := m.AdmitAll(ctx, []Limits{own, listB}, c); !ok {
		t.Fatal("lists share sessions")
	}
	u, err := m.UsageOf(ctx, []Limits{own, listA, listB})
	if err != nil || u[0].Sessions != 2 || u[1].Sessions != 1 || u[2].Sessions != 1 || u[0].RPM != 3 {
		t.Fatal("a refused request was counted", u, err)
	}
	reached, _ := m.Reached(ctx, []Limits{own, listA}, c)
	if !reached[5] {
		t.Fatal("precheck ignored the list's cap")
	}
	if reached, _ = m.ReachedNow(ctx, []Limits{own, listA}, a); reached[5] {
		t.Fatal("precheck refused the list's own session")
	}
}

// A released session frees its slot in every set at once, from the segment
// it was last seen in; requests stay counted.
func TestReleaseSession(t *testing.T) {
	m, _, at := newMinute(t, "account")
	ctx := t.Context()
	sets := []Limits{{ID: 3, SPM: 2}, {ID: 3, Sub: "m:a", SPM: 1}}
	if ok, _, _ := m.AdmitAll(ctx, sets[:1], Session{Key: "stays"}); !ok {
		t.Fatal("first session refused")
	}
	at(10 * time.Second)
	if ok, _, _ := m.AdmitAll(ctx, sets, Session{Key: "moved"}); !ok {
		t.Fatal("second session refused")
	}
	at(20 * time.Second)
	if ok, _, _ := m.AdmitAll(ctx, sets, Session{Key: "next"}); ok {
		t.Fatal("third session admitted over the cap")
	}
	m.ReleaseSession(ctx, sets, Session{Key: "moved"}, time.Time{})
	u, err := m.UsageOf(ctx, sets)
	if err != nil || u[0].Sessions != 1 || u[1].Sessions != 0 || u[0].RPM != 2 {
		t.Fatal("released session still counted", u, err)
	}
	if ok, _, _ := m.AdmitAll(ctx, sets, Session{Key: "next"}); !ok {
		t.Fatal("released slot not free")
	}
}

// The window is part of the session keys: changing it counts anew, and a
// window of 5 minutes holds a session for 5 minutes.
func TestSessionWindows(t *testing.T) {
	m, rdb, at := newMinute(t, "account")
	ctx := t.Context()
	minute, five := []Limits{{ID: 2, SPM: 1}}, []Limits{{ID: 2, SPM: 1, SPMWindow: 300}}
	if ok, _, _ := m.AdmitAll(ctx, minute, Session{Key: "s1"}); !ok {
		t.Fatal("first session refused")
	}
	if u, _ := m.UsageOf(ctx, five); u[0].Sessions != 0 {
		t.Fatal("windows share counts", u)
	}
	if ok, _, _ := m.AdmitAll(ctx, five, Session{Key: "s1"}); !ok {
		t.Fatal("first session of the 5-minute window refused")
	}
	counts, members := SessionKeys("account", 2, "", 300)
	if ttl := rdb.TTL(ctx, counts).Val(); ttl != 315*time.Second || rdb.TTL(ctx, members).Val() != ttl {
		t.Fatal("ttl", ttl)
	}
	// Segments are 15 s: s1's first segment leaves at 315 s.
	at(200 * time.Second)
	if ok, retry, _ := m.AdmitAll(ctx, five, Session{Key: "s2"}); ok || retry != 115*time.Second {
		t.Fatal("s2 within 5 minutes of s1", ok, retry)
	}
	// The 60-second window forgot s1 long ago.
	if ok, _, _ := m.AdmitAll(ctx, minute, Session{Key: "s2"}); !ok {
		t.Fatal("the minute window still holds s1")
	}
	at(290 * time.Second) // segment 19
	if ok, _, _ := m.AdmitAll(ctx, five, Session{Key: "s1"}); !ok {
		t.Fatal("held session refused")
	}
	at(316 * time.Second)
	if ok, retry, _ := m.AdmitAll(ctx, five, Session{Key: "s2"}); ok || retry != 284*time.Second {
		t.Fatal("s1 seen again at 290 s holds its slot until 600 s", ok, retry)
	}
	if r, _ := m.ReachedNow(ctx, five, Session{Key: "s1"}); r[2] {
		t.Fatal("precheck: s1 is held within the 5 minutes")
	}
	at(600 * time.Second)
	if ok, _, _ := m.AdmitAll(ctx, five, Session{Key: "s2"}); !ok {
		t.Fatal("s1 left the window")
	}
	if r, _ := m.ReachedNow(ctx, five, Session{Key: "s1"}); !r[2] {
		t.Fatal("precheck: s1 left the window")
	}
	if u, _ := m.UsageOf(ctx, five); u[0].Sessions != 1 {
		t.Fatal(u)
	}
}
