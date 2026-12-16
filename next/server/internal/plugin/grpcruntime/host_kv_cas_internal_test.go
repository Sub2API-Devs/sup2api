package grpcruntime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/cluster"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// casSetNX, casSwap and casDelete are the three shapes of a
// KVCompareAndSwap request.
func casSetNX(ns, key, value string, ttl int64) *pluginv1.KVCompareAndSwapRequest {
	return &pluginv1.KVCompareAndSwapRequest{Namespace: ns, Key: key, Value: []byte(value), TtlSeconds: ttl}
}

func casSwap(ns, key, expect, value string, ttl int64) *pluginv1.KVCompareAndSwapRequest {
	return &pluginv1.KVCompareAndSwapRequest{Namespace: ns, Key: key, ExpectFound: true, Expect: []byte(expect), Value: []byte(value), TtlSeconds: ttl}
}

func casDelete(ns, key, expect string) *pluginv1.KVCompareAndSwapRequest {
	return &pluginv1.KVCompareAndSwapRequest{Namespace: ns, Key: key, ExpectFound: true, Expect: []byte(expect), Delete: true}
}

// cas runs one request and renders the answer: "true (v)", "false -".
func cas(t *testing.T, h *hostServer, in *pluginv1.KVCompareAndSwapRequest) string {
	t.Helper()
	r, err := h.KVCompareAndSwap(context.Background(), in)
	if err != nil {
		t.Fatalf("KVCompareAndSwap(%s): %v", in.GetKey(), err)
	}
	cur := "-"
	if r.GetFound() {
		cur = "(" + string(r.GetCurrent()) + ")"
	}
	return strconv.FormatBool(r.GetSwapped()) + " " + cur
}

// kvCASSemantics runs the semantics of KVCompareAndSwap against h, whose
// Redis is rdb and whose plugin keys start with prefix ("plugin:kv:pa:").
func kvCASSemantics(t *testing.T, h *hostServer, rdb redis.UniversalClient, prefix string) {
	t.Helper()
	ctx := context.Background()
	expect := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: %s, want %s", what, got, want)
		}
	}
	ttlOf := func(key string) time.Duration {
		t.Helper()
		d, err := rdb.TTL(ctx, prefix+"n:"+key).Result()
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	// Create when missing (SETNX), with a ttl; a second create conflicts and
	// answers the value that is there.
	expect("create", cas(t, h, casSetNX("n", "a", "one", 60)), "true (one)")
	if d := ttlOf("a"); d <= 55*time.Second || d > time.Minute {
		t.Fatalf("ttl of a = %v, want 60s", d)
	}
	expect("create again", cas(t, h, casSetNX("n", "a", "two", 0)), "false (one)")
	expect("swap with a stale expect", cas(t, h, casSwap("n", "a", "zzz", "two", 0)), "false (one)")
	expect("swap a missing key", cas(t, h, casSwap("n", "missing", "one", "two", 0)), "false -")
	expect("delete a missing key", cas(t, h, casDelete("n", "missing", "one")), "false -")
	if n, _ := rdb.Exists(ctx, prefix+"n:missing").Result(); n != 0 {
		t.Fatal("a failed swap created its key")
	}
	if v, _ := rdb.Get(ctx, prefix+"n:a").Result(); v != "one" {
		t.Fatalf("a failed swap changed a: %q", v)
	}

	// Swap: the new value with its own ttl; ttl 0 clears it, like KVSet.
	expect("swap", cas(t, h, casSwap("n", "a", "one", "two", 3600)), "true (two)")
	if d := ttlOf("a"); d <= 3595*time.Second || d > time.Hour {
		t.Fatalf("ttl after swap = %v, want 1h", d)
	}
	expect("swap without ttl", cas(t, h, casSwap("n", "a", "two", "three", 0)), "true (three)")
	if d := ttlOf("a"); d != -1 {
		t.Fatalf("ttl after a swap without one = %v, want none", d)
	}
	if r, err := h.KVGet(ctx, &pluginv1.KVGetRequest{Namespace: "n", Key: "a"}); err != nil || string(r.GetValue()) != "three" {
		t.Fatalf("KVGet after swap = %q %v", r.GetValue(), err)
	}

	// Delete: only with the right expect; value and ttl are ignored.
	expect("delete with a stale expect", cas(t, h, casDelete("n", "a", "two")), "false (three)")
	del := casDelete("n", "a", "three")
	del.Value, del.TtlSeconds = make([]byte, protocol.KVMaxValueBytes+1), -1
	expect("delete", cas(t, h, del), "true -")
	if n, _ := rdb.Exists(ctx, prefix+"n:a").Result(); n != 0 {
		t.Fatal("a survived its delete")
	}

	// Binary values compare byte for byte; an empty value is a value.
	bin := string([]byte{0, 0xff, '\n', 0})
	expect("create binary", cas(t, h, casSetNX("n", "b", bin, 0)), "true ("+bin+")")
	expect("swap binary, one byte off", cas(t, h, casSwap("n", "b", bin[:3]+"\x01", "x", 0)), "false ("+bin+")")
	expect("swap binary", cas(t, h, casSwap("n", "b", bin, "", 0)), "true ()")
	expect("create over an empty value", cas(t, h, casSetNX("n", "b", "y", 0)), "false ()")
	expect("swap an empty value", cas(t, h, casSwap("n", "b", "", "y", 0)), "true (y)")

	// The largest value and expect.
	big := strings.Repeat("v", protocol.KVMaxValueBytes)
	expect("create 64 KiB", cas(t, h, casSetNX("n", "big", big, 0))[:6], "true (")
	if got := cas(t, h, casSwap("n", "big", big, "small", 0)); got != "true (small)" {
		t.Fatalf("swap 64 KiB: %.20s", got)
	}

	// An expired key is missing.
	expect("create brief", cas(t, h, casSetNX("n", "brief", "x", 1)), "true (x)")
}

