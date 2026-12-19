package pluginsdktest

import (
	"bytes"
	"context"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// KVCompareAndSwap of the fake follows the host (CONTRACTS §166): the rules
// are protocol.CheckKVCompareAndSwap, and the compare and the write happen
// under the fake's lock, so concurrent calls are atomic like the host's
// script. An expired entry counts as missing. The fake has no grants.
func (f *FakeHost) KVCompareAndSwap(_ context.Context, in *pluginv1.KVCompareAndSwapRequest) (*pluginv1.KVCompareAndSwapResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kvCalls["KVCompareAndSwap"]++
	if err := protocol.CheckKVCompareAndSwap(in.GetNamespace(), in.GetKey(), in.GetExpectFound(), len(in.GetExpect()),
		in.GetDelete(), len(in.GetValue()), in.GetTtlSeconds()); err != nil {
		return nil, err
	}
	key, now := kvKey(in.GetNamespace(), in.GetKey()), time.Now()
	cur, found := f.kv[key]
	if found && !cur.expires.IsZero() && now.After(cur.expires) {
		delete(f.kv, key)
		found = false
	}
	if found != in.GetExpectFound() || (found && !bytes.Equal(cur.value, in.GetExpect())) {
		out := &pluginv1.KVCompareAndSwapResponse{Found: found}
		if found {
			out.Current = append([]byte(nil), cur.value...)
		}
		return out, nil
	}
	if in.GetDelete() {
		delete(f.kv, key)
		return &pluginv1.KVCompareAndSwapResponse{Swapped: true}, nil
	}
	it := kvItem{value: append([]byte(nil), in.GetValue()...)}
	if in.GetTtlSeconds() > 0 {
		it.expires = now.Add(time.Duration(in.GetTtlSeconds()) * time.Second)
	}
	f.kv[key] = it
	return &pluginv1.KVCompareAndSwapResponse{Swapped: true, Found: true, Current: append([]byte(nil), it.value...)}, nil
}
