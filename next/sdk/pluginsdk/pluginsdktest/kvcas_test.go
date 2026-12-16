package pluginsdktest

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

func casResult(r pluginsdk.KVCASResult) string {
	cur := "-"
	if r.Found {
		cur = "(" + string(r.Current) + ")"
	}
	return strconv.FormatBool(r.Swapped) + " " + cur
}

// A plugin's compare-and-swap through the SDK and the fake host.
func TestFakeHostKVCompareAndSwapThroughTheSDK(t *testing.T) {
	fh := NewFakeHost()
	p := &kvPlugin{}
	Start(t, p, Options{Host: fh, Manifest: []byte(kvManifest)})
	ctx, kv := context.Background(), p.host.KV()
	cas := func(key string, req pluginsdk.KVCASRequest) string {
		t.Helper()
		r, err := pluginsdk.KVCompareAndSwap(ctx, kv, "slots", key, req)
		if err != nil {
			t.Fatalf("KVCompareAndSwap(%s): %v", key, err)
		}
		return casResult(r)
	}
	expectCAS := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: %s, want %s", what, got, want)
		}
	}

	expectCAS("create when missing", cas("a", pluginsdk.KVCASRequest{Value: []byte("one"), TTL: 1500 * time.Millisecond}), "true (one)")
	expectCAS("create when present", cas("a", pluginsdk.KVCASRequest{Value: []byte("two")}), "false (one)")
	expectCAS("swap with a stale expect", cas("a", pluginsdk.KVCASRequest{ExpectFound: true, Expect: []byte("zzz"), Value: []byte("two")}), "false (one)")
	expectCAS("swap on a missing key", cas("missing", pluginsdk.KVCASRequest{ExpectFound: true, Expect: []byte("one"), Value: []byte("two")}), "false -")
	// The ttl was rounded up to 2 seconds.
	fh.mu.Lock()
	if d := time.Until(fh.kv[kvKey("slots", "a")].expires); d <= time.Second || d > 2*time.Second {
		t.Errorf("ttl of a = %v, want 2s", d)
	}
	fh.mu.Unlock()
	expectCAS("swap", cas("a", pluginsdk.KVCASRequest{ExpectFound: true, Expect: []byte("one"), Value: []byte("two"), TTL: time.Hour}), "true (two)")
	if v, found, err := kv.Get(ctx, "slots", "a"); err != nil || !found || string(v) != "two" {
		t.Fatalf("Get after swap = %q %v %v", v, found, err)
	}
	expectCAS("delete with a stale expect", cas("a", pluginsdk.KVCASRequest{ExpectFound: true, Expect: []byte("one"), Delete: true}), "false (two)")
	expectCAS("delete", cas("a", pluginsdk.KVCASRequest{ExpectFound: true, Expect: []byte("two"), Delete: true}), "true -")
	if _, found, _ := kv.Get(ctx, "slots", "a"); found {
		t.Fatal("a survived its delete")
	}
	// An expired entry is missing.
	expectCAS("create again", cas("b", pluginsdk.KVCASRequest{Value: []byte("old"), TTL: time.Second}), "true (old)")
	fh.mu.Lock()
	it := fh.kv[kvKey("slots", "b")]
	it.expires = time.Now().Add(-time.Millisecond)
	fh.kv[kvKey("slots", "b")] = it
	fh.mu.Unlock()
	expectCAS("create over an expired entry", cas("b", pluginsdk.KVCASRequest{Value: []byte("new")}), "true (new)")
	fh.mu.Lock()
	if !fh.kv[kvKey("slots", "b")].expires.IsZero() {
		t.Error("a write without a ttl kept an expiry")
	}
	fh.mu.Unlock()
	// Namespaces are apart.
	if r, err := pluginsdk.KVCompareAndSwap(ctx, kv, "other", "b", pluginsdk.KVCASRequest{Value: []byte("x")}); err != nil || casResult(r) != "true (x)" {
		t.Fatalf("other namespace: %s %v", casResult(r), err)
	}

	// The rules: refused before the host is called.
	calls := fh.KVCalls()["KVCompareAndSwap"]
	for name, req := range map[string]pluginsdk.KVCASRequest{
		"negative ttl":   {Value: []byte("v"), TTL: -time.Nanosecond},
		"value too big":  {Value: make([]byte, protocol.KVMaxValueBytes+1)},
		"expect too big": {ExpectFound: true, Expect: make([]byte, protocol.KVMaxValueBytes+1), Value: []byte("v")},
	} {
		if _, err := pluginsdk.KVCompareAndSwap(ctx, kv, "slots", "c", req); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := pluginsdk.KVCompareAndSwap(ctx, kv, "a:b", "c", pluginsdk.KVCASRequest{}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("bad namespace: %v", err)
	}
	if got := fh.KVCalls()["KVCompareAndSwap"]; got != calls {
		t.Fatalf("refused requests reached the host: %d calls", got-calls)
	}
	// The fake applies the same rules to a request that skips the SDK.
	if _, err := fh.KVCompareAndSwap(ctx, &pluginv1.KVCompareAndSwapRequest{Namespace: "slots", Key: "c", Value: []byte("v"), TtlSeconds: -1}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("fake, negative ttl: %v", err)
	}
	if _, found, _ := kv.Get(ctx, "slots", "c"); found {
		t.Fatal("a refused request stored c")
	}
}

// Compare-and-swap is atomic: concurrent increments lose no update.
func TestFakeHostKVCompareAndSwapConcurrentIncrements(t *testing.T) {
	p := &kvPlugin{}
	Start(t, p, Options{Manifest: []byte(kvManifest)})
	ctx, kv := context.Background(), p.host.KV()
	const workers, each = 16, 25
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			for range each {
				if err := casIncrement(ctx, kv, "n", "counter"); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	v, _, err := kv.Get(ctx, "n", "counter")
	if err != nil || string(v) != strconv.Itoa(workers*each) {
		t.Fatalf("counter = %q %v, want %d", v, err, workers*each)
	}
}

// casIncrement adds one to the decimal counter at key with a CAS loop.
func casIncrement(ctx context.Context, kv pluginsdk.KV, ns, key string) error {
	req := pluginsdk.KVCASRequest{Value: []byte("1")}
	for range 10000 {
		r, err := pluginsdk.KVCompareAndSwap(ctx, kv, ns, key, req)
		if err != nil || r.Swapped {
			return err
		}
		n, err := strconv.Atoi(string(r.Current))
		if err != nil {
			return err
		}
		req = pluginsdk.KVCASRequest{ExpectFound: true, Expect: r.Current, Value: []byte(strconv.Itoa(n + 1))}
	}
	return errors.New("increment did not converge")
}