// casIncrementOnce adds one to the decimal counter at key ns/key with a
// compare-and-swap loop, starting from 1.
func casIncrementOnce(ctx context.Context, h *hostServer, ns, key string) error {
	in := casSetNX(ns, key, "1", 0)
	for {
		r, err := h.KVCompareAndSwap(ctx, in)
		if err != nil || r.GetSwapped() {
			return err
		}
		n, err := strconv.Atoi(string(r.GetCurrent()))
		if err != nil {
			return err
		}
		in = casSwap(ns, key, string(r.GetCurrent()), strconv.Itoa(n+1), 0)
	}
}

// kvCASConcurrentIncrements has workers goroutines add each to one counter:
// with an atomic compare-and-swap no increment is lost.
func kvCASConcurrentIncrements(t *testing.T, h *hostServer, workers, each int) {
	t.Helper()
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			for range each {
				if err := casIncrementOnce(ctx, h, "c", "counter"); err != nil {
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
	r, err := h.KVGet(ctx, &pluginv1.KVGetRequest{Namespace: "c", Key: "counter"})
	if err != nil || string(r.GetValue()) != strconv.Itoa(workers*each) {
		t.Fatalf("counter = %q %v, want %d", r.GetValue(), err, workers*each)
	}
}

func TestKVCompareAndSwapSemantics(t *testing.T) {
	mr, rdb, calls := kvRedis(t)
	h := kvEnv(t, "pa", kvGrant, rdb, nil)
	calls.take()
	if got := cas(t, h, casSetNX("n", "first", "v", 0)); got != "true (v)" {
		t.Fatal(got)
	}
	// One round trip: EVALSHA, and EVAL once on a server without the script.
	if got := calls.take(); !slices.Equal(got, []string{"evalsha", "eval"}) {
		t.Fatalf("first call: Redis commands = %v", got)
	}
	cas(t, h, casSetNX("n", "first", "w", 0))
	if got := calls.take(); !slices.Equal(got, []string{"evalsha"}) {
		t.Fatalf("Redis commands = %v, want one EVALSHA", got)
	}
	kvCASSemantics(t, h, rdb, "plugin:kv:pa:")
	mr.FastForward(2 * time.Second)
	if got := cas(t, h, casSetNX("n", "brief", "again", 0)); got != "true (again)" {
		t.Fatalf("create after expiry: %s", got)
	}
}

func TestKVCompareAndSwapConcurrentIncrements(t *testing.T) {
	_, rdb, _ := kvRedis(t)
	kvCASConcurrentIncrements(t, kvEnv(t, "pa", kvGrant, rdb, nil), 16, 25)
}

func TestKVCompareAndSwapRules(t *testing.T) {
	mr, rdb, calls := kvRedis(t)
	h := kvEnv(t, "pa", kvGrant, rdb, nil)
	big := make([]byte, protocol.KVMaxValueBytes+1)
	for name, c := range map[string]struct {
		in   *pluginv1.KVCompareAndSwapRequest
		want string
	}{
		"bad namespace":  {casSetNX("a:b", "k", "v", 0), "namespace must be"},
		"long namespace": {casSetNX(strings.Repeat("n", protocol.KVMaxNamespaceBytes+1), "k", "v", 0), "namespace must be"},
		"empty key":      {casSetNX("n", "", "v", 0), "key must be 1..512 bytes"},
		"long key":       {casSetNX("n", strings.Repeat("k", protocol.KVMaxKeyBytes+1), "v", 0), "key must be 1..512 bytes"},
		"value too big":  {casSetNX("n", "k", string(big), 0), "value exceeds 65536 bytes"},
		"expect too big": {casSwap("n", "k", string(big), "v", 0), "expect exceeds 65536 bytes"},
		"negative ttl":   {casSetNX("n", "k", "v", -1), "ttl_seconds must be"},
		"ttl too large":  {casSetNX("n", "k", "v", protocol.KVMaxTTLSeconds+1), "ttl_seconds must be"},
		"delete, long":   {casDelete("n", strings.Repeat("k", protocol.KVMaxKeyBytes+1), "v"), "key must be"},
	} {
		_, err := h.KVCompareAndSwap(context.Background(), c.in)
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), c.want) {
			t.Errorf("%s: %v, want InvalidArgument %q", name, err, c.want)
		}
	}
	if got := calls.take(); len(got) != 0 || len(mr.Keys()) != 0 {
		t.Fatalf("refused requests reached Redis: %v, keys %v", got, mr.Keys())
	}
	// The largest ttl is accepted by Redis.
	if got := cas(t, h, casSetNX("n", "forever", "f", protocol.KVMaxTTLSeconds)); got != "true (f)" {
		t.Fatal(got)
	}
	if got := mr.TTL("plugin:kv:pa:n:forever"); got != time.Duration(protocol.KVMaxTTLSeconds)*time.Second {
		t.Fatalf("largest ttl = %v", got)
	}
}

