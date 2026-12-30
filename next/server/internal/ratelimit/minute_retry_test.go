package ratelimit

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// lossyMinute is a scope whose client loses the answers of the next lose
// scripts, within the retries of go-redis.
func lossyMinute(t *testing.T, scope string) (*Minute, *redis.Client, *atomic.Int32) {
	t.Helper()
	plain, _ := testRedis(t)
	server := plain.Options()
	rdb, lose := testutil.LossyRedis(t, &redis.Options{
		Addr: server.Addr, Username: server.Username, Password: server.Password, DB: server.DB, MaxRetries: 3,
	})
	m := NewMinute(rdb, scope)
	m.Now = func() time.Time { return base }
	return m, rdb, lose
}

// An admission is remembered until the last try go-redis makes by default,
// each before it having waited for its answer in vain.
func TestAdmissionOutlivesRetries(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{})
	defer func() { _ = rdb.Close() }()
	opts := rdb.Options()
	require.Positive(t, opts.MaxRetries)
	require.Positive(t, opts.ReadTimeout)
	retries := time.Duration(opts.MaxRetries)
	require.Greater(t, admissionTTL, (retries+1)*opts.ReadTimeout+retries*opts.MaxRetryBackoff)
}

// go-redis repeats an admission whose answer was lost: the only request of
// the minute, counted by the first try, is the caller's own.
func TestAdmitSurvivesLostAnswer(t *testing.T) {
	for _, scope := range []string{"account", "apikey"} {
		t.Run(scope, func(t *testing.T) {
			m, rdb, lose := lossyMinute(t, scope)
			ctx := t.Context()
			lose.Store(2)
			ok, _, err := m.Admit(ctx, 1, 1, 0)
			require.NoError(t, err)
			require.True(t, ok)
			require.LessOrEqual(t, lose.Load(), int32(0), "every loss happened")
			used, err := m.Usage(ctx, []int64{1})
			require.NoError(t, err)
			require.EqualValues(t, 1, used[1].RPM)

			ok, _, err = m.Admit(ctx, 1, 1, 0)
			require.NoError(t, err)
			require.False(t, ok, "the next request is another admission")

			keys, err := rdb.Keys(ctx, SubKey(scope, 1, "", "adm:*")).Result()
			require.NoError(t, err)
			require.Len(t, keys, 1, "a refusal is not remembered")
			ttl, err := rdb.PTTL(ctx, keys[0]).Result()
			require.NoError(t, err)
			require.Positive(t, ttl)
			require.LessOrEqual(t, ttl, admissionTTL)
		})
	}
}

// Every set of a repeated admission counts its request, reservation and
// session once, and the hold settles as if nothing was lost.
func TestReserveAllSurvivesLostAnswer(t *testing.T) {
	for name, session := range map[string]Session{
		"no session": {}, "remembered session": {Key: "s"}, "one-off session": {Key: "s", Once: true},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, lose := lossyMinute(t, "account")
			ctx := t.Context()
			sets := []Limits{
				{ID: 1, RPM: 1, TPM: 100, SPM: 1},
				{ID: 1, Sub: "m:list", RPM: 1, TPM: 30, SPM: 1, SPMWindow: 300},
				{ID: 1, Sub: "md:opus", RPM: 1},
			}
			sessions := int64(0)
			if session.Key != "" {
				sessions = 1
			}
			requireUsage := func(tokens ...int64) {
				t.Helper()
				used, err := m.UsageOf(ctx, sets)
				require.NoError(t, err)
				for i, n := range tokens {
					require.Equal(t, core.RateUsage{RPM: 1, TPM: n, Sessions: sessions}, used[i], "set %d", i)
				}
			}
			lose.Store(1)
			hold, ok, _, err := m.ReserveAll(ctx, sets, session, 40)
			require.NoError(t, err)
			require.True(t, ok)
			require.LessOrEqual(t, lose.Load(), int32(0), "the loss happened")
			require.True(t, hold.At.Equal(base), hold.At)
			requireUsage(40, 30, 0)

			m.Settle(ctx, hold, 25)
			requireUsage(25, 25, 25)

			_, ok, _, err = m.ReserveAll(ctx, sets, session, 1)
			require.NoError(t, err)
			require.False(t, ok, "RPM is used up")
			requireUsage(25, 25, 25)
		})
	}
}

