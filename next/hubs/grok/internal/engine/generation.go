package engine

import (
	"context"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
)

// generations tells the calls that started before an account became another client (login, proxy or agent) or was
// deleted from those after it. What the earlier ones still bring back belongs to the former client.
type generations struct{ accounts sync.Map } // account ID -> *generation

type generation struct {
	mu sync.RWMutex
	n  uint64
}

func (g *generations) of(accountID int64) *generation {
	if have, ok := g.accounts.Load(accountID); ok {
		return have.(*generation)
	}
	have, _ := g.accounts.LoadOrStore(accountID, new(generation))
	return have.(*generation)
}

func (g *generation) current() uint64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.n
}

// next starts a new generation. reset runs before anything of the new one can be written.
func (g *generation) next(reset func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	reset()
}

// LoadAccount loads an account for a call. The generation is read first: an account that changes meanwhile counts as
// the earlier one, never the other way round.
func (e *Engine) LoadAccount(ctx context.Context, id int64) (*store.AccountRuntime, error) {
	n := e.generations.of(id).current()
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
	g := e.generations.of(acc.ID)
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.n != acc.Generation {
		return false
	}
	write()
	return true
}
