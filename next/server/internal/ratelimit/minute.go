// Package ratelimit counts requests, tokens and sessions of a kind of subject
// (accounts, API keys) over rolling windows, shared by every node through
// Redis (CONTRACTS §68.3, §71). A window is cut into Segments segments of
// equal length, numbered by Redis time in milliseconds divided by that
// length, and each count is a Redis hash of segment → amount. The window
// ending in segment cur adds up segments cur-Segments to cur: the oldest one
// counts until it has wholly left, so no window's length of time passes more
// than a cap, and a check costs the same whatever the traffic. Requests and
// tokens are counted over 60 seconds, sessions over each set's own window.
// Tokens are reserved when a request is admitted and replaced by what it
// really used when it finishes (§78.3). Times come from Redis TIME so nodes
// with skewed clocks agree on them. Without a Redis client nothing is counted
// and everything is admitted.
package ratelimit

import (
	"cmp"
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/snapshot"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/x"
)

const (
	// Segments is how many segments a window is cut into.
	Segments = 20
	// rateWindow is the window of requests and tokens.
	rateWindow = time.Minute
	// defaultSPMWindow is the session window, in seconds, of a set naming
	// none.
	defaultSPMWindow = 60
	// readBatch is how many sets one read script covers: a page of busy
	// accounts is read in several short scripts rather than one long one.
	readBatch = 50
)

// Key kinds of a subject's request and token counters: hashes of segment →
// requests, segment → tokens.
const (
	Requests = "rpmb"
	Tokens   = "tpmb"
)

var _ core.RateWindows = (*Minute)(nil)

// Minute holds the windows of one scope ("account", "apikey", "user",
// "global"); a set of caps naming another scope is counted there, in the same
// script.
type Minute struct {
	rdb   redis.UniversalClient
	scope string
	// Now replaces Redis TIME in tests.
	Now func() time.Time
	// shared serves the reads of a Shared copy; nil reads Redis every time.
	shared *snapshot.Shared[Limits, counts]
}

// Limits are a subject's caps; 0 = unlimited. Requests and tokens are counted
// over 60 seconds, sessions over SPMWindow seconds (0 = 60). Scope is the
// scope the ID is of ("" = the scope of the Minute). Sub names a
// separate set of counters of the subject ("" = its own; accounts use one per
// model list and per model). SPM caps the distinct sessions.
type Limits struct {
	Scope     string
	ID        int64
	Sub       string
	RPM       int
	TPM       int64
	SPM       int
	SPMWindow int
}

// sessionWindow is the session window of l in seconds.
func (l Limits) sessionWindow() int {
	if l.SPMWindow > 0 {
		return l.SPMWindow
	}
	return defaultSPMWindow
}

// sessionMs is the session window of l in ms, as the scripts take it.
func (l Limits) sessionMs() int64 { return int64(l.sessionWindow()) * 1000 }

// Session is a request's session for the SPM caps (CONTRACTS §71); Key ""
// is none: it is neither checked nor counted. A session is remembered with
// the segment it was last seen in and counted there only, so it holds its
// slot while it keeps coming back within the window. Once marks a session
// that never comes back (a request without a sticky session): it is counted
// where it is admitted and never remembered, so only the caller knows that
// segment, by the time of its RateHold.
type Session struct {
	Key  string
	Once bool
}

func NewMinute(rdb redis.UniversalClient, scope string) *Minute {
	return &Minute{rdb: rdb, scope: scope}
}

// Shared is m for the readers of a busy path: the counters they read are at
// most snapshot.LiveAge old and read once for all of them. Admissions and
// settlements still run in Redis, one by one.
func (m *Minute) Shared() *Minute {
	s := *m
	s.shared = snapshot.NewShared(snapshot.LiveAge, m.load)
	return &s
}

// scopeOf is scope, or the scope of m when that is "".
func (m *Minute) scopeOf(scope string) string { return cmp.Or(scope, m.scope) }

// countersOf names the counters of sets, without their caps: a changed cap
// applies to the counts already read.
func (m *Minute) countersOf(sets []Limits) []Limits {
	out := make([]Limits, len(sets))
	for i, l := range sets {
		out[i] = Limits{Scope: m.scopeOf(l.Scope), ID: l.ID, Sub: l.Sub, SPMWindow: l.sessionWindow()}
	}
	return out
}

// forget drops the shared counts of sets, found or made wrong by this node.
func (m *Minute) forget(sets []Limits) {
	if m.shared == nil {
		return
	}
	m.shared.Invalidate(m.countersOf(sets)...)
}

// Key is the Redis key of the kind (Requests, Tokens) counters of the
// subject.
func Key(scope string, id int64, kind string) string {
	return SubKey(scope, id, "", kind)
}

