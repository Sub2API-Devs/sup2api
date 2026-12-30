package engine

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

type localLockItem struct {
	token   string
	expires time.Time
}

// LocalLockTable is a pure in-process mutex/lease table backing LocalHost.Locks().
type LocalLockTable struct {
	clock func() time.Time
	mu    sync.Mutex
	locks map[string]localLockItem
}

// NewLocalLockTable constructs an empty LocalLockTable.
func NewLocalLockTable(clock func() time.Time) *LocalLockTable {
	if clock == nil {
		clock = time.Now
	}
	return &LocalLockTable{clock: clock, locks: make(map[string]localLockItem)}
}

// Acquire takes name with token for ttl if not currently held.
func (t *LocalLockTable) Acquire(name, token string, ttl time.Duration) (acquired bool, validMs int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clock()
	if cur, ok := t.locks[name]; ok && now.Before(cur.expires) {
		if cur.token == token {
			delete(t.locks, name)
		}
		return false, 0
	}
	t.locks[name] = localLockItem{token: token, expires: now.Add(ttl)}
	return true, ttl.Milliseconds()
}

// Renew extends name's lease if still held by token.
func (t *LocalLockTable) Renew(name, token string, ttl time.Duration) (held bool, validMs int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clock()
	cur, ok := t.locks[name]
	if !ok || !now.Before(cur.expires) || cur.token != token {
		return false, 0
	}
	cur.expires = now.Add(ttl)
	t.locks[name] = cur
	return true, ttl.Milliseconds()
}

// Release releases name if currently held by token.
func (t *LocalLockTable) Release(name, token string) {
	t.mu.Lock()
	if cur, ok := t.locks[name]; ok && cur.token == token {
		delete(t.locks, name)
	}
	t.mu.Unlock()
}

// Held reports whether name is currently held by any live lease.
func (t *LocalLockTable) Held(name string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	cur, ok := t.locks[name]
	return ok && t.clock().Before(cur.expires)
}

// SweepExpired prunes expired entries from the local lock table.
func (t *LocalLockTable) SweepExpired(now time.Time) {
	if now.IsZero() {
		now = t.clock()
	}
	t.mu.Lock()
	for name, item := range t.locks {
		if !now.Before(item.expires) {
			delete(t.locks, name)
		}
	}
	t.mu.Unlock()
}

type distHeldEntry struct {
	token string
	owner string
}

type directLockAdapter struct {
	ownerPrefix string
	table       *LocalLockTable
	locker      DistributedLocker
	distMu      sync.Mutex
	distHeld    map[string]distHeldEntry
}

func (a *directLockAdapter) unaryInterceptor(
	ctx context.Context,
	method string,
	req, reply any,
	_ *grpc.ClientConn,
	_ grpc.UnaryInvoker,
	_ ...grpc.CallOption,
) error {
	switch method {
	case "/sub2api.plugin.v1.HostService/LockAcquire":
		return a.handleAcquire(ctx, req.(*pluginv1.LockAcquireRequest), reply.(*pluginv1.LockAcquireResponse))
	case "/sub2api.plugin.v1.HostService/LockRenew":
		return a.handleRenew(ctx, req.(*pluginv1.LockRenewRequest), reply.(*pluginv1.LockRenewResponse))
	case "/sub2api.plugin.v1.HostService/LockRelease":
		return a.handleRelease(ctx, req.(*pluginv1.LockReleaseRequest))
	default:
		return status.Errorf(codes.Unimplemented, "direct lock client does not support %s", method)
	}
}

func (a *directLockAdapter) handleAcquire(ctx context.Context, in *pluginv1.LockAcquireRequest, out *pluginv1.LockAcquireResponse) error {
	if !protocol.ValidLockName(in.GetName()) {
		return status.Errorf(codes.InvalidArgument, "invalid lock name %q", in.GetName())
	}
	ttl, ok := protocol.LockTTLFromMs(in.GetTtlMs())
	if !ok {
		return status.Errorf(codes.InvalidArgument, "invalid lock ttl_ms %d", in.GetTtlMs())
	}
	if !protocol.ValidLockToken(in.GetToken()) {
		return status.Error(codes.InvalidArgument, "invalid lock token")
	}
	name, tok := in.GetName(), in.GetToken()
	acq, validMs := a.table.Acquire(name, tok, ttl)
	if !acq || a.locker == nil {
		out.Acquired, out.ValidMs = acq, validMs
		return nil
	}
	owner := a.ownerPrefix + tok
	distOK, err := a.locker.AcquireLock(ctx, name, owner, ttl)
	if err != nil {
		a.table.Release(name, tok)
		return status.Errorf(codes.Unavailable, "distributed lock acquire: %v", err)
	}
	if !distOK {
		a.table.Release(name, tok)
		out.Acquired, out.ValidMs = false, 0
		return nil
	}
	a.distMu.Lock()
	a.distHeld[name] = distHeldEntry{token: tok, owner: owner}
	a.distMu.Unlock()
	out.Acquired, out.ValidMs = true, validMs
	return nil
}

