package segment

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

type keyDrops struct{ n int }

func (k *keyDrops) InvalidateAPIKeys(_ context.Context, c core.APIKeyChange) {
	if len(c.KeyHashes)+len(c.UserIDs) == 0 {
		k.n++
	}
}

// Every committed segment write drops the cached authentication of every
// API key (it reads the owner's segment and the segment's terms); a write
// that fails drops nothing.
func TestSegmentWritesDropAPIKeyCache(t *testing.T) {
	e := setup(t)
	drops := &keyDrops{}
	e.svc.Keys = drops
	e.do(e.admin, "POST", "/segments", map[string]any{"name": "team"}).ok(201)
	require.Equal(t, 1, drops.n)
	err := e.svc.tx(t.Context(), func(*gorm.DB) error { return errors.New("no") })
	require.Error(t, err)
	require.Equal(t, 1, drops.n)
}
