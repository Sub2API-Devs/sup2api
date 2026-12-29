package hubcore

import "sync"

// Generations tells the calls that started before an account became another one (login, proxy, client identity) or was
// deleted from those after it. What the earlier ones still bring back belongs to the former account. The zero value
// is ready to use.
type Generations struct{ accounts sync.Map } // account ID -> *generation

type generation struct {
	mu sync.RWMutex
	n  uint64
}

func (g *Generations) of(accountID int64) *generation {
	if have, ok := g.accounts.Load(accountID); ok {
		return have.(*generation)
	}
	have, _ := g.accounts.LoadOrStore(accountID, new(generation))
	return have.(*generation)
}

// Current returns the account's generation. Read it before loading the account: one that changes meanwhile then counts
// as the earlier one, never the other way round.
func (g *Generations) Current(accountID int64) uint64 {
	gen := g.of(accountID)
	gen.mu.RLock()
	defer gen.mu.RUnlock()
	return gen.n
}

// WhileCurrent runs write unless the account has left generation n, and reports whether it did. The account cannot
// change while write runs.
func (g *Generations) WhileCurrent(accountID int64, n uint64, write func()) bool {
	gen := g.of(accountID)
	gen.mu.RLock()
	defer gen.mu.RUnlock()
	if gen.n != n {
		return false
	}
	write()
	return true
}

// Advance runs change and starts a new generation when it reports one. forget then drops what is left of the former
// account, before anything of the new generation can be written. Results of earlier calls are written either before
// change or never.
func (g *Generations) Advance(accountID int64, change func() (changed bool, err error), forget func(n uint64)) error {
	gen := g.of(accountID)
	gen.mu.Lock()
	defer gen.mu.Unlock()
	changed, err := change()
	if err != nil || !changed {
		return err
	}
	gen.n++
	forget(gen.n)
	return nil
}
