package rollout

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
)

// grantsInst additionally implements grantsRefresher and logs its calls.
type grantsInst struct {
	*stubInst
	name string
	mu   *sync.Mutex
	log  *[]string
}

func (f grantsInst) note(what string) {
	f.mu.Lock()
	*f.log = append(*f.log, what+" "+f.name)
	f.mu.Unlock()
}

func (f grantsInst) RefreshGrantsAt(_ context.Context, rev int64) error {
	f.note(fmt.Sprintf("grants@%d", rev))
	return nil
}
func (f grantsInst) Reconfigure(context.Context) error { f.note("configure"); return nil }

// The reconcile pass refreshes every grant snapshot of a plugin before it
// waits for any Configure, and falls back to Refresh for other instances.
func TestRefreshInstancesSnapshotsBeforeConfigure(t *testing.T) {
	var mu sync.Mutex
	var log []string
	dir := t.TempDir()
	a := grantsInst{newStub(loadPkg(t, dir, "demo", "1.0.0")), "a", &mu, &log}
	b := grantsInst{newStub(loadPkg(t, dir, "demo", "2.0.0")), "b", &mu, &log}
	plain := newStub(loadPkg(t, dir, "demo", "3.0.0"))
	refreshInstances(context.Background(), []Instance{a, b, plain}, 7, func(err error) { t.Fatal(err) })
	if want := []string{"grants@7 a", "grants@7 b", "configure a", "configure b"}; !slices.Equal(log, want) {
		t.Fatalf("calls = %v, want %v", log, want)
	}
	if plain.refreshed != 1 {
		t.Fatalf("plain instance refreshed %d times", plain.refreshed)
	}
}

// Instances draining (no longer in a slot) still get their grant snapshots
// refreshed by the reconcile pass, until their drain ends.
func TestRefreshDrainingRefreshesGrantsUntilDrained(t *testing.T) {
	var mu sync.Mutex
	var log []string
	dir := t.TempDir()
	c := newTestController(t, &stubRuntime{}, nil, dir)
	old := grantsInst{newStub(loadPkg(t, dir, "demo", "1.0.0")), "old", &mu, &log}
	old.block = make(chan struct{})
	c.drainAsync("demo", "1.0.0", old, false)
	c.refreshDraining(context.Background(), map[string]int64{"demo": 3})
	if want := []string{"grants@3 old"}; !slices.Equal(log, want) {
		t.Fatalf("calls = %v, want %v", log, want)
	}
	close(old.block)
	waitUntil(t, "drain ended", func() bool {
		c.drainMu.Lock()
		defer c.drainMu.Unlock()
		return len(c.drainInst) == 0
	})
	c.refreshDraining(context.Background(), nil)
	if len(log) != 1 {
		t.Fatalf("a drained instance was refreshed: %v", log)
	}
}
