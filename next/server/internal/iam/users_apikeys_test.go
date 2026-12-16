package iam

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// keyDrops records the API key cache drops (core.APIKeyInvalidator).
type keyDrops struct{ changes []core.APIKeyChange }

func (k *keyDrops) InvalidateAPIKeys(_ context.Context, c core.APIKeyChange) {
	k.changes = append(k.changes, c)
}

// Disabling, changing and deleting a user drop the cached authentication
// of the user's API keys (its status and overdraft limit are part of it).
func TestUserChangesDropAPIKeyCache(t *testing.T) {
	e := setupAdmin(t)
	s, ctx := e.svc, context.Background()
	drops := &keyDrops{}
	s.Keys = drops
	root := mustLogin(t, s, adminEmail, adminPassword).User.ID
	target := mustCreateUser(t, s, "keys@example.com")
	user := core.APIKeyChange{UserIDs: []int64{target}}

	disabled := StatusDisabled
	_, err := s.UpdateUser(ctx, root, target, core.AllScope, UpdateUserInput{Status: &disabled})
	require.NoError(t, err)
	require.Equal(t, []core.APIKeyChange{user}, drops.changes)
	require.NoError(t, s.DeleteUser(ctx, root, target))
	require.Equal(t, []core.APIKeyChange{user, user}, drops.changes)
}