func (a *directLockAdapter) handleRenew(ctx context.Context, in *pluginv1.LockRenewRequest, out *pluginv1.LockRenewResponse) error {
	if !protocol.ValidLockName(in.GetName()) || !protocol.ValidLockToken(in.GetToken()) {
		return status.Error(codes.InvalidArgument, "invalid lock renew arguments")
	}
	ttl, ok := protocol.LockTTLFromMs(in.GetTtlMs())
	if !ok {
		return status.Errorf(codes.InvalidArgument, "invalid lock ttl_ms %d", in.GetTtlMs())
	}
	name, tok := in.GetName(), in.GetToken()
	held, validMs := a.table.Renew(name, tok, ttl)
	if !held || a.locker == nil {
		out.Held, out.ValidMs = held, validMs
		return nil
	}
	a.distMu.Lock()
	cur, hasDist := a.distHeld[name]
	a.distMu.Unlock()
	if !hasDist || cur.token != tok {
		a.table.Release(name, tok)
		out.Held, out.ValidMs = false, 0
		return nil
	}
	distOK, err := a.locker.RenewLock(ctx, name, cur.owner, ttl)
	if err != nil {
		return status.Errorf(codes.Unavailable, "distributed lock renew: %v", err)
	}
	if !distOK {
		a.distMu.Lock()
		if latest := a.distHeld[name]; latest.token == tok {
			delete(a.distHeld, name)
		}
		a.distMu.Unlock()
		a.table.Release(name, tok)
		out.Held, out.ValidMs = false, 0
		return nil
	}
	out.Held, out.ValidMs = true, validMs
	return nil
}

func (a *directLockAdapter) handleRelease(ctx context.Context, in *pluginv1.LockReleaseRequest) error {
	if !protocol.ValidLockName(in.GetName()) || !protocol.ValidLockToken(in.GetToken()) {
		return status.Error(codes.InvalidArgument, "invalid lock release arguments")
	}
	name, tok := in.GetName(), in.GetToken()
	a.table.Release(name, tok)
	if a.locker == nil {
		return nil
	}
	var owner string
	a.distMu.Lock()
	if cur, ok := a.distHeld[name]; ok && cur.token == tok {
		owner = cur.owner
		delete(a.distHeld, name)
	}
	a.distMu.Unlock()
	if owner != "" {
		_ = a.locker.ReleaseLock(ctx, name, owner)
	}
	return nil
}

type lockInitCapture struct{ captured pluginsdk.Host }

func (c *lockInitCapture) Init(_ context.Context, h pluginsdk.Host) error {
	c.captured = h
	return nil
}

type pluginSvcCapture struct{ svc pluginv1.PluginServiceServer }

func (r *pluginSvcCapture) RegisterService(desc *grpc.ServiceDesc, impl any) {
	if desc != nil && desc.ServiceName == "sub2api.plugin.v1.PluginService" {
		if ps, ok := impl.(pluginv1.PluginServiceServer); ok {
			r.svc = ps
		}
	}
}

// buildDirectSDKLocks constructs a genuine pluginsdk.Locks backed by an in-memory
// unary client interceptor with zero bufconn, zero grpc.NewServer, and zero listener goroutines.
func buildDirectSDKLocks(nodeID, bootID string, table *LocalLockTable, locker DistributedLocker) (pluginsdk.Locks, func(), error) {
	adapter := &directLockAdapter{
		ownerPrefix: nodeID + ":" + bootID + ":",
		table:       table,
		locker:      locker,
		distHeld:    make(map[string]distHeldEntry),
	}
	var hostConn *grpc.ClientConn
	dialHost := func(uint32) (*grpc.ClientConn, error) {
		conn, err := grpc.NewClient(
			"passthrough:///inproc",
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithUnaryInterceptor(adapter.unaryInterceptor),
		)
		hostConn = conn
		return conn, err
	}

	capPlugin := &lockInitCapture{}
	reg := &pluginSvcCapture{}
	err := pluginsdk.Register(reg, capPlugin, dialHost,
		pluginsdk.WithInfo("codex-hub", "0.1.0"),
		pluginsdk.WithStrictNetwork(pluginsdk.StrictNever),
	)
	if err != nil || reg.svc == nil {
		return nil, nil, cmp.Or(err, errors.New("register direct lock host failed"))
	}
	initResp, err := reg.svc.InitHost(context.Background(), &pluginv1.InitHostRequest{
		HostBrokerId:   1,
		HostApiVersion: protocol.HostAPIVersion,
		NodeId:         nodeID,
		BootId:         bootID,
		HostVersion:    "0.3.21",
	})
	if err != nil || !initResp.GetReady() || capPlugin.captured == nil {
		if hostConn != nil {
			_ = hostConn.Close()
		}
		return nil, nil, cmp.Or(err, errors.New("init direct lock host failed"))
	}
	cleanup := func() {
		if hostConn != nil {
			_ = hostConn.Close()
		}
	}
	return capPlugin.captured.Locks(), cleanup, nil
}
