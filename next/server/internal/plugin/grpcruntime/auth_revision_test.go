package grpcruntime

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// authRevision reads plugin pa's authorization revision the way the
// reconcile pass does, before any snapshot is read.
func authRevision(t *testing.T, db *store.DB) int64 {
	t.Helper()
	var rev int64
	if err := db.SQL.QueryRowContext(context.Background(),
		`SELECT revision FROM plugin_auth_revisions WHERE plugin_key = 'pa'`).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	return rev
}

// kvDenied reports whether the snapshot refuses the kv grant.
func kvDenied(t *testing.T, h *hostServer) bool {
	t.Helper()
	err := h.require(context.Background(), "kv")
	if err != nil && status.Code(err) != codes.PermissionDenied {
		t.Fatal(err)
	}
	return err != nil
}

// A snapshot loaded at the plugin's current revision is not read again;
// a revision that moved, or one not known (0), reloads it, and the load
// records the revision it read.
func TestRefreshGrantsAtReadsOnlyWhenTheRevisionMoved(t *testing.T) {
	h, base, queries := grantEnv(t)
	ctx := context.Background()
	rev := authRevision(t, base)
	if got := h.i.settings.Load().revision; got != rev {
		t.Fatalf("loaded revision = %d, want %d", got, rev)
	}
	for range 3 {
		if err := h.i.RefreshGrantsAt(ctx, rev); err != nil {
			t.Fatal(err)
		}
	}
	if got := queries.Take(); len(got) != 0 {
		t.Fatalf("an unchanged revision read the database: %q", got)
	}

	if err := h.i.RefreshGrantsAt(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if got := queries.Take(); len(got) == 0 {
		t.Fatal("an unknown revision did not reload the snapshot")
	}

	execSQL(t, base, `UPDATE plugin_permission_grants SET status='revoked' WHERE permission='kv'`)
	next := authRevision(t, base)
	if next <= rev {
		t.Fatalf("revision after the revocation = %d, was %d", next, rev)
	}
	if err := h.i.RefreshGrantsAt(ctx, next); err != nil {
		t.Fatal(err)
	}
	if len(queries.Take()) == 0 || !kvDenied(t, h) {
		t.Fatal("a moved revision did not reload the snapshot")
	}
	if got := h.i.settings.Load().revision; got != next {
		t.Fatalf("loaded revision = %d, want %d", got, next)
	}
}

// A snapshot whose revision is unknown (an instance built without a load)
// is always read.
func TestRefreshGrantsAtUnknownSnapshotLoads(t *testing.T) {
	h, base, queries := grantEnv(t)
	h.i.settings.Store(&settings{configJSON: "{}"})
	if err := h.i.RefreshGrantsAt(context.Background(), authRevision(t, base)); err != nil {
		t.Fatal(err)
	}
	if len(queries.Take()) == 0 || kvDenied(t, h) {
		t.Fatal("a snapshot of unknown revision was not loaded")
	}
}

// A failed load keeps the snapshot and its revision: the next pass loads
// again.
func TestRefreshGrantsAtFailedLoadRecordsNothing(t *testing.T) {
	h, base, queries := grantEnv(t)
	old := h.i.settings.Load()
	execSQL(t, base, `UPDATE plugin_permission_grants SET status='revoked' WHERE permission='kv'`)
	rev := authRevision(t, base)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.i.RefreshGrantsAt(cancelled, rev); err == nil {
		t.Fatal("a load on a cancelled context succeeded")
	}
	if h.i.settings.Load() != old || kvDenied(t, h) {
		t.Fatal("a failed load replaced the snapshot")
	}
	queries.Take()
	if err := h.i.RefreshGrantsAt(context.Background(), rev); err != nil {
		t.Fatal(err)
	}
	if len(queries.Take()) == 0 || !kvDenied(t, h) {
		t.Fatal("the pass after a failed load did not load")
	}
}

// A write committed after a load read the revision but before it read the
// grants leaves the snapshot recorded at the older revision: the next
// pass reads it again instead of missing the write.
func TestRefreshGrantsAtWriteDuringLoadIsReadNextPass(t *testing.T) {
	h, base, queries := grantEnv(t)
	ctx := context.Background()
	var armed atomic.Bool
	if err := base.Gorm.Callback().Row().After("gorm:row").Register("test:revoke_after_grants", func(*gorm.DB) {
		if armed.CompareAndSwap(true, false) {
			execSQL(t, base, `UPDATE plugin_permission_grants SET status='revoked' WHERE permission='kv'`)
		}
	}); err != nil {
		t.Fatal(err)
	}
	before := authRevision(t, base)
	armed.Store(true)
	h.i.rt.RefreshPlugin(ctx, "pa") // the event path: always loads
	if armed.Load() {
		t.Fatal("the grants statement did not run")
	}
	if got := h.i.settings.Load().revision; got != before || kvDenied(t, h) {
		t.Fatalf("snapshot at revision %d (kv denied %v), want %d with the grant", got, kvDenied(t, h), before)
	}
	queries.Take()
	if err := h.i.RefreshGrantsAt(ctx, authRevision(t, base)); err != nil {
		t.Fatal(err)
	}
	if len(queries.Take()) == 0 || !kvDenied(t, h) {
		t.Fatal("the write committed during the load was missed")
	}
}

// Event refreshes (RefreshGrants) and reconcile refreshes (RefreshGrantsAt
// with a revision read before) racing with grant writes never leave a
// snapshot recorded at a revision newer than what it holds: once the
// writes stop, one reconcile pass converges and the next reads nothing.
func TestRefreshGrantsConcurrentPathsConverge(t *testing.T) {
	h, base, queries := grantEnv(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	stop := make(chan struct{})
	refresher := func(refresh func() error) {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := refresh(); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	refresher(func() error { return h.i.RefreshGrants(ctx) })
	refresher(func() error { return h.i.RefreshGrantsAt(ctx, authRevision(t, base)) })
	for n := range 41 {
		st := "granted"
		if n%2 == 0 {
			st = "revoked"
		}
		execSQL(t, base, `UPDATE plugin_permission_grants SET status='`+st+`' WHERE permission='kv'`)
	}
	close(stop)
	wg.Wait()
	// The last write (n = 40) revoked kv. A snapshot recorded at the current
	// revision with an older grant would make this pass skip and keep it.
	rev := authRevision(t, base)
	if err := h.i.RefreshGrantsAt(ctx, rev); err != nil {
		t.Fatal(err)
	}
	if !kvDenied(t, h) || h.i.settings.Load().revision != rev {
		t.Fatalf("after one pass: kv denied %v, revision %d, want %d", kvDenied(t, h), h.i.settings.Load().revision, rev)
	}
	queries.Take()
	if err := h.i.RefreshGrantsAt(ctx, rev); err != nil {
		t.Fatal(err)
	}
	if got := queries.Take(); len(got) != 0 {
		t.Fatalf("a converged snapshot was read again: %q", got)
	}
}

// A revocation that reaches the snapshot through a moved revision alone (no
// event) cancels the Host calls running under the grant, as an event
// refresh does (the fence); an unchanged revision cancels nothing.
func TestRevisionRefreshFencesRunningHostCalls(t *testing.T) {
	h, base, _ := grantEnv(t)
	ctx := context.Background()
	kv, endKV := running(t, h, "kv")
	defer endKV()

	if err := h.i.RefreshGrantsAt(ctx, authRevision(t, base)); err != nil {
		t.Fatal(err)
	}
	stillRunning(t, "kv call after an unchanged revision", kv)

	execSQL(t, base, `UPDATE plugin_permission_grants SET status='revoked' WHERE permission='kv'`)
	if err := h.i.RefreshGrantsAt(ctx, authRevision(t, base)); err != nil {
		t.Fatal(err)
	}
	endedDenied(t, "kv call after the revocation", kv)
}
