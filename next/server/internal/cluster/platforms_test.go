package cluster

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Nodes report their platform in the heartbeat (default the runtime's), and
// core.ClusterPlatforms counts only the nodes whose heartbeat has not
// expired; a core too old to report a platform is listed without one.
func TestClusterPlatformsLiveNodesOnly(t *testing.T) {
	ctx := context.Background()
	mr, rdb := newRedis(t)
	c := newClock()
	a := newReg(rdb, c, "node-a", "boot-a")
	b := NewRegistry(rdb, nil, RegistryOptions{NodeID: "node-b", BootID: "boot-b", Now: c.Now, OS: "linux", Arch: "arm64"})
	for _, r := range []*Registry{a, b} {
		if err := r.ReportPlugin(ctx, "guard", `{"state":"active"}`); err != nil {
			t.Fatal(err)
		}
		if err := r.Heartbeat(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// An older core: the same heartbeat without os and arch.
	if err := rdb.ZAdd(ctx, keyNodeLive, redis.Z{Score: float64(c.Now().UnixMilli()), Member: "boot-old"}).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, keyNodeInfoPrefix+"boot-old", "node_id", "node-old").Err(); err != nil {
		t.Fatal(err)
	}
	got, err := core.ClusterPlatforms(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"node-a": runtime.GOOS + "-" + runtime.GOARCH, "node-b": "linux-arm64", "node-old": ""}
	if len(got) != len(want) {
		t.Fatalf("platforms %+v", got)
	}
	for _, n := range got {
		if p, ok := want[n.NodeID]; !ok || p != n.Platform {
			t.Fatalf("platforms %+v", got)
		}
	}
	// b and the old core stop; once their heartbeats expire only a counts.
	c.Add(16 * time.Second)
	mr.FastForward(16 * time.Second)
	if err := a.Heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err = core.ClusterPlatforms(ctx, a); err != nil || len(got) != 1 || got[0].NodeID != "node-a" {
		t.Fatalf("after expiry %+v %v", got, err)
	}
	// Redis unreachable: an error, never an empty cluster.
	mr.Close()
	if _, err := core.ClusterPlatforms(ctx, a); err == nil {
		t.Fatal("no error without redis")
	}
}
