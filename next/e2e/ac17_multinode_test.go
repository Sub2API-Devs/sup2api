package e2e

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// AC 17: when a node dies it disappears from the node list within 15
// seconds, its concurrency slots are cleaned up and the other node keeps
// serving.
func TestAC17_NodeLoss(t *testing.T) {
	e := Setup(t)
	e.RequireDocker()
	admin := e.Admin()
	tn := e.NewTenant(admin, TenantOpts{Accounts: 1})
	acct := tn.Accounts[0]
	m := e.Mock()

	Eventually(t, 30*time.Second, time.Second, "both nodes alive", func() bool {
		ids := e.AliveNodeIDs(admin)
		return slices.Contains(ids, "node-1") && slices.Contains(ids, "node-2")
	})
	for _, n := range e.ClusterNodes(admin) {
		if n.Get("boot_id").String() == "" || n.Get("node_id").String() == "" {
			t.Fatalf("node entry lacks ids: %s", n.Raw)
		}
	}

	// Occupy account slots on node-2 with slow streams (upstream delays 60s).
	m.SetRule(t, MockRule{APIKey: acct.Key, DelayMS: 60_000})
	defer m.ClearRule(t, acct.Key)
	for i := 0; i < 2; i++ {
		go func() {
			_, _ = GatewayTry(e.NodeURLs[1], "/v1/messages", tn.APIKey, MessagesBody(tn.Model, "hold a slot", true), nil)
		}()
	}
	Eventually(t, 10*time.Second, 250*time.Millisecond, "slots held", func() bool {
		a := admin.OK(t, http.MethodGet, fmt.Sprintf("/accounts/%d", acct.ID), nil)
		return a.Get("in_use").Int() >= 2
	})
	slotKey := fmt.Sprintf("slot:account:%d", acct.ID)
	if members := e.Redis("ZRANGE", slotKey, "0", "-1"); !strings.Contains(members, ":") {
		t.Fatalf("slot members in Redis: %q", members)
	}

	// Crash node-2 (SIGKILL: no graceful slot release). The clock starts once
	// docker kill returned (it runs over ssh and may take seconds); the last
	// heartbeat is before that, so the node must vanish within the 15 s TTL.
	e.KillNode(2)
	killed := time.Now()
	defer e.StartNode(2)
	Eventually(t, 20*time.Second, 500*time.Millisecond, "node-2 leaves the node list", func() bool {
		return !slices.Contains(e.AliveNodeIDs(admin), "node-2")
	})
	if d := time.Since(killed); d > 16*time.Second {
		t.Fatalf("node-2 disappeared after %s, want <= 15s", d)
	}

	// Its slots are released (by the survivor's cleanup of dead boot ids).
	m.ClearRule(t, acct.Key)
	Eventually(t, 30*time.Second, time.Second, "slots of the dead node cleaned", func() bool {
		a := admin.OK(t, http.MethodGet, fmt.Sprintf("/accounts/%d", acct.ID), nil)
		return a.Get("in_use").Int() == 0 && e.Redis("ZCARD", slotKey) == "0"
	})

	// The load balancer keeps serving through node-1 only.
	for i := 0; i < 6; i++ {
		g := e.MustMessages(tn.APIKey, MessagesBody(tn.Model, fmt.Sprintf("survivor %d", i), i%2 == 0), nil)
		if g.ServedBy != "" && !strings.HasPrefix(g.ServedBy, "node-1") {
			t.Fatalf("request served by %s while node-2 is down", g.ServedBy)
		}
	}

	// Recovery: node-2 rejoins with a new boot id.
	e.StartNode(2)
	Eventually(t, 30*time.Second, time.Second, "node-2 rejoins", func() bool {
		return slices.Contains(e.AliveNodeIDs(admin), "node-2")
	})
}

