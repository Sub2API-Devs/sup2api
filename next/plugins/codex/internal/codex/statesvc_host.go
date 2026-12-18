package codex

import (
	"context"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// hostStateStore is the stateStore on the core's plugin KV (namespace
// stateNamespace); compare-and-swap is pluginsdk.KVCompareAndSwap
// (probeStateCAS checks the core has it).
type hostStateStore struct{ kv pluginsdk.KV }

func (h hostStateStore) GetMany(ctx context.Context, keys []string) ([]pluginsdk.KVValue, error) {
	return pluginsdk.KVGetMany(ctx, h.kv, stateNamespace, keys)
}

func (h hostStateStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return h.kv.Set(ctx, stateNamespace, key, value, ttl)
}

func (h hostStateStore) SetMany(ctx context.Context, items []pluginsdk.KVItem) error {
	return pluginsdk.KVSetMany(ctx, h.kv, stateNamespace, items)
}

func (h hostStateStore) Delete(ctx context.Context, keys []string) error {
	return pluginsdk.KVDeleteMany(ctx, h.kv, stateNamespace, keys)
}

func (h hostStateStore) CompareAndSwap(ctx context.Context, key string, req casRequest) (casResult, error) {
	res, err := pluginsdk.KVCompareAndSwap(ctx, h.kv, stateNamespace, key, pluginsdk.KVCASRequest{
		ExpectFound: req.ExpectFound, Expect: req.Expect, Value: req.Value, Delete: req.Delete, TTL: req.TTL,
	})
	return casResult{Swapped: res.Swapped, Found: res.Found, Current: res.Current}, err
}
