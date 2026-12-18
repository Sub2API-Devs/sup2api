package rollout_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/secret"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/dbschema/dbschematest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/grpcruntime"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry/registrytest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/rollout"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// grantNode is one node running the test plugin (enabled) with a real
// runtime and controller reconciling every interval.
type grantNode struct {
	h   *harness
	grt *grpcruntime.Runtime
	reg *registry.Registry
}

func startGrantNode(t *testing.T, interval time.Duration, before ...func(*harness)) *grantNode {
	h := newHarness(t)
	for _, f := range before {
		f(h)
	}
	ctx := context.Background()
	h.bin = registrytest.TestPlugin(t)
	registrytest.Install(t, h.db, h.manifest("1.0.0"), h.pkg("1.0.0"), registrytest.DefaultGrants(), "installed")
	t.Cleanup(func() { _ = dbschematest.New(t, h.db, "").Drop(context.Background(), h.key, true) })
	cipher, _ := secret.New(make([]byte, 32))
	nd := &registrytest.Node{RDB: h.rdb, ID: "solo", Boot: "boot-solo"}
	nd.Heartbeat(ctx)
	grt, err := grpcruntime.New(grpcruntime.Options{DB: h.db, Redis: h.rdb, Cipher: cipher, Node: nd,
		Launcher: &registrytest.Launcher{}, DataDir: t.TempDir(), DrainTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	pkgs := registry.NewPackages(h.db, t.TempDir(), registry.WithSource(registrytest.Source()))
	t.Cleanup(pkgs.Close)
	reg := registry.New()
	ctl, err := rollout.New(rollout.Options{DB: h.db, Node: nd, Bus: registrytest.Bus{RDB: h.rdb}, Packages: pkgs,
		Registry: reg, Runtime: rollout.FromGRPC(grt),
		Schemas:           dbschematest.New(t, h.db, testutil.DSN(h.db)),
		ReconcileInterval: interval, LeaseTTL: 8 * time.Second, LeaseRenew: time.Second,
		CoordinatorTick: 100 * time.Millisecond, DrainTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctl.Start(ctx)
	t.Cleanup(func() { ctl.Stop(context.Background()) })
	if _, err := ctl.Enable(ctx, h.key, 0); err != nil {
		t.Fatal(err)
	}
	n := &grantNode{h: h, grt: grt, reg: reg}
	waitFor(t, "enabled and serving", func() bool { s, _, _ := h.plugin(); return s == "enabled" && n.execute(t) == "" })
	return n
}

// execute calls the plugin's Execute, which writes KV (the kv grant): ""
// when it succeeds, else the error code ("not_serving" before the account
// type is published).
func (n *grantNode) execute(t *testing.T) string {
	t.Helper()
	b, ok := n.reg.Current().AccountType(n.h.key, "apikey")
	if !ok {
		return "not_serving"
	}
	_, err := b.Client.Execute(context.Background(), &pluginv1.ExecuteRequest{}, core.ExecutionClient{})
	if err == nil {
		return ""
	}
	return core.AsError(err).Code
}

// setKV writes the plugin's kv grant to status the way another node's
// commit does: in the database only.
func (n *grantNode) setKV(t *testing.T, status string) {
	t.Helper()
	if _, err := n.h.db.SQL.ExecContext(context.Background(),
		`UPDATE plugin_permission_grants SET status = $2 WHERE plugin_key = $1 AND permission = 'kv'`, n.h.key, status); err != nil {
		t.Fatal(err)
	}
}

func (n *grantNode) broadcast(t *testing.T) {
	t.Helper()
	b, _ := json.Marshal(rollout.Message{Type: "config", PluginKey: n.h.key})
	if err := (registrytest.Bus{RDB: n.h.rdb}).Publish(context.Background(), core.ChannelPluginEvents, b); err != nil {
		t.Fatal(err)
	}
}

// The reconcile loop is out of the way (one hour): the writing node's own
// refresh takes a revocation at once, and another node's revocation (a
// database write and a plugin:events message) reaches this node through
// the message.
func TestGrantChangesReachHostCallsWithoutPolling(t *testing.T) {
	n := startGrantNode(t, time.Hour)

	n.setKV(t, "revoked")
	if got := n.execute(t); got != "" {
		t.Fatalf("before any refresh the snapshot still holds the grant: %q", got)
	}
	n.grt.RefreshPlugin(context.Background(), n.h.key) // the writing node, after its commit
	if got := n.execute(t); got != "permission_denied" {
		t.Fatalf("the next call on the writing node: %q", got)
	}

	n.setKV(t, "granted")
	n.broadcast(t)
	waitFor(t, "grant again after the broadcast", func() bool { return n.execute(t) == "" })

	n.setKV(t, "revoked")
	n.broadcast(t)
	waitFor(t, "revocation of another node after the broadcast", func() bool { return n.execute(t) == "permission_denied" })
}

// Without any message the reconcile pass converges within its interval.
func TestGrantRevocationConvergesWithoutBroadcast(t *testing.T) {
	n := startGrantNode(t, 300*time.Millisecond)
	n.setKV(t, "revoked")
	deadline := time.Now().Add(5 * time.Second)
	for n.execute(t) != "permission_denied" {
		if time.Now().After(deadline) {
			t.Fatal("the revocation did not converge without a broadcast")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// statementCounter counts the statements a database runs that name a
// table: callbacks registered before anything runs on it.
type statementCounter struct {
	grants atomic.Int64 // plugin_permission_grants or plugin_staged_grants
	passes atomic.Int64 // the reconcile pass's plugins statement
}

func countStatements(t *testing.T, h *harness) *statementCounter {
	c := &statementCounter{}
	count := func(tx *gorm.DB) {
		q := tx.Statement.SQL.String()
		if strings.Contains(q, "plugin_permission_grants") || strings.Contains(q, "plugin_staged_grants") {
			c.grants.Add(1)
		}
		if strings.Contains(q, "AS uninstalling") {
			c.passes.Add(1)
		}
	}
	cb := h.db.Gorm.Callback()
	for _, err := range []error{
		cb.Query().After("gorm:query").Register("test:count", count),
		cb.Row().After("gorm:row").Register("test:count", count),
		cb.Raw().After("gorm:raw").Register("test:count", count),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// The reconcile pass reads no grant while the plugin's authorization
// revision stays put, however many passes run. A revocation written to the
// database alone (no plugin:events message: one lost) moves the revision,
// and the next pass loads it: the plugin's Host calls are refused within
// one interval.
func TestReconcileReadsGrantsOnlyWhenTheRevisionMoves(t *testing.T) {
	const interval = 300 * time.Millisecond
	var c *statementCounter
	n := startGrantNode(t, interval, func(h *harness) { c = countStatements(t, h) })

	time.Sleep(2 * interval) // settle: the passes after enabling
	c.grants.Store(0)
	passes := c.passes.Load()
	time.Sleep(6 * interval)
	if got := c.passes.Load() - passes; got < 4 {
		t.Fatalf("%d reconcile passes ran, want at least 4", got)
	}
	if got := c.grants.Load(); got != 0 {
		t.Fatalf("passes with an unchanged revision read the grant tables %d times", got)
	}
	if got := n.execute(t); got != "" {
		t.Fatalf("before the revocation: %q", got)
	}

	n.setKV(t, "revoked")
	revoked := time.Now()
	waitFor(t, "the revocation without a message", func() bool { return n.execute(t) == "permission_denied" })
	if took := time.Since(revoked); took > 2*interval+time.Second {
		t.Fatalf("the revocation took %v, the interval is %v", took, interval)
	}
	if c.grants.Load() == 0 {
		t.Fatal("the revocation was loaded without reading the grants")
	}

	time.Sleep(2 * interval) // the pass that loaded it may still be running
	c.grants.Store(0)
	time.Sleep(4 * interval)
	if got := c.grants.Load(); got != 0 {
		t.Fatalf("passes after the revocation read the grant tables %d times", got)
	}
}