// requireOnceKey checks that the calls so far left one key of the kind,
// which expires.
func requireOnceKey(t *testing.T, rdb *redis.Client, kind string) {
	t.Helper()
	keys, err := rdb.Keys(t.Context(), SubKey("account", 1, "", kind+":*")).Result()
	require.NoError(t, err)
	require.Len(t, keys, 1)
	ttl, err := rdb.PTTL(t.Context(), keys[0]).Result()
	require.NoError(t, err)
	require.Positive(t, ttl)
	require.LessOrEqual(t, ttl, admissionTTL)
}

// go-redis repeats a settlement whose answer was lost: the tokens another
// request reserved in the same segment stay as they are.
func TestSettleSurvivesLostAnswer(t *testing.T) {
	for name, tc := range map[string]struct{ actual, want int64 }{
		"less than reserved": {25, 65}, "more than reserved": {70, 110}, "given back": {0, 40},
	} {
		t.Run(name, func(t *testing.T) {
			m, rdb, lose := lossyMinute(t, "account")
			ctx := t.Context()
			sets := []Limits{{ID: 1, TPM: 1000}, {ID: 1, Sub: "m:list", TPM: 1000}, {ID: 1, Sub: "md:opus"}}
			requireTokens := func(want ...int64) {
				t.Helper()
				used, err := m.UsageOf(ctx, sets)
				require.NoError(t, err)
				for i, n := range want {
					require.Equal(t, n, used[i].TPM, "set %d", i)
				}
			}
			var hold core.RateHold
			for range 2 {
				var ok bool
				var err error
				hold, ok, _, err = m.ReserveAll(ctx, sets, Session{}, 40)
				require.NoError(t, err)
				require.True(t, ok)
			}
			lose.Store(2)
			m.Settle(ctx, hold, tc.actual)
			require.LessOrEqual(t, lose.Load(), int32(0), "every loss happened")
			requireTokens(tc.want, tc.want, tc.actual)
			requireOnceKey(t, rdb, "stl")

			m.AddTokens(ctx, 1, 5)
			requireTokens(tc.want+5, tc.want, tc.actual)
		})
	}
}

// go-redis repeats a release whose answer was lost: it takes one session off
// and leaves those of other requests in the same segment.
func TestReleaseSessionSurvivesLostAnswer(t *testing.T) {
	for name, once := range map[string]bool{"one-off session": true, "remembered session": false} {
		t.Run(name, func(t *testing.T) {
			m, rdb, lose := lossyMinute(t, "account")
			ctx := t.Context()
			sets := []Limits{{ID: 1, SPM: 5}, {ID: 1, Sub: "m:list", SPM: 5, SPMWindow: 300}}
			requireSessions := func(want int64) {
				t.Helper()
				used, err := m.UsageOf(ctx, sets)
				require.NoError(t, err)
				for i := range sets {
					require.Equal(t, want, used[i].Sessions, "set %d", i)
				}
			}
			var hold core.RateHold
			for _, key := range []string{"a", "b", "c"} {
				var ok bool
				var err error
				hold, ok, _, err = m.ReserveAll(ctx, sets, Session{Key: key, Once: once}, 0)
				require.NoError(t, err)
				require.True(t, ok)
			}
			lose.Store(2)
			m.ReleaseSession(ctx, sets, Session{Key: "c", Once: once}, hold.At)
			require.LessOrEqual(t, lose.Load(), int32(0), "every loss happened")
			requireSessions(2)
			requireOnceKey(t, rdb, "rel")

			m.ReleaseSession(ctx, sets, Session{Key: "b", Once: once}, hold.At)
			requireSessions(1)
		})
	}
}
