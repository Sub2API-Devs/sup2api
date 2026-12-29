package engine

import (
	"context"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
)

// LoadAccount loads an account for a call and binds it to its current generation.
func (e *Engine) LoadAccount(ctx context.Context, id int64) (*store.AccountRuntime, error) {
	n := e.generations.Current(id)
	acc, err := e.cfg.Store.GetAccountRuntime(ctx, id)
	if err != nil {
		return nil, err
	}
	acc.Generation = n
	return acc, nil
}

// whileCurrent runs write unless acc has changed since it was loaded, and reports whether it did. The account cannot
// change while write runs.
func (e *Engine) whileCurrent(acc *store.AccountRuntime, write func()) bool {
	return e.generations.WhileCurrent(acc.ID, acc.Generation, write)
}
