package grpcruntime

import (
	"bytes"
	"context"
	"errors"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Host calls are authorized against the instance's in-memory grant snapshot
// (settings.grants) and never read PostgreSQL (CONTRACTS §5.7 "授权快照与撤权
// fence"). A grant write refreshes the snapshot of the writing node at once
// (Runtime.RefreshPlugin) and tells the other nodes on plugin:events; the
// reconcile loop re-reads it every few seconds when that message is lost. The
// snapshot decides new calls; a fence takes back the calls already running
// under a grant that a refresh revokes or changes.

// errGrantFenced is the cause a Host call is cancelled with when the grant
// it was authorized by is revoked or changed while it runs.
var errGrantFenced = errors.New("plugin grant revoked or changed")

// grantFence is a context cancelled when one grant of a snapshot is revoked
// or its scope changes.
type grantFence struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func newGrantFence() grantFence {
	ctx, cancel := context.WithCancel(context.Background())
	return grantFence{ctx: ctx, cancel: cancel}
}

// carryFences gives next a fence per grant: prev's for a grant it holds
// unchanged, a new one otherwise; then cancels prev's fences that next did
// not keep, i.e. those of the grants next revokes or changes. prev may be
// nil (the first snapshot of an instance). next is not published yet.
func carryFences(prev, next *settings) {
	next.fences = make(map[string]grantFence, len(next.grants))
	for p, scope := range next.grants {
		if f, ok := prev.fence(p); ok && bytes.Equal(prev.grants[p], scope) {
			next.fences[p] = f
		} else {
			next.fences[p] = newGrantFence()
		}
	}
	if prev == nil {
		return
	}
	for p, f := range prev.fences {
		if kept, ok := next.fences[p]; !ok || kept.ctx != f.ctx {
			f.cancel()
		}
	}
}

// fence is the fence of permission in st (false: none, e.g. a snapshot
// built without carryFences).
func (st *settings) fence(permission string) (grantFence, bool) {
	if st == nil {
		return grantFence{}, false
	}
	f, ok := st.fences[permission]
	return f, ok && f.ctx != nil
}

// fencedCall is the state of one Host call: the grant fences it was
// authorized by (armGrant) cancel it.
type fencedCall struct {
	cancel context.CancelCauseFunc
	mu     sync.Mutex
	stops  []func() bool
}

type fencedCallKey struct{}

// fenceUnary is the HostService interceptor: it makes each call cancellable
// by the grants it is authorized by and answers PermissionDenied when one of
// them was revoked or changed before the call finished.
func fenceUnary(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	c := &fencedCall{cancel: cancel}
	resp, err := handler(context.WithValue(ctx, fencedCallKey{}, c), req)
	c.end()
	if err != nil && errors.Is(context.Cause(ctx), errGrantFenced) {
		return nil, status.Error(codes.PermissionDenied, errGrantFenced.Error())
	}
	return resp, err
}

// end detaches the call from its fences and releases its context.
func (c *fencedCall) end() {
	c.mu.Lock()
	for _, stop := range c.stops {
		stop()
	}
	c.stops = nil
	c.mu.Unlock()
	c.cancel(nil)
}

// armGrant ties the Host call of ctx to fence f: when f fires the call is
// cancelled. A call outside fenceUnary (a core-side call such as
// OnObservations) is only checked against the snapshot.
func armGrant(ctx context.Context, f grantFence) {
	c, _ := ctx.Value(fencedCallKey{}).(*fencedCall)
	if c == nil || f.ctx == nil {
		return
	}
	stop := context.AfterFunc(f.ctx, func() { c.cancel(errGrantFenced) })
	c.mu.Lock()
	c.stops = append(c.stops, stop)
	c.mu.Unlock()
}