// SubKey is Key for the counters sub of the subject.
func SubKey(scope string, id int64, sub, kind string) string {
	if sub != "" {
		kind = sub + ":" + kind
	}
	return "rl:" + scope + ":" + x.Itoa64(id) + ":" + kind
}

// SessionKeys are the Redis keys of the sessions of the counters sub of the
// subject over a window of secs seconds: a hash of segment → sessions last
// seen there, and a sorted set of the remembered sessions scored by that
// segment. The window is part of the names, so segments of different lengths
// never mix: changing the window starts the count anew.
func SessionKeys(scope string, id int64, sub string, secs int) (counts, members string) {
	w := strconv.Itoa(secs)
	return SubKey(scope, id, sub, "spmb:"+w), SubKey(scope, id, sub, "spms:"+w)
}

// keys are the Redis keys of the counters of l in the order the scripts take
// them: requests, tokens, session counts, session members.
func (m *Minute) keys(l Limits) []string {
	scope := m.scopeOf(l.Scope)
	counts, members := SessionKeys(scope, l.ID, l.Sub, l.sessionWindow())
	return []string{SubKey(scope, l.ID, l.Sub, Requests), SubKey(scope, l.ID, l.Sub, Tokens), counts, members}
}

// onceKey is the last key of a script that counts: the name of one call of
// it, the same for all the tries go-redis makes, by which the script knows
// that an earlier try already ran.
func (m *Minute) onceKey(scope string, id int64, kind string) string {
	return SubKey(m.scopeOf(scope), id, "", kind+":"+uuid.NewString())
}

// clock is ARGV[1] of every script: the test clock in ms, 0 for the script's
// own TIME, which saves asking Redis for it first.
func (m *Minute) clock() int64 {
	if m.Now != nil {
		return m.Now().UnixMilli()
	}
	return 0
}

// Admit checks the last 60 seconds of id against rpm and tpm (0 = unlimited)
// and counts one request when it is under both, without reserving tokens. A
// refused request gets the time until it would be admitted.
func (m *Minute) Admit(ctx context.Context, id int64, rpm int, tpm int64) (ok bool, retry time.Duration, err error) {
	return m.AdmitAll(ctx, []Limits{{ID: id, RPM: rpm, TPM: tpm}}, Session{})
}

// Reserve is Admit that also reserves tokens against tpm until Settle.
func (m *Minute) Reserve(ctx context.Context, id int64, rpm int, tpm, tokens int64) (core.RateHold, bool, time.Duration, error) {
	return m.ReserveAll(ctx, []Limits{{ID: id, RPM: rpm, TPM: tpm}}, Session{}, tokens)
}

// AdmitAll is Admit for several sets of caps at once: one request is counted
// in every set, or in none when one of them is at its cap. A session is also
// checked against each set's SPM on its own and, when admitted, counted in
// every set (CONTRACTS §71).
func (m *Minute) AdmitAll(ctx context.Context, sets []Limits, session Session) (ok bool, retry time.Duration, err error) {
	_, ok, retry, err = m.ReserveAll(ctx, sets, session, 0)
	return ok, retry, err
}

// ReserveTargets is ReserveAll of the caps of each target, without a session.
func (m *Minute) ReserveTargets(ctx context.Context, targets []core.RateTarget, tokens int64) (core.RateHold, bool, time.Duration, error) {
	sets := make([]Limits, len(targets))
	for i, t := range targets {
		sets[i] = Limits{Scope: t.Scope, ID: t.ID, RPM: t.RPM, TPM: t.TPM}
	}
	return m.ReserveAll(ctx, sets, Session{}, tokens)
}