// AC 17b: a cluster of mixed platforms (node-2 reports the other platform,
// SUB2API_TEST_NODE_PLATFORM; CONTRACTS §146). Each node reports its
// platform. A store version without a package for node-2's platform is
// refused before anything is downloaded (409 platform_unavailable naming
// node-2) and the store lists it unsupported; once the version has a
// package for both platforms it installs, and each node holds and loads its
// own platform's package. A manual upload must carry every live node's
// platform: a single-platform package is refused, a package of both
// platforms (as every package was before) installs.
func TestAC17_MixedPlatformInstall(t *testing.T) {
	e := Setup(t)
	e.RequireDocker()
	admin := e.Admin()
	own, other := e.MixedPlatforms(admin)

	dp := e.NewDerivedPlugin(admin, "platpkg")
	ch := e.NewPlatformChannel(admin, dp)
	pub := dp.Signer.Publisher

	// 1.0.0 is released for node-1's platform only.
	ch.AddVersion("1.0.0", e.PlatformBuilds(dp, "1.0.0", own, other, own))
	p := e.ChannelPlugin(admin, ch.ID, dp.Key)
	if p.Get("supported").Bool() || p.Get("latest_version").String() != "" || !strings.Contains(p.Get("unsupported_reasons").Raw, "node-2") {
		t.Fatalf("listing of a version without %s: %s", other, p.Raw)
	}
	if v := p.Get("versions.0"); v.Get("supported").Bool() || !v.Get("compatible").Bool() {
		t.Fatalf("version without %s: %s", other, v.Raw)
	}
	AssertPlatformRefused(t, e.InstallFromChannel(admin, ch.ID, pub, dp.Key, "1.0.0"), other)
	if _, ok := e.Plugin(admin, dp.ID); ok {
		t.Fatalf("%s recorded after a refused install", dp.ID)
	}

	// 1.0.1 has a package for each platform: it installs and each node
	// loads the one of its platform.
	pkgs := e.PlatformBuilds(dp, "1.0.1", own, other, own, other)
	ch.AddVersion("1.0.1", pkgs)
	if p := e.ChannelPlugin(admin, ch.ID, dp.Key); !p.Get("supported").Bool() || p.Get("latest_version").String() != "1.0.1" {
		t.Fatalf("listing with both platforms: %s", p.Raw)
	}
	r := e.InstallFromChannel(admin, ch.ID, pub, dp.Key, "1.0.1")
	if r.Status != http.StatusOK {
		t.Fatalf("install 1.0.1: %s", r)
	}
	t.Cleanup(func() {
		if _, ok := e.Plugin(admin, dp.ID); ok {
			e.Uninstall(admin, dp.ID, true)
		}
	})
	rev := reviewOf(e, r.Data())
	if rev.Get("consent_status").String() == "awaiting_consent" {
		e.Consent(admin, rev, nil)
	}
	e.Enable(admin, dp.ID)
	e.WaitPlugin(admin, dp.ID, "enabled", "1.0.1")
	for n, plat := range map[int]string{1: own, 2: other} {
		want := sha256hex(pkgs[plat])
		if got := e.NodePackages(n, dp.ID); len(got) != 1 || got[0] != want {
			t.Fatalf("node-%d holds %v, want the %s package %s", n, got, plat, want)
		}
	}
	// Both nodes serve the plugin's route.
	e.OnEachNode(admin, func(n int, c *Client) {
		if r := c.API(t, http.MethodGet, "/p/"+dp.ID+"/rules", nil); r.Status != http.StatusOK {
			t.Fatalf("node-%d plugin route: %s", n, r)
		}
	})

	// Manual uploads: one package for every node.
	up := e.NewDerivedPlugin(admin, "platup")
	single := e.PlatformBuilds(up, "1.0.0", own, other, own)[own]
	if r := e.UploadPlugin(admin, "platup-single.s2plugin", single); r.Status != http.StatusConflict || r.ErrCode() != "platform_unavailable" {
		t.Fatalf("upload without %s: %s", other, r)
	}
	e.InstallVersion(admin, up.Package(e, func(m map[string]any) { m["version"] = "1.0.1" }), nil)
	e.WaitPlugin(admin, up.ID, "enabled", "1.0.1")
}
