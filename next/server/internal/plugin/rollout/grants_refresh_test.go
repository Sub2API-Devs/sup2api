package rollout

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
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

// A "config" event (a settings or grant change committed on another node)
// makes the next reconcile pass reload the plugin's grant snapshots even
// though the authorization revision did not move; the pass after reads the
// revision again, and other events force nothing.
func TestConfigEventReloadsGrantsWhateverTheRevision(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO plugins (key, name, status, active_version) VALUES ('cfg', '{}', 'enabled', '1.0.0')`); err != nil {
		t.Fatal(err)
	}
	var rev int64
	if err := db.SQL.QueryRowContext(ctx, `SELECT revision FROM plugin_auth_revisions WHERE plugin_key = 'cfg'`).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var log []string
	dir := t.TempDir()
	c := newTestController(t, &stubRuntime{}, nil, dir)
	c.o.DB = db
	c.serveForTest(grantsInst{newStub(loadPkg(t, dir, "cfg", "1.0.0")), "a", &mu, &log})
	pass := func(event string) string {
		t.Helper()
		if event != "" {
			c.onPluginEvent([]byte(event))
		}
		mu.Lock()
		log = nil
		mu.Unlock()
		c.Reconcile(ctx)
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(log, ", ")
	}
	at := func(r int64) string { return fmt.Sprintf("grants@%d a, configure a", r) }
	for _, step := range []struct{ event, want string }{
		{"", at(rev)},
		{`{"type":"config","plugin_key":"cfg"}`, at(0)},
		{"", at(rev)},
		{`{"type":"rollout","plugin_key":"cfg"}`, at(rev)},
		{`{"type":"config","plugin_key":"other"}`, at(rev)},
	} {
		if got := pass(step.event); got != step.want {
			t.Fatalf("after event %q: calls = %q, want %q", step.event, got, step.want)
		}
	}
}