// ReserveAll is AdmitAll that also reserves tokens in every set with a TPM
// cap, at most the cap so that a request larger than the cap can pass an empty
// window. Sets without a TPM cap reserve nothing: their tokens are counted
// when the request settles.
func (m *Minute) ReserveAll(ctx context.Context, sets []Limits, session Session, tokens int64) (core.RateHold, bool, time.Duration, error) {
	if m.rdb == nil || len(sets) == 0 {
		return core.RateHold{}, true, 0, nil
	}
	remember := 0
	if !session.Once {
		remember = 1
	}
	hold := core.RateHold{Subject: sets[0].ID, Items: make([]core.RateHoldItem, len(sets))}
	keys := make([]string, 0, 4*len(sets)+1)
	args := make([]any, 0, 4+5*len(sets))
	args = append(args, m.clock(), rateWindow.Milliseconds(), session.Key, remember)
	for i, l := range sets {
		reserve := int64(0)
		if l.TPM > 0 && tokens > 0 {
			reserve = min(tokens, l.TPM)
		}
		hold.Items[i] = core.RateHoldItem{Scope: l.Scope, ID: l.ID, Sub: l.Sub, SPMWindow: l.sessionWindow(), Tokens: reserve}
		keys = append(keys, m.keys(l)...)
		args = append(args, l.RPM, l.TPM, l.SPM, l.sessionMs(), reserve)
	}
	keys = append(keys, m.onceKey(sets[0].Scope, hold.Subject, "adm"))
	res, err := admit.Run(ctx, m.rdb, keys, args...).Int64Slice()
	if err != nil {
		return core.RateHold{}, false, 0, err
	}
	if res[0] == 1 {
		hold.At = time.UnixMilli(res[1])
		return hold, true, 0, nil
	}
	m.forget(sets)
	retry := max((time.Duration(res[1])*time.Millisecond + time.Second - 1).Truncate(time.Second), time.Second)
	return core.RateHold{}, false, retry, nil
}

// Settle replaces what hold reserved by the tokens the request really used
// (0 returns the reservation; its request stays counted), in every set it was
// admitted to.
func (m *Minute) Settle(ctx context.Context, hold core.RateHold, actual int64) {
	if m.rdb == nil || len(hold.Items) == 0 {
		return
	}
	sets := heldSets(hold)
	reserved := false
	keys := make([]string, len(sets), len(sets)+1)
	for i, l := range sets {
		keys[i] = SubKey(m.scopeOf(l.Scope), l.ID, l.Sub, Tokens)
		reserved = reserved || hold.Items[i].Tokens > 0
	}
	if !reserved && actual <= 0 {
		return
	}
	keys = append(keys, m.onceKey(sets[0].Scope, hold.Subject, "stl"))
	args := make([]any, 0, 4+len(hold.Items))
	args = append(args, m.clock(), rateWindow.Milliseconds(), hold.At.UnixMilli(), max(actual, 0))
	for _, item := range hold.Items {
		args = append(args, item.Tokens)
	}
	if err := settle.Run(ctx, m.rdb, keys, args...).Err(); err != nil {
		slog.WarnContext(ctx, "ratelimit: settle tokens", "scope", m.scopeOf(sets[0].Scope), "id", hold.Subject, "err", err)
	}
	if actual > 0 {
		return
	}
	// Given back whole, by a failed attempt: its retry on the same subject
	// must not be refused for the tokens it held itself.
	m.forget(sets)
}

// heldSets names the sets of counters of hold's items.
func heldSets(hold core.RateHold) []Limits {
	sets := make([]Limits, len(hold.Items))
	for i, item := range hold.Items {
		sets[i] = Limits{Scope: item.Scope, ID: cmp.Or(item.ID, hold.Subject), Sub: item.Sub, SPMWindow: item.SPMWindow}
	}
	return sets
}

// AddTokens counts the tokens of a finished response admitted without a
// reservation.
func (m *Minute) AddTokens(ctx context.Context, id, n int64) { m.AddSubTokens(ctx, id, "", n) }

// AddSubTokens adds tokens to the counters sub of id.
func (m *Minute) AddSubTokens(ctx context.Context, id int64, sub string, n int64) {
	if n <= 0 {
		return
	}
	m.Settle(ctx, core.RateHold{Subject: id, Items: []core.RateHoldItem{{Sub: sub}}}, n)
}

// ReleaseSession forgets session in every set, so a session that moved to
// another subject no longer holds a slot of this one. A session counted Once
// leaves the segment of at, the time its request was admitted at
// (RateHold.At); zero leaves it counted. Release it once per admission.
func (m *Minute) ReleaseSession(ctx context.Context, sets []Limits, session Session, at time.Time) {
	if m.rdb == nil || session.Key == "" || len(sets) == 0 || (session.Once && at.IsZero()) {
		return
	}
	once := int64(0)
	if session.Once {
		once = at.UnixMilli()
	}
	keys := make([]string, 0, 2*len(sets)+1)
	args := make([]any, 0, 3+len(sets))
	args = append(args, m.clock(), session.Key, once)
	for _, l := range sets {
		keys = append(keys, m.keys(l)[2:]...)
		args = append(args, l.sessionMs())
	}
	keys = append(keys, m.onceKey(sets[0].Scope, sets[0].ID, "rel"))
	if err := release.Run(ctx, m.rdb, keys, args...).Err(); err != nil {
		slog.WarnContext(ctx, "ratelimit: release session", "scope", m.scopeOf(sets[0].Scope), "id", sets[0].ID, "err", err)
	}
	// A retry on the same subject must not be refused for its own session.
	m.forget(sets)
}