// Plugins cannot see or change each other's keys, nor other namespaces.
func TestKVCompareAndSwapIsScopedToThePluginAndNamespace(t *testing.T) {
	mr, rdb, _ := kvRedis(t)
	pa := kvEnv(t, "pa", kvGrant, rdb, nil)
	pb := kvEnv(t, "pb", kvGrant, rdb, nil)
	if got := cas(t, pa, casSetNX("n", "slot", "a", 0)); got != "true (a)" {
		t.Fatal(got)
	}
	if got := cas(t, pb, casSetNX("n", "slot", "b", 0)); got != "true (b)" {
		t.Fatalf("plugin pb sees pa's key: %s", got)
	}
	if got := cas(t, pa, casSetNX("other", "slot", "o", 0)); got != "true (o)" {
		t.Fatalf("namespace other sees n: %s", got)
	}
	if got := cas(t, pb, casDelete("n", "slot", "a")); got != "false (b)" {
		t.Fatalf("pb deletes with pa's value: %s", got)
	}
	// A key cannot leave its namespace: it is stored as given.
	if got := cas(t, pa, casSwap("n", "x:other:slot", "o", "hijack", 0)); got != "false -" {
		t.Fatalf("a key with ':' reached another namespace: %s", got)
	}
	want := []string{"plugin:kv:pa:n:slot", "plugin:kv:pa:other:slot", "plugin:kv:pb:n:slot"}
	if !slices.Equal(mr.Keys(), want) {
		t.Fatalf("redis keys = %v, want %v", mr.Keys(), want)
	}
	for key, v := range map[string]string{"plugin:kv:pa:n:slot": "a", "plugin:kv:pb:n:slot": "b", "plugin:kv:pa:other:slot": "o"} {
		if got, _ := mr.Get(key); got != v {
			t.Errorf("%s = %q, want %q", key, got, v)
		}
	}
}

func TestKVCompareAndSwapNeedsTheGrant(t *testing.T) {
	mr, rdb, calls := kvRedis(t)
	h := kvEnv(t, "pa", registry.Grants{"lock": json.RawMessage(`{}`)}, rdb, nil)
	for _, in := range []*pluginv1.KVCompareAndSwapRequest{casSetNX("n", "k", "v", 0), casDelete("n", "k", "v"), casSetNX("bad:ns", "", "v", -1)} {
		if _, err := h.KVCompareAndSwap(context.Background(), in); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("without the kv grant: %v", err)
		}
	}
	if got := calls.take(); len(got) != 0 || len(mr.Keys()) != 0 {
		t.Fatalf("a call without the grant reached Redis: %v", got)
	}
}

