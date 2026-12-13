package iam

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// PATCH /users/:id overdraft_limit (CONTRACTS §63.7): absent keeps it, null
// clears it, a value is 0 to 1000000 with at most 8 decimal places, and
// only who may adjust balances sets it.
func TestUpdateUserOverdraftLimit(t *testing.T) {
	var in UpdateUserInput
	require.NoError(t, json.Unmarshal([]byte(`{"display_name":"x"}`), &in))
	require.False(t, in.OverdraftLimit.Set, "absent")
	require.NoError(t, json.Unmarshal([]byte(`{"overdraft_limit":null}`), &in))
	require.True(t, in.OverdraftLimit.Set)
	require.Nil(t, in.OverdraftLimit.Value, "null")
	require.Error(t, json.Unmarshal([]byte(`{"overdraft_limit":"abc"}`), &in))

	e := setupAdmin(t)
	s, ctx := e.svc, context.Background()
	root := mustLogin(t, s, adminEmail, adminPassword).User.ID
	target := mustCreateUser(t, s, "overdraft@example.com")
	limit := func(body string) UpdateUserInput {
		var in UpdateUserInput
		require.NoError(t, json.Unmarshal([]byte(body), &in))
		return in
	}
	read := func() *string {
		var v *string
		require.NoError(t, s.db.SQL.QueryRowContext(ctx, `SELECT overdraft_limit::text FROM users WHERE id = $1`, target).Scan(&v))
		return v
	}

	for _, bad := range []string{`"-1"`, `"1000000.00000001"`, `"0.123456789"`} {
		_, err := s.UpdateUser(ctx, root, target, core.AllScope, limit(`{"overdraft_limit":`+bad+`}`))
		require.Equal(t, "invalid_argument", core.AsError(err).Code, "accepted %s", bad)
	}
	require.Nil(t, read())
	u, err := s.UpdateUser(ctx, root, target, core.AllScope, limit(`{"overdraft_limit":"25.5"}`))
	require.NoError(t, err)
	require.Equal(t, "25.5", u.OverdraftLimit.String())
	require.Equal(t, "25.50000000", *read())
	_, err = s.UpdateUser(ctx, root, target, core.AllScope, limit(`{"display_name":"kept"}`))
	require.NoError(t, err)
	require.Equal(t, "25.50000000", *read(), "absent keeps it")
	_, err = s.UpdateUser(ctx, root, target, core.AllScope, limit(`{"overdraft_limit":"1000000"}`))
	require.NoError(t, err)
	u, err = s.UpdateUser(ctx, root, target, core.AllScope, limit(`{"overdraft_limit":null}`))
	require.NoError(t, err)
	require.Nil(t, u.OverdraftLimit)
	require.Nil(t, read(), "null clears it")
	out, err := json.Marshal(u)
	require.NoError(t, err)
	require.Contains(t, string(out), `"overdraft_limit":null`)
	u, err = s.UpdateUser(ctx, root, target, core.AllScope, limit(`{"overdraft_limit":"7.25"}`))
	require.NoError(t, err)
	out, err = json.Marshal(u)
	require.NoError(t, err)
	require.Contains(t, string(out), `"overdraft_limit":"7.25"`)
	_, err = s.UpdateUser(ctx, root, target, core.AllScope, limit(`{"overdraft_limit":null}`))
	require.NoError(t, err)

	// An editor of users without balance:adjust may not set it.
	roles, err := e.authz.ListRoles(ctx)
	require.NoError(t, err)
	i := slices.IndexFunc(roles, func(r *authz.Role) bool { return r.Key == authz.RoleOperator })
	keys := slices.DeleteFunc(slices.Clone(roles[i].PermissionKeys), func(k string) bool { return k == "balance:adjust" })
	_, err = e.authz.CreateRole(ctx, root, authz.CreateRoleInput{Key: "editor", Name: core.LocalizedText{"en": "Editor"}, PermissionKeys: keys})
	require.NoError(t, err)
	editor, err := s.CreateUser(ctx, root, CreateUserInput{Email: "editor@example.com", Password: "editor-password-1", RoleKeys: []string{"editor"}})
	require.NoError(t, err)
	_, err = s.UpdateUser(ctx, editor.ID, target, core.AllScope, limit(`{"overdraft_limit":"1"}`))
	require.Equal(t, "permission_denied", core.AsError(err).Code)
	require.Equal(t, "balance:adjust", core.AsError(err).Details["permission"])
	require.Nil(t, read())
}
