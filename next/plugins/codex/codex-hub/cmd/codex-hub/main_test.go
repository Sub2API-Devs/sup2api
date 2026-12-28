package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/valkey"
)

func TestWrapConnErrorPreservesChainAndRedactsCredentials(t *testing.T) {
	t.Parallel()

	// Normal driver error without embedded credentials preserves %w unwrapping.
	wrapped := wrapConnError("valkey ping failed", context.DeadlineExceeded, "redis://:topSecretRedisPw@127.0.0.1:6379/1")
	if !errors.Is(wrapped, context.DeadlineExceeded) {
		t.Fatalf("expected errors.Is(context.DeadlineExceeded) to succeed, got %v", wrapped)
	}
	if !strings.Contains(wrapped.Error(), "valkey ping failed:") {
		t.Fatalf("unexpected wrapped error string: %q", wrapped.Error())
	}

	// Synthetic error echoing a DSN password must have credentials scrubbed.
	dsn := "postgres://cxhub:superSecretDBPass99@db.example.internal:5432/sub2api"
	leakingErr := errors.New("dial failed for postgres://cxhub:superSecretDBPass99@db.example.internal:5432/sub2api (auth superSecretDBPass99)")
	safeErr := wrapConnError("database ping failed", leakingErr, dsn)
	if strings.Contains(safeErr.Error(), "superSecretDBPass99") {
		t.Fatalf("wrapConnError leaked DSN password: %q", safeErr.Error())
	}
	if !strings.Contains(safeErr.Error(), "database ping failed:") {
		t.Fatalf("unexpected safeErr text: %q", safeErr.Error())
	}

	// Key=value PostgreSQL DSN password=... must also be scrubbed.
	kvDSN := "host=db.example.internal port=5432 user=cxhub password=kvSecretPass4455 dbname=sub2api"
	kvErr := errors.New("pg connect failed: host=db.example.internal user=cxhub password=kvSecretPass4455 sslmode=disable")
	safeKV := wrapConnError("database ping failed", kvErr, kvDSN)
	if strings.Contains(safeKV.Error(), "kvSecretPass4455") || !strings.Contains(safeKV.Error(), "password=[redacted]") {
		t.Fatalf("wrapConnError failed to scrub key=value DSN password: %q", safeKV.Error())
	}
}

func TestAcquireSingletonLeaseIfEnabledAndOptOut(t *testing.T) {
	t.Parallel()
	mr := miniredis.RunT(t)
	ctx := context.Background()

	vk, err := valkey.Open(valkey.Options{
		RedisURL: "redis://" + mr.Addr(),
		RedisDB:  1,
		Prefix:   config.DefaultRedisPrefix,
	})
	if err != nil {
		t.Fatalf("valkey.Open: %v", err)
	}
	t.Cleanup(func() { _ = vk.Close() })

	cfgEnforced := &config.Config{IgnoreSingletonLease: false}
	g1, err := acquireSingletonLeaseIfEnabled(ctx, vk, cfgEnforced, nil)
	if err != nil || g1 == nil {
		t.Fatalf("acquireSingletonLeaseIfEnabled 1 = (%v, %v)", g1, err)
	}
	defer func() { _ = g1.Close() }()

	if _, err2 := acquireSingletonLeaseIfEnabled(ctx, vk, cfgEnforced, nil); !errors.Is(err2, valkey.ErrSingletonLeaseHeld) {
		t.Fatalf("2nd instance without opt-out err = %v, want ErrSingletonLeaseHeld", err2)
	}

	cfgOptOut := &config.Config{IgnoreSingletonLease: true}
	gOpt, errOpt := acquireSingletonLeaseIfEnabled(ctx, vk, cfgOptOut, nil)
	if errOpt != nil || gOpt != nil {
		t.Fatalf("opt-out acquireSingletonLeaseIfEnabled = (%v, %v), want (nil, nil)", gOpt, errOpt)
	}

	if err := g1.Release(ctx); err != nil {
		t.Fatalf("g1.Release: %v", err)
	}
	gRestart, errRestart := acquireSingletonLeaseIfEnabled(ctx, vk, cfgEnforced, nil)
	if errRestart != nil || gRestart == nil {
		t.Fatalf("restart after release = (%v, %v)", gRestart, errRestart)
	}
	_ = gRestart.Release(ctx)

	// Verify wrapLeaseLostCallback cancels process context with the fencing cause.
	procCtx, fenceCancel := context.WithCancelCause(ctx)
	defer fenceCancel(nil)
	lostFn := wrapLeaseLostCallback(nil, []func(error){func(e error) { fenceCancel(e) }})
	gFenced, errFenced := vk.StartSingletonLeaseGuard(ctx, "inst-main", 60*time.Millisecond, nil, lostFn)
	if errFenced != nil {
		t.Fatalf("StartSingletonLeaseGuard: %v", errFenced)
	}
	defer func() { _ = gFenced.Close() }()
	_ = mr.DB(1).Set(valkey.SingletonLeaseKey, "inst-new-primary")
	select {
	case <-procCtx.Done():
		if !errors.Is(context.Cause(procCtx), valkey.ErrSingletonLeaseHeld) {
			t.Fatalf("procCtx cause = %v, want ErrSingletonLeaseHeld", context.Cause(procCtx))
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for procCtx cancellation on singleton lease loss")
	}
}
