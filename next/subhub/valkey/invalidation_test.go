package valkey_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

func TestInvalidateAPIKeysDetachesFromCanceledContext(t *testing.T) {
	t.Parallel()
	_, cli := openMiniValkey(t)
	ctx := context.Background()

	raw1, _, hash1, err := crypto.GenerateAPIKey(crypto.KeyPrefixesFor(codexIdentity()), crypto.KeyKindAccount)
	if err != nil {
		t.Fatal(err)
	}
	raw2, _, hash2, err := crypto.GenerateAPIKey(crypto.KeyPrefixesFor(codexIdentity()), crypto.KeyKindAdmin)
	if err != nil {
		t.Fatal(err)
	}

	if err := cli.SetCachedAPIKey(ctx, hash1, valkey.CachedAPIKey{ID: 1, Kind: crypto.KeyKindAccount, AccountID: 10, Status: "active"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := cli.SetCachedAPIKey(ctx, hash2, valkey.CachedAPIKey{ID: 2, Kind: crypto.KeyKindAdmin, Status: "active"}, time.Minute); err != nil {
		t.Fatal(err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	// Both hash and raw key forms must normalize and still evict when caller ctx is canceled.
	cli.InvalidateAPIKeys(canceledCtx, hash1, raw2)
	if _, err := cli.GetCachedAPIKey(ctx, raw1); err != valkey.ErrNotFound {
		t.Fatalf("expected hash1 evicted after canceled-ctx InvalidateAPIKeys, got err=%v", err)
	}
	if _, err := cli.GetCachedAPIKey(ctx, hash2); err != valkey.ErrNotFound {
		t.Fatalf("expected hash2 evicted after canceled-ctx InvalidateAPIKeys, got err=%v", err)
	}
}

type flakyPipelineHook struct {
	failRemaining atomic.Int32
	calls         atomic.Int32
}

func (h *flakyPipelineHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *flakyPipelineHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		return next(ctx, cmd)
	}
}

func (h *flakyPipelineHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		h.calls.Add(1)
		for {
			rem := h.failRemaining.Load()
			if rem <= 0 {
				return next(ctx, cmds)
			}
			if h.failRemaining.CompareAndSwap(rem, rem-1) {
				return errors.New("transient pipeline socket reset")
			}
		}
	}
}

func TestInvalidateAPIKeysTransientRetryAndPersistentFailureLog(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	hook := &flakyPipelineHook{}
	rdb.AddHook(hook)
	cli := valkey.New(rdb, codexOptions("", "cxhub:"))
	ctx := context.Background()

	raw1, _, hash1, err := crypto.GenerateAPIKey(crypto.KeyPrefixesFor(codexIdentity()), crypto.KeyKindAccount)
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.SetCachedAPIKey(ctx, hash1, valkey.CachedAPIKey{ID: 11, Kind: crypto.KeyKindAccount, AccountID: 11, Status: "active"}, time.Minute); err != nil {
		t.Fatal(err)
	}

	// 1. Single transient pipeline failure retries once and writes the revocation tombstone.
	hook.calls.Store(0)
	hook.failRemaining.Store(1)
	cli.InvalidateAPIKeys(ctx, raw1)
	if gotCalls := hook.calls.Load(); gotCalls != 2 {
		t.Fatalf("expected 2 pipeline attempts (initial + 1 retry), got %d", gotCalls)
	}
	if _, err := cli.GetCachedAPIKey(ctx, hash1); !errors.Is(err, valkey.ErrNotFound) {
		t.Fatalf("expected key invalidated after transient retry, got err=%v", err)
	}

	// 2. Persistent failure across both attempts surfaces error and logs structured failure.
	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(prevLogger)

	hook.calls.Store(0)
	hook.failRemaining.Store(5)
	if err := cli.InvalidateAPIKeysWithError(ctx, hash1); err == nil {
		t.Fatal("expected InvalidateAPIKeysWithError to return error when both attempts fail")
	}
	hook.failRemaining.Store(5)
	cli.InvalidateAPIKeys(ctx, hash1)
	if !strings.Contains(logBuf.String(), "failed to invalidate cached api keys") {
		t.Fatalf("expected structured error log on persistent InvalidateAPIKeys failure, got %q", logBuf.String())
	}

	// 3. Single-key InvalidateAPIKey shares the exact same transient retry and persistent error+log behavior.
	rawSingle, _, hashSingle, err := crypto.GenerateAPIKey(crypto.KeyPrefixesFor(codexIdentity()), crypto.KeyKindAccount)
	if err != nil {
		t.Fatal(err)
	}
	hook.failRemaining.Store(0)
	if err := cli.SetCachedAPIKey(ctx, hashSingle, valkey.CachedAPIKey{ID: 12, Kind: crypto.KeyKindAccount, AccountID: 12, Status: "active"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	hook.calls.Store(0)
	hook.failRemaining.Store(1)
	if err := cli.InvalidateAPIKey(ctx, rawSingle); err != nil {
		t.Fatalf("expected InvalidateAPIKey to succeed on retry after 1 transient failure, got %v", err)
	}
	if gotCalls := hook.calls.Load(); gotCalls != 2 {
		t.Fatalf("expected InvalidateAPIKey to perform 2 attempts, got %d", gotCalls)
	}
	if _, err := cli.GetCachedAPIKey(ctx, hashSingle); !errors.Is(err, valkey.ErrNotFound) {
		t.Fatalf("expected single key invalidated after transient retry, got err=%v", err)
	}

	logBuf.Reset()
	hook.failRemaining.Store(5)
	if err := cli.InvalidateAPIKey(ctx, hashSingle); err == nil {
		t.Fatal("expected InvalidateAPIKey to return error on persistent failure")
	}
	if !strings.Contains(logBuf.String(), "failed to invalidate cached api keys") {
		t.Fatalf("expected structured error log on persistent InvalidateAPIKey failure, got %q", logBuf.String())
	}
}
