package subhubclient

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type plan struct {
	Name string `json:"name"`
}

func TestAccountCache(t *testing.T) {
	h := newFakeHost()
	var fills [][]int64
	var fillErr error
	c := NewAccountCache(AccountCacheConfig[plan]{Host: h.fn(), Namespace: "plan", TTL: time.Hour, Fill: func(_ context.Context, ids []int64) (map[int64]plan, error) {
		fills = append(fills, ids)
		return map[int64]plan{1: {"one"}, 2: {"two"}}, fillErr
	}})
	clk := &clock{testNow}
	c.now = clk.now

	want := map[int64]plan{1: {"one"}, 2: {"two"}}
	for range 2 {
		got, err := c.GetMany(t.Context(), []int64{1, 2, 3, 1, 0})
		if err != nil || !maps.Equal(got, want) {
			t.Fatalf("GetMany = %v, %v", got, err)
		}
	}
	if len(fills) != 1 || !slices.Equal(fills[0], []int64{1, 2, 3}) || h.kv.count("Get") != 1 {
		t.Errorf("fills %v, %d reads", fills, h.kv.count("Get"))
	}
	if h.kv.raw("plan", "1") != `{"name":"one"}` || h.kv.ttls["plan\x001"] != time.Hour || h.kv.raw("plan", "3") != "" {
		t.Errorf("KV %q", h.kv.items)
	}

	// The entry of another node shows after MemoTTL, without a fill; the
	// account without a value is asked about again after NegativeTTL.
	if err := h.kv.Set(t.Context(), "plan", "1", []byte(`{"name":"uno"}`), 0); err != nil {
		t.Fatal(err)
	}
	clk.t = testNow.Add(cacheMemoTTL)
	if v, ok, err := c.Get(t.Context(), 1); v.Name != "uno" || !ok || err != nil || len(fills) != 1 {
		t.Errorf("Get = %v, %v, %v; fills %v", v, ok, err, fills)
	}
	clk.t = testNow.Add(cacheNegativeTTL)
	fillErr = errors.New("hub down")
	if _, ok, err := c.Get(t.Context(), 3); ok || !errors.Is(err, fillErr) || len(fills) != 2 {
		t.Errorf("Get = %v, %v; fills %v", ok, err, fills)
	}

	if err := c.Store(t.Context(), 3, plan{"three"}); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := c.Get(t.Context(), 3); !ok || v.Name != "three" {
		t.Errorf("after Store: %v, %v", v, ok)
	}
	if err := c.Delete(t.Context(), 3); err != nil || h.kv.raw("plan", "3") != "" {
		t.Errorf("after Delete: %v", err)
	}
	if _, _, err := c.Get(t.Context(), 3); !errors.Is(err, fillErr) {
		t.Error("Delete kept the value")
	}

	stored := NewAccountCache(AccountCacheConfig[plan]{Host: h.fn(), Namespace: "plan"})
	if _, ok, err := stored.Get(t.Context(), 99); ok || err != nil {
		t.Errorf("without Fill: %v, %v", ok, err)
	}
}

func TestAccountCacheSharesFills(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFakeHost()
		var fills atomic.Int32
		c := NewAccountCache(AccountCacheConfig[plan]{Host: h.fn(), Namespace: "plan", Fill: func(ctx context.Context, ids []int64) (map[int64]plan, error) {
			fills.Add(1)
			select {
			case <-time.After(time.Second):
				return map[int64]plan{1: {"one"}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}})
		// The first caller gives up; the ones that joined it do not suffer.
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, _, err := c.Get(ctx, 1); !errors.Is(err, context.Canceled) {
				t.Errorf("canceled caller: %v", err)
			}
		})
		synctest.Wait()
		for range 10 {
			wg.Go(func() {
				if v, ok, err := c.Get(t.Context(), 1); !ok || v.Name != "one" || err != nil {
					t.Errorf("Get = %v, %v, %v", v, ok, err)
				}
			})
		}
		synctest.Wait()
		cancel()
		wg.Wait()
		if n := fills.Load(); n != 1 {
			t.Errorf("%d fills", n)
		}
	})
}

// A fill must not replace what was stored while it ran, here or on another
// node.
func TestAccountCacheFillIsNotNewerThanStore(t *testing.T) {
	h := newFakeHost()
	other := NewAccountCache(AccountCacheConfig[plan]{Host: h.fn(), Namespace: "plan"})
	var c *AccountCache[plan]
	storeIn := func() *AccountCache[plan] { return c }
	c = NewAccountCache(AccountCacheConfig[plan]{Host: h.fn(), Namespace: "plan", Fill: func(ctx context.Context, ids []int64) (map[int64]plan, error) {
		return map[int64]plan{ids[0]: {"old"}}, storeIn().Store(ctx, ids[0], plan{"new"})
	}})
	for id, where := range map[int64]*AccountCache[plan]{1: c, 2: other} {
		storeIn = func() *AccountCache[plan] { return where }
		if _, _, err := c.Get(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if v, _, _ := c.Get(t.Context(), id); v.Name != "new" || h.kv.raw("plan", accountKVKey(id)) != `{"name":"new"}` {
			t.Errorf("account %d: %v, KV %s", id, v, h.kv.raw("plan", accountKVKey(id)))
		}
	}
}

func TestRemoteSettingsCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fetches atomic.Int32
		var fail atomic.Bool
		down := errors.New("hub down")
		c := NewRemoteSettingsCache(func(context.Context) (int32, error) {
			time.Sleep(time.Second)
			n := fetches.Add(1)
			if fail.Load() {
				return 0, down
			}
			return n, nil
		})
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				if v, ok, err := c.Get(t.Context()); v != 1 || !ok || err != nil {
					t.Errorf("Get = %v, %v, %v", v, ok, err)
				}
			})
		}
		wg.Wait()

		// A hub that is down: the last settings stay, and it is left alone.
		fail.Store(true)
		time.Sleep(remoteSettingsTTL)
		for range 3 {
			if v, ok, err := c.Get(t.Context()); v != 1 || !ok || !errors.Is(err, down) {
				t.Errorf("hub down: %v, %v, %v", v, ok, err)
			}
		}
		if n := fetches.Load(); n != 2 {
			t.Errorf("%d fetches, want 2", n)
		}

		// A fetch under way does not replace what was stored meanwhile.
		fail.Store(false)
		time.Sleep(remoteSettingsTTL)
		wg.Go(func() { _, _, _ = c.Get(t.Context()) })
		synctest.Wait()
		c.Store(100)
		wg.Wait()
		if v, _, err := c.Get(t.Context()); v != 100 || err != nil {
			t.Errorf("after Store: %v, %v", v, err)
		}
		c.Reset()
		if v, _, _ := c.Get(t.Context()); v != 4 {
			t.Errorf("after Reset: %v", v)
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		c.Reset()
		if _, ok, err := c.Get(ctx); ok || !errors.Is(err, context.Canceled) {
			t.Errorf("canceled: %v, %v", ok, err)
		}
		time.Sleep(2 * time.Second)
	})
}
