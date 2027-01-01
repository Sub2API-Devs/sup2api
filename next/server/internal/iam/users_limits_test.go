package iam

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/cluster"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/ratelimit"
)

type limitsNode struct{}

func (limitsNode) NodeID() string { return "node-a" }
func (limitsNode) BootID() string { return "boot-a" }

// droppedKeys records the users whose cached keys a change drops.
type droppedKeys struct {
	mu    sync.Mutex
	users []int64
}

func (d *droppedKeys) InvalidateAPIKeys(_ context.Context, c core.APIKeyChange) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.users = append(d.users, c.UserIDs...)
}

// newLimitsConsole is a console whose service reads the live use as app
// wires it; use counts one request in flight of user, with tokens.
func newLimitsConsole(t *testing.T) (c *console, use func(user, tokens int64)) {
	c = newConsole(t)
	rdb := redis.NewClient(&redis.Options{Addr: c.redis.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	slots := cluster.NewSlots(rdb, limitsNode{}, cluster.SlotOptions{})
	windows := ratelimit.NewMinute(rdb, core.UserSlots)
	c.svc.slots, c.svc.userWindows = slots, windows
	return c, func(user, tokens int64) {
		t.Helper()
		_, ok, err := slots.Acquire(t.Context(), core.UserSlots, user, 0, "")
		require.NoError(t, err)
		require.True(t, ok)
		hold, ok, _, err := windows.ReserveTargets(t.Context(), []core.RateTarget{{ID: user}}, 0)
		require.NoError(t, err)
		require.True(t, ok)
		windows.Settle(t.Context(), hold, tokens)
	}
}

func caps(v any) []any {
	m := v.(map[string]any)
	return []any{m["rpm_limit"], m["tpm_limit"], m["max_concurrency"]}
}

func num(v ...float64) []any {
	out := make([]any, len(v))
	for i, n := range v {
		out[i] = n
	}
	return out
}

// lastAudit is the detail of the newest audit row of action.
func (c *console) lastAudit(action string) map[string]any {
	c.t.Helper()
	var raw []byte
	require.NoError(c.t, c.svc.db.SQL.QueryRowContext(c.t.Context(),
		`SELECT detail FROM audit_logs WHERE action = $1 ORDER BY id DESC LIMIT 1`, action).Scan(&raw))
	var detail map[string]any
	require.NoError(c.t, json.Unmarshal(raw, &detail))
	return detail
}

// An administrator sets a user's caps on POST and PATCH /users (CONTRACTS
// §60.1): absent is unlimited or kept, 0 lifts, values out of bounds are
// refused field by field, and each change is audited and drops the user's keys
// from the authentication caches.
func TestUserLimitsSetByAdministrator(t *testing.T) {
	t.Parallel()
	c, _ := newLimitsConsole(t)
	dropped := &droppedKeys{}
	c.svc.Keys = dropped
	create := func(email string, extra map[string]any) (int, map[string]any) {
		in := map[string]any{"email": email, "password": "password-1"}
		for k, v := range extra {
			in[k] = v
		}
		return c.do("POST", "/users", c.token, in)
	}

	code, out := create("plain@example.com", nil)
	require.Equal(t, 201, code, out)
	require.Equal(t, num(0, 0, 0), caps(out["data"]), "not the 5 the column used to default to")
	require.NotContains(t, c.lastAudit("user.create"), "rpm_limit")
	code, out = create("capped@example.com", map[string]any{"rpm_limit": 60, "tpm_limit": int64(core.MaxTPMLimit), "max_concurrency": 4})
	require.Equal(t, 201, code, out)
	require.Equal(t, num(60, core.MaxTPMLimit, 4), caps(out["data"]))
	require.Equal(t, map[string]any{"rpm": 0.0, "tpm": 0.0, "concurrency": 0.0}, out["data"].(map[string]any)["live"])
	detail := c.lastAudit("user.create")
	require.Equal(t, num(60, core.MaxTPMLimit, 4), caps(detail))
	path := fmt.Sprintf("/users/%d", int64(out["data"].(map[string]any)["id"].(float64)))

	code, out = c.do("PATCH", path, c.token, map[string]any{"rpm_limit": 30, "tpm_limit": nil})
	require.Equal(t, 200, code, out)
	require.Equal(t, num(30, core.MaxTPMLimit, 4), caps(out["data"]), "absent and null keep")
	require.Equal(t, map[string]any{"rpm_limit": 30.0}, c.lastAudit("user.update"))
	require.Len(t, dropped.users, 1)
	code, out = c.do("PATCH", path, c.token, map[string]any{"rpm_limit": 0, "tpm_limit": 0, "max_concurrency": 0})
	require.Equal(t, 200, code, out)
	require.Equal(t, num(0, 0, 0), caps(out["data"]), "0 lifts")
	require.Equal(t, num(0, 0, 0), caps(c.lastAudit("user.update")))

	for field, bad := range map[string][]int64{
		"rpm_limit": {-1, core.MaxRPMLimit + 1}, "tpm_limit": {-1, core.MaxTPMLimit + 1}, "max_concurrency": {-1, core.MaxConcurrencyLimit + 1},
	} {
		for _, v := range bad {
			code, out = c.do("PATCH", path, c.token, map[string]any{field: v})
			requireInvalid(t, code, out, field)
			code, out = create("bad@example.com", map[string]any{field: v})
			requireInvalid(t, code, out, field)
		}
	}
	code, out = c.do("PATCH", path, c.token, map[string]any{"rpm_limit": -1, "tpm_limit": -1, "max_concurrency": -1})
	requireInvalid(t, code, out, "rpm_limit", "tpm_limit", "max_concurrency")
	code, _ = c.do("PATCH", path, c.token, map[string]any{"rpm_limit": 1.5})
	require.Equal(t, 400, code)
	require.Len(t, dropped.users, 2, "a refused change drops nothing")
}

func requireInvalid(t *testing.T, code int, out map[string]any, fields ...string) {
	t.Helper()
	require.Equal(t, 400, code, out)
	var got []string
	for _, f := range errDetails(out)["fields"].([]any) {
		require.Equal(t, "invalid", f.(map[string]any)["code"])
		got = append(got, f.(map[string]any)["field"].(string))
	}
	require.Equal(t, fields, got)
}

// The users list, a segment's members, one user and the results of writes show
// the caps with their live use, also to who may not see balances.
func TestUserLimitsLive(t *testing.T) {
	t.Parallel()
	c, use := newLimitsConsole(t)
	user := c.user("busy@example.com", 0)
	idle := c.user("idle@example.com", 0)
	code, out := c.do("PATCH", fmt.Sprintf("/users/%d", user), c.token, map[string]any{"rpm_limit": 9, "max_concurrency": 3})
	require.Equal(t, 200, code, out)
	use(user, 120)
	use(user, 30)
	busy := map[string]any{"rpm": 2.0, "tpm": 150.0, "concurrency": 2.0}

	reader := c.as("reader", "user:read", "segment:read")
	for _, path := range []string{"/users", fmt.Sprintf("/segments/%d/members", c.one(`SELECT default_segment_id()`))} {
		code, out = c.do("GET", path, reader, nil)
		require.Equal(t, 200, code, out)
		rows := out["data"].([]any)
		find := func(id int64) map[string]any {
			i := slices.IndexFunc(rows, func(r any) bool { return r.(map[string]any)["id"] == float64(id) })
			require.GreaterOrEqual(t, i, 0)
			return rows[i].(map[string]any)
		}
		require.Equal(t, busy, find(user)["live"])
		require.Equal(t, num(9, 0, 3), caps(find(user)))
		require.NotContains(t, find(user), "balance")
		require.Equal(t, map[string]any{"rpm": 0.0, "tpm": 0.0, "concurrency": 0.0}, find(idle)["live"])
	}
	one := fmt.Sprintf("/users/%d", user)
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{"GET", one, nil}, {"PATCH", one, map[string]any{"display_name": "Busy"}}, {"PUT", one + "/roles", map[string]any{"role_keys": []string{"user"}}},
	} {
		code, out = c.do(call.method, call.path, c.token, call.body)
		require.Equal(t, 200, code, out)
		require.Equal(t, busy, out["data"].(map[string]any)["live"], call.method+" "+call.path)
		require.Equal(t, num(9, 0, 3), caps(out["data"]))
	}

	// Without the counters the users are still listed.
	c.redis.SetError("down")
	users, _, err := c.svc.ListUsers(t.Context(), ListUsersFilter{Scope: core.AllScope, Page: 1, PageSize: 20})
	c.redis.SetError("")
	require.NoError(t, err)
	require.NotEmpty(t, users)
	require.Nil(t, users[0].Live)
}

// A user reads its own caps and use on /me and cannot change them there.
func TestMyLimitsAreReadOnly(t *testing.T) {
	t.Parallel()
	c, use := newLimitsConsole(t)
	user := c.user("me@example.com", 0)
	code, out := c.do("PATCH", fmt.Sprintf("/users/%d", user), c.token, map[string]any{"rpm_limit": 9, "tpm_limit": 1000, "max_concurrency": 3})
	require.Equal(t, 200, code, out)
	_, token := c.login("me@example.com", "password-1")
	use(user, 70)
	for _, call := range []struct {
		method string
		body   any
	}{{"GET", nil}, {"PUT", map[string]any{"display_name": "Me", "rpm_limit": 0, "tpm_limit": 0, "max_concurrency": 0}}, {"GET", nil}} {
		code, out = c.do(call.method, "/me", token, call.body)
		require.Equal(t, 200, code, out)
		require.Equal(t, num(9, 1000, 3), caps(out["data"]))
		require.Equal(t, map[string]any{"rpm": 1.0, "tpm": 70.0, "concurrency": 1.0}, out["data"].(map[string]any)["live"])
	}
}

// Who edits its team only sets the caps of the users in it.
func TestUserLimitsWithinTheTeam(t *testing.T) {
	t.Parallel()
	e := newTeamEnv(t)
	body := map[string]any{"rpm_limit": 12}
	code, out := e.call(e.agentTok, "PATCH", e.path(e.sub), body)
	require.Equal(t, 200, code, out)
	require.Equal(t, 12.0, out["data"].(map[string]any)["rpm_limit"])
	code, _ = e.call(e.agentTok, "PATCH", e.path(e.otherSub), body)
	require.Equal(t, 404, code)
}