// A grant revoked in PostgreSQL stops the next call, before Redis; a held
// one costs one grant query and one Redis command.
func TestKVCompareAndSwapChecksTheGrantInPostgres(t *testing.T) {
	base := testutil.DB(t)
	ctx := context.Background()
	if _, err := base.SQL.ExecContext(ctx, `INSERT INTO plugins(key,name,status)VALUES('pa','{}','enabled');INSERT INTO plugin_permission_grants(plugin_key,permission,scope,status,plugin_version,manifest_hash)VALUES('pa','kv','{}','granted','1.0.0','hash')`); err != nil {
		t.Fatal(err)
	}
	db, queries := testutil.Traced(base)
	_, rdb, calls := kvRedis(t)
	h := kvEnv(t, "pa", kvGrant, rdb, db)
	cas(t, h, casSetNX("n", "k", "v", 0))
	queries.Take()
	calls.take()
	if got := cas(t, h, casSwap("n", "k", "v", "w", 0)); got != "true (w)" {
		t.Fatal(got)
	}
	if got := queries.Take(); len(got) != 1 || !strings.Contains(got[0], "plugin_permission_grants") {
		t.Errorf("PostgreSQL statements = %q, want the one grant check", got)
	}
	if got := calls.take(); !slices.Equal(got, []string{"evalsha"}) {
		t.Errorf("Redis commands = %v, want one EVALSHA", got)
	}
	if _, err := base.SQL.ExecContext(ctx, `UPDATE plugin_permission_grants SET status='revoked'`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.KVCompareAndSwap(ctx, casSwap("n", "k", "w", "x", 0)); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("revoked grant: %v", err)
	}
	if got := calls.take(); len(got) != 0 {
		t.Fatalf("a call with a revoked grant reached Redis: %v", got)
	}
}

func TestKVCompareAndSwapUnavailableWhenRedisIsDown(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1, DialerRetries: 1, DialTimeout: time.Second})
	t.Cleanup(func() { _ = rdb.Close() })
	h := kvEnv(t, "pa", kvGrant, rdb, nil)
	mr.Close()
	if _, err := h.KVCompareAndSwap(context.Background(), casSetNX("n", "k", "v", 0)); status.Code(err) != codes.Unavailable {
		t.Fatalf("redis down: %v", err)
	}
}

// kvCASScriptRefusesBadArguments hands the host's script arguments the host
// never sends: it must refuse them before it touches the key.
func kvCASScriptRefusesBadArguments(t *testing.T, rdb redis.UniversalClient, key string) {
	t.Helper()
	ctx := context.Background()
	for name, c := range map[string]struct {
		keys []string
		args []any
	}{
		"negative ttl":      {[]string{key}, []any{"0", "", "0", "v", "-1"}},
		"ttl not a number":  {[]string{key}, []any{"0", "", "0", "v", "soon"}},
		"fractional ttl":    {[]string{key}, []any{"0", "", "0", "v", "1.5"}},
		"bad flag":          {[]string{key}, []any{"yes", "", "0", "v", "0"}},
		"missing arguments": {[]string{key}, []any{"0", "", "0", "v"}},
		"two keys":          {[]string{key, key + "2"}, []any{"0", "", "0", "v", "0"}},
	} {
		if err := kvCASScript.Run(ctx, rdb, c.keys, c.args...).Err(); err == nil || !strings.Contains(err.Error(), "kv cas") {
			t.Errorf("script with %s: %v", name, err)
		}
		if n, err := rdb.Exists(ctx, key, key+"2").Result(); err != nil || n != 0 {
			t.Fatalf("script with %s wrote %d keys (%v)", name, n, err)
		}
	}
}

func TestKVCompareAndSwapScriptChecksItsArguments(t *testing.T) {
	_, rdb, _ := kvRedis(t)
	kvCASScriptRefusesBadArguments(t, rdb, "plugin:kv:pa:n:k")
}

// Against a real server (CI sets TEST_REDIS_URL; skipped locally without
// it): the script on a real Lua engine, real ttls and expiry, and real
// concurrency.
func TestKVCompareAndSwapRealRedis(t *testing.T) {
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("TEST_REDIS_URL not set")
	}
	opt, err := cluster.ParseRedisURL(url)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(opt)
	t.Cleanup(func() { _ = rdb.Close() })
	ctx := context.Background()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Fatalf("redis: %v", err)
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	plugin := "kvc" + hex.EncodeToString(b)
	prefix := "plugin:kv:" + plugin + ":"
	t.Cleanup(func() {
		if keys, _ := rdb.Keys(context.Background(), prefix+"*").Result(); len(keys) > 0 {
			_ = rdb.Del(context.Background(), keys...).Err()
		}
	})
	h := kvEnv(t, plugin, kvGrant, rdb, nil)
	kvCASSemantics(t, h, rdb, prefix)
	time.Sleep(1200 * time.Millisecond)
	if got := cas(t, h, casSetNX("n", "brief", "again", 0)); got != "true (again)" {
		t.Fatalf("create after expiry: %s", got)
	}
	kvCASConcurrentIncrements(t, h, 32, 20)
	kvCASScriptRefusesBadArguments(t, rdb, prefix+"s:k")
}
