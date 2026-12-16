package grpcruntime

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// grantEnv is a hostServer for plugin "pa" whose grants (kv and lock, scope
// {}) are in PostgreSQL and loaded into its snapshot the way the runtime
// loads them; the returned statements trace the instance's database.
func grantEnv(t *testing.T) (*hostServer, *store.DB, *testutil.Statements) {
	t.Helper()
	base := testutil.DB(t)
	if _, err := base.SQL.ExecContext(context.Background(), `INSERT INTO plugins(key,name,status)VALUES('pa','{}','enabled');
		INSERT INTO plugin_permission_grants(plugin_key,permission,scope,status,plugin_version,manifest_hash)VALUES
		('pa','kv','{}','granted','1.0.0','hash'),('pa','lock','{}','granted','1.0.0','hash')`); err != nil {
		t.Fatal(err)
	}
	db, queries := testutil.Traced(base)
	_, rdb, _ := kvRedis(t)
	h := kvEnv(t, "pa", nil, rdb, db)
	h.i.rt.RefreshPlugin(context.Background(), "pa")
	if !h.i.Grants().Has("kv") || !h.i.Grants().Has("lock") {
		t.Fatalf("snapshot after refresh = %v", h.i.Grants())
	}
	queries.Take()
	return h, base, queries
}

func execSQL(t *testing.T, db *store.DB, sql string) {
	t.Helper()
	if _, err := db.SQL.ExecContext(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

// Host calls read the grant snapshot only: no PostgreSQL statement. A
// revocation reaches them when the snapshot is refreshed - at once on the
// node that writes it (RefreshPlugin) - not before.
func TestHostCallsAuthorizeFromTheSnapshot(t *testing.T) {
	h, base, queries := grantEnv(t)
	ctx := context.Background()
	for range 3 {
		if _, err := h.KVSet(ctx, &pluginv1.KVSetRequest{Namespace: "n", Key: "k", Value: []byte("v")}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.KVGet(ctx, &pluginv1.KVGetRequest{Namespace: "n", Key: "k"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := queries.Take(); len(got) != 0 {
		t.Fatalf("Host calls ran PostgreSQL statements: %q", got)
	}

	execSQL(t, base, `UPDATE plugin_permission_grants SET status='revoked' WHERE permission='kv'`)
	if _, err := h.KVGet(ctx, &pluginv1.KVGetRequest{Namespace: "n", Key: "k"}); err != nil {
		t.Fatalf("before the refresh the snapshot still holds the grant: %v", err)
	}
	h.i.rt.RefreshPlugin(ctx, "pa")
	if _, err := h.KVGet(ctx, &pluginv1.KVGetRequest{Namespace: "n", Key: "k"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("the next call after the refresh: %v", err)
	}
	if err := h.require(ctx, "lock"); err != nil {
		t.Fatalf("an unchanged grant: %v", err)
	}
}

// running starts a Host call through fenceUnary that requires permission
// and then waits until its context ends; the returned channel yields the
// call's error.
func running(t *testing.T, h *hostServer, permission string) (<-chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	started, done := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := fenceUnary(ctx, nil, &grpc.UnaryServerInfo{}, func(ctx context.Context, _ any) (any, error) {
			if err := h.require(ctx, permission); err != nil {
				started <- err
				return nil, err
			}
			started <- nil
			<-ctx.Done()
			return nil, ctx.Err()
		})
		done <- err
	}()
	if err := <-started; err != nil {
		t.Fatalf("%s call refused: %v", permission, err)
	}
	return done, cancel
}

func stillRunning(t *testing.T, what string, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("%s ended: %v", what, err)
	case <-time.After(100 * time.Millisecond):
	}
}

func endedDenied(t *testing.T, what string, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("%s ended with %v, want PermissionDenied", what, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s was not cancelled", what)
	}
}

// A refresh that revokes a grant cancels the Host calls running under it
// (the fence); calls under the other grants go on.
func TestRevocationCancelsRunningHostCalls(t *testing.T) {
	h, base, _ := grantEnv(t)
	kv, endKV := running(t, h, "kv")
	defer endKV()
	lock, endLock := running(t, h, "lock")
	defer endLock()

	// A refresh that changes nothing cancels nothing.
	h.i.rt.RefreshPlugin(context.Background(), "pa")
	stillRunning(t, "kv call after an unchanged refresh", kv)

	execSQL(t, base, `UPDATE plugin_permission_grants SET status='revoked' WHERE permission='kv'`)
	h.i.rt.RefreshPlugin(context.Background(), "pa")
	endedDenied(t, "kv call after the revocation", kv)
	stillRunning(t, "lock call", lock)
	endLock()
	if err := <-lock; status.Code(err) == codes.PermissionDenied {
		t.Fatalf("lock call: %v", err)
	}
}

// A changed scope fences the calls authorized by the previous one; new
// calls run under the new scope.
func TestScopeChangeCancelsRunningHostCalls(t *testing.T) {
	h, base, _ := grantEnv(t)
	kv, endKV := running(t, h, "kv")
	defer endKV()
	execSQL(t, base, `UPDATE plugin_permission_grants SET scope='{"namespaces":"n"}' WHERE permission='kv'`)
	h.i.rt.RefreshPlugin(context.Background(), "pa")
	endedDenied(t, "kv call after the scope change", kv)
	again, endAgain := running(t, h, "kv")
	defer endAgain()
	stillRunning(t, "kv call under the new scope", again)
}

// A call that finished before the fence fired keeps its answer; a call
// that fails for its own reason keeps its error.
func TestFenceKeepsAnswersOfUnfencedCalls(t *testing.T) {
	h, _, _ := grantEnv(t)
	resp, err := fenceUnary(context.Background(), nil, &grpc.UnaryServerInfo{}, func(ctx context.Context, _ any) (any, error) {
		return "ok", h.require(ctx, "kv")
	})
	if err != nil || resp != "ok" {
		t.Fatalf("answer = %v, %v", resp, err)
	}
	mine := errors.New("mine")
	if _, err := fenceUnary(context.Background(), nil, &grpc.UnaryServerInfo{}, func(context.Context, any) (any, error) {
		return nil, mine
	}); !errors.Is(err, mine) {
		t.Fatalf("error = %v", err)
	}
}

// A Configure the plugin is slow to acknowledge (configMu held) does not
// hold back a revocation: RefreshPlugin publishes the new snapshot before it
// waits to reconfigure.
func TestRevocationDoesNotWaitForConfigure(t *testing.T) {
	h, base, _ := grantEnv(t)
	ctx := context.Background()
	h.i.configMu.Lock() // a Configure in flight
	execSQL(t, base, `UPDATE plugin_permission_grants SET status='revoked' WHERE permission='kv'`)
	done := make(chan struct{})
	go func() {
		h.i.rt.RefreshPlugin(ctx, "pa")
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for h.i.Grants().Has("kv") {
		if time.Now().After(deadline) {
			h.i.configMu.Unlock()
			t.Fatal("the revocation waited for the Configure in flight")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := h.KVGet(ctx, &pluginv1.KVGetRequest{Namespace: "n", Key: "k"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("call during the Configure: %v", err)
	}
	h.i.configMu.Unlock()
	<-done
}
