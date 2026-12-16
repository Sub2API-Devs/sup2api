package pluginsdk

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// casStub records the KVCompareAndSwap requests it receives and answers
// with resp, or with err when set.
type casStub struct {
	pluginv1.HostServiceClient
	reqs []*pluginv1.KVCompareAndSwapRequest
	resp *pluginv1.KVCompareAndSwapResponse
	err  error
}

func (s *casStub) KVCompareAndSwap(_ context.Context, in *pluginv1.KVCompareAndSwapRequest, _ ...grpc.CallOption) (*pluginv1.KVCompareAndSwapResponse, error) {
	s.reqs = append(s.reqs, in)
	return s.resp, s.err
}

func casKV(s *casStub) KV {
	return newHost(HostInfo{HostAPIVersion: protocol.HostAPIVersion}, s, nil, false, 0).KV()
}

// The SDK does not look at the Host API version (§101.1): it calls the
// host, and a core without the call answers UNIMPLEMENTED, which becomes
// ErrKVCASUnsupported. Other errors are returned as they are.
func TestKVCompareAndSwapOnACoreWithoutTheCall(t *testing.T) {
	ctx := context.Background()
	old := &casStub{err: status.Error(codes.Unimplemented, "method KVCompareAndSwap not implemented")}
	if _, err := KVCompareAndSwap(ctx, casKV(old), "n", "k", KVCASRequest{Value: []byte("v")}); !errors.Is(err, ErrKVCASUnsupported) {
		t.Fatalf("UNIMPLEMENTED: %v, want ErrKVCASUnsupported", err)
	}
	if len(old.reqs) != 1 {
		t.Fatalf("the host was called %d times, want 1", len(old.reqs))
	}
	// An old HostInfo does not stop the call.
	s := &casStub{resp: &pluginv1.KVCompareAndSwapResponse{Swapped: true}}
	kv := newHost(HostInfo{HostAPIVersion: 9}, s, nil, false, 0).KV()
	if r, err := KVCompareAndSwap(ctx, kv, "n", "k", KVCASRequest{Value: []byte("v")}); err != nil || !r.Swapped || len(s.reqs) != 1 {
		t.Fatalf("Host API 9: %+v %v, %d calls", r, err, len(s.reqs))
	}
	unavailable := &casStub{err: status.Error(codes.Unavailable, "kv unavailable")}
	if _, err := KVCompareAndSwap(ctx, casKV(unavailable), "n", "k", KVCASRequest{}); status.Code(err) != codes.Unavailable || errors.Is(err, ErrKVCASUnsupported) {
		t.Fatalf("UNAVAILABLE: %v", err)
	}
	// A KV without KVCAS (a wrapper, a test double) is not served another way.
	if _, err := KVCompareAndSwap(ctx, &plainKV{KV: casKV(s)}, "n", "k", KVCASRequest{}); !errors.Is(err, ErrKVCASUnsupported) {
		t.Errorf("KV without KVCAS: %v", err)
	}
	if _, err := KVCompareAndSwap(ctx, nil, "n", "k", KVCASRequest{}); !errors.Is(err, ErrHostNotReady) {
		t.Errorf("nil KV: %v", err)
	}
}

func TestKVCompareAndSwapRequestAndResult(t *testing.T) {
	ctx := context.Background()
	s := &casStub{resp: &pluginv1.KVCompareAndSwapResponse{Found: true, Current: []byte("theirs")}}
	kv := casKV(s)
	r, err := KVCompareAndSwap(ctx, kv, "n", "k", KVCASRequest{ExpectFound: true, Expect: []byte("mine"), Value: []byte("next"), TTL: 1500 * time.Millisecond})
	if err != nil || r.Swapped || !r.Found || string(r.Current) != "theirs" {
		t.Fatalf("result = %+v %v", r, err)
	}
	want := &pluginv1.KVCompareAndSwapRequest{Namespace: "n", Key: "k", ExpectFound: true, Expect: []byte("mine"), Value: []byte("next"), TtlSeconds: 2}
	if !proto.Equal(s.reqs[0], want) {
		t.Fatalf("request = %v, want %v", s.reqs[0], want)
	}
	// Expect is sent only with ExpectFound; value and ttl only for a write.
	s.reqs = nil
	_, _ = KVCompareAndSwap(ctx, kv, "n", "k", KVCASRequest{Expect: []byte("ignored"), Value: []byte("v")})
	_, _ = KVCompareAndSwap(ctx, kv, "n", "k", KVCASRequest{ExpectFound: true, Expect: []byte("e"), Delete: true, Value: []byte("ignored"), TTL: -time.Second})
	for i, want := range []*pluginv1.KVCompareAndSwapRequest{
		{Namespace: "n", Key: "k", Value: []byte("v")},
		{Namespace: "n", Key: "k", ExpectFound: true, Expect: []byte("e"), Delete: true},
	} {
		if len(s.reqs) <= i || !proto.Equal(s.reqs[i], want) {
			t.Fatalf("request %d = %v, want %v", i, s.reqs, want)
		}
	}
	// A request that breaks a rule is refused before it is sent.
	s.reqs = nil
	for name, req := range map[string]KVCASRequest{
		"negative ttl":   {Value: []byte("v"), TTL: -time.Nanosecond},
		"value too big":  {Value: make([]byte, protocol.KVMaxValueBytes+1)},
		"expect too big": {ExpectFound: true, Expect: make([]byte, protocol.KVMaxValueBytes+1)},
	} {
		if _, err := KVCompareAndSwap(ctx, kv, "n", "k", req); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := KVCompareAndSwap(ctx, kv, "n", "", KVCASRequest{}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("empty key: %v", err)
	}
	if len(s.reqs) != 0 {
		t.Fatalf("refused requests were sent: %v", s.reqs)
	}
}

func TestKVCASTTLSecondsRoundsUp(t *testing.T) {
	for ttl, want := range map[time.Duration]int64{
		0: 0, time.Nanosecond: 1, time.Second: 1, time.Second + 1: 2, 1500 * time.Millisecond: 2, time.Hour: 3600,
		math.MaxInt64: protocol.KVMaxTTLSeconds, -time.Nanosecond: -1, -time.Hour: -1,
	} {
		if got := kvCASTTLSeconds(ttl); got != want {
			t.Errorf("kvCASTTLSeconds(%v) = %d, want %d", ttl, got, want)
		}
	}
}
