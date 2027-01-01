package app

import (
	"context"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/apikey"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/iam"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// An administrator's change of a user's caps reaches the gateway with the
// next authentication of each of the user's keys, though their rows are cached:
// that is what every HTTP request and every WebSocket turn runs under.
func TestUserLimitsReachAuthentication(t *testing.T) {
	db := testutil.DB(t)
	az := authz.New(authz.Deps{DB: db})
	require.NoError(t, az.Start(t.Context()))
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	users := iam.New(iam.Deps{DB: db, Redis: rdb, Authz: az, Owners: az, BcryptCost: 4})
	keys := apikey.New(db, nil, az, nil)
	users.Keys = keys

	u, err := users.CreateUser(t.Context(), 0, iam.CreateUserInput{Email: "caps@example.com", Password: "password-1", RateLimits: core.RateLimits{RPM: 60}})
	require.NoError(t, err)
	var group int64
	require.NoError(t, db.SQL.QueryRowContext(t.Context(), `INSERT INTO groups (name) VALUES ('caps') RETURNING id`).Scan(&group))
	raws := []string{"sk-s2a-" + strings.Repeat("a", 40), "sk-s2a-" + strings.Repeat("b", 40)}
	for _, raw := range raws {
		_, err := db.SQL.ExecContext(t.Context(), `INSERT INTO api_keys (user_id, group_id, name, key_prefix, key_hash, rpm_limit) VALUES ($1, $2, 'k', 'sk-s2a-x', $3, 7)`,
			u.ID, group, apikey.HashKey(raw))
		require.NoError(t, err)
	}
	want := func(l core.RateLimits) {
		t.Helper()
		for _, raw := range raws {
			p, err := keys.Authenticate(t.Context(), raw)
			require.NoError(t, err)
			require.Equal(t, l, p.UserLimits)
			require.Equal(t, core.RateLimits{RPM: 7}, p.KeyLimits)
		}
	}
	set := func(rpm int, tpm int64, concurrency int) {
		t.Helper()
		_, err := users.UpdateUser(context.Background(), 0, u.ID, core.AllScope, iam.UpdateUserInput{RPMLimit: &rpm, TPMLimit: &tpm, MaxConcurrency: &concurrency})
		require.NoError(t, err)
	}
	want(core.RateLimits{RPM: 60})
	set(5, 1000, 2)
	want(core.RateLimits{RPM: 5, TPM: 1000, Concurrency: 2})
	set(0, 0, 0)
	want(core.RateLimits{})
}
