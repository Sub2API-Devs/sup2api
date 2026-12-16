package pluginsdk

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// KV compare-and-swap (grant "kv", CONTRACTS §166).
//
// One atomic conditional write of one key, run by the host in one step that
// no other KV call interleaves, on every node:
//
//	// Take a slot only if nobody holds it (SETNX), for 10 minutes.
//	r, err := pluginsdk.KVCompareAndSwap(ctx, host.KV(), "slots", "acct:7:0",
//		pluginsdk.KVCASRequest{Value: owner, TTL: 10 * time.Minute})
//	// Release it only if it is still ours.
//	r, err = pluginsdk.KVCompareAndSwap(ctx, host.KV(), "slots", "acct:7:0",
//		pluginsdk.KVCASRequest{ExpectFound: true, Expect: owner, Delete: true})
//
// Rules:
//   - ExpectFound false: the condition holds when the key does not exist.
//     ExpectFound true: when it exists and its value equals Expect byte for
//     byte.
//   - When it holds, Delete deletes the key (Value and TTL are ignored);
//     otherwise Value is written with TTL (0: no expiry, which clears an
//     earlier one, like KV.Set).
//   - TTL is sent in whole seconds rounded up, so a TTL under one second
//     still expires; a negative TTL is refused.
//   - Namespace, key, value and TTL follow KV.Set; Expect is at most 64 KiB.
//     A call that breaks a rule fails with codes.InvalidArgument before
//     anything is sent.
//   - The result is the key after the call. When Swapped is false, Found
//     and Current are the value that made the condition fail, so a retry
//     loop does not read it again.

// ErrKVCASUnsupported is returned by KVCompareAndSwap when the KV cannot
// compare and swap: the core has no HostService.KVCompareAndSwap (it
// answers UNIMPLEMENTED), or the KV does not implement KVCAS. There is no
// fallback that would not be atomic.
var ErrKVCASUnsupported = errors.New("pluginsdk: KV compare-and-swap is not supported by this host")

// KVCASRequest is the condition and the change of one compare-and-swap.
type KVCASRequest struct {
	// ExpectFound false: write only when the key does not exist. True:
	// only when it exists and its value equals Expect.
	ExpectFound bool
	Expect      []byte
	// Value is written when the condition holds and Delete is false.
	Value []byte
	// Delete deletes the key when the condition holds.
	Delete bool
	// TTL of the write, rounded up to whole seconds; 0 means no expiry.
	TTL time.Duration
}

// KVCASResult is the outcome of one compare-and-swap: whether it swapped
// and the key after the call.
type KVCASResult struct {
	Swapped bool
	Found   bool
	Current []byte
}

// KVCAS is the compare-and-swap side of a KV store. The KV of Host.KV
// implements it; call it through KVCompareAndSwap.
type KVCAS interface {
	CompareAndSwap(ctx context.Context, namespace, key string, req KVCASRequest) (KVCASResult, error)
}

// KVCompareAndSwap runs req on key of namespace atomically. A kv that does
// not implement KVCAS, or the KV of a core without the call, fails with
// ErrKVCASUnsupported.
func KVCompareAndSwap(ctx context.Context, kv KV, namespace, key string, req KVCASRequest) (KVCASResult, error) {
	if kv == nil {
		return KVCASResult{}, ErrHostNotReady
	}
	c, ok := kv.(KVCAS)
	if !ok {
		return KVCASResult{}, ErrKVCASUnsupported
	}
	return c.CompareAndSwap(ctx, namespace, key, req)
}

func (k hostKV) CompareAndSwap(ctx context.Context, ns, key string, req KVCASRequest) (KVCASResult, error) {
	ttl := kvCASTTLSeconds(req.TTL)
	if err := protocol.CheckKVCompareAndSwap(ns, key, req.ExpectFound, len(req.Expect), req.Delete, len(req.Value), ttl); err != nil {
		return KVCASResult{}, err
	}
	in := &pluginv1.KVCompareAndSwapRequest{Namespace: ns, Key: key, ExpectFound: req.ExpectFound, Delete: req.Delete}
	if req.ExpectFound {
		in.Expect = req.Expect
	}
	if !req.Delete {
		in.Value, in.TtlSeconds = req.Value, ttl
	}
	r, err := k.c.KVCompareAndSwap(ctx, in)
	if status.Code(err) == codes.Unimplemented {
		return KVCASResult{}, ErrKVCASUnsupported // a core without the call
	}
	if err != nil {
		return KVCASResult{}, err
	}
	return KVCASResult{Swapped: r.GetSwapped(), Found: r.GetFound(), Current: r.GetCurrent()}, nil
}

// kvCASTTLSeconds is the ttl_seconds of a compare-and-swap: whole seconds
// rounded up, at most protocol.KVMaxTTLSeconds (the largest time.Duration
// rounds up past it by under a second), and -1 for a negative ttl, which
// the rules refuse.
func kvCASTTLSeconds(ttl time.Duration) int64 {
	if ttl < 0 {
		return -1
	}
	s := int64(ttl / time.Second)
	if ttl%time.Second != 0 {
		s++
	}
	return min(s, protocol.KVMaxTTLSeconds)
}
