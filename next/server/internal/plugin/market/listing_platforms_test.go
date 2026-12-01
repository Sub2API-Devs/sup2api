package market

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// failingNodes cannot read the live nodes (Redis down).
type failingNodes struct{ core.NodeRegistry }

func (failingNodes) LiveNodes(context.Context) ([]core.NodeStatus, error) {
	return nil, errors.New("redis down")
}

func art(name string) pkg.Artifact {
	return pkg.Artifact{URL: "pkgs/" + name + ".s2plugin", SHA256: strings.Repeat("a", 64), Size: 1}
}

// platformIndex: tool 3.0.0 has an amd64 package only, 2.0.0 both, 1.0.0
// one package for every node (no artifacts), 4.0.0 needs a newer host;
// armonly has an arm64 package only; badurl lists its arm64 package under a
// URL an install refuses (not https).
func platformIndex() *Index {
	both := pkg.Artifacts{"linux-amd64": art("a"), "linux-arm64": art("b")}
	return &Index{Version: indexFormat, Publishers: []IndexPublisher{
		{ID: "acme", Trust: pkg.TrustVerified, Status: pkg.PublisherActive},
	}, Plugins: []IndexPlugin{
		{Key: "tool", Publisher: "acme", Versions: []IndexVersion{
			{Version: "1.0.0", URL: "pkgs/tool.s2plugin", SHA256: strings.Repeat("a", 64), Size: 1, HostCompat: ">=0.1.0"},
			{Version: "2.0.0", HostCompat: ">=0.1.0", Artifacts: both},
			{Version: "3.0.0", HostCompat: ">=0.1.0", Artifacts: pkg.Artifacts{"linux-amd64": art("c")}},
			{Version: "4.0.0", HostCompat: ">=0.2.0", Artifacts: both},
		}},
		{Key: "armonly", Publisher: "acme", Versions: []IndexVersion{
			{Version: "1.0.0", HostCompat: ">=0.1.0", Artifacts: pkg.Artifacts{"linux-arm64": art("d")}},
		}},
		{Key: "badurl", Publisher: "acme", Versions: []IndexVersion{
			{Version: "1.0.0", HostCompat: ">=0.1.0", Artifacts: pkg.Artifacts{"linux-amd64": art("e"),
				"linux-arm64": {URL: "http://elsewhere/x.s2plugin", SHA256: strings.Repeat("a", 64), Size: 1}}},
		}},
	}}
}

// listStateFor is the listing state of a market (https only) whose index
// is at https://m/index.json, with nodes live.
func listStateFor(t *testing.T, nodes core.NodeRegistry, installed map[string][2]string) *listState {
	t.Helper()
	s := New(nil, fakeInstaller{}, nil, Options{BaseURL: "https://m/"})
	base, _ := url.Parse("https://m/index.json")
	return &listState{hostVersion: "0.1.0", installed: installed, base: base, artifacts: s.artifacts,
		platforms: pkg.ReadClusterPlatforms(context.Background(), nodes, "linux-amd64")}
}

func issueCodes(issues []pkg.PlatformIssue) string {
	var out []string
	for _, is := range issues {
		out = append(out, is.Code+":"+is.NodeID+":"+is.Platform)
	}
	return strings.Join(out, ",")
}

// Each version is supported when every live node's platform has a package
// (no artifacts: supported); the latest version an update goes to is the
// newest compatible and supported one; the plugin's reasons are those of
// its newest compatible version; a plugin no version of which is supported
// is listed, unsupported.
func TestListingPlatformSupport(t *testing.T) {
	idx := platformIndex()
	nodes := platformNodes{platforms: []string{"linux-amd64", "linux-arm64"}}
	st := listStateFor(t, nodes, map[string][2]string{"_acme__tool": {"2.0.0", "enabled"}})

	tool := st.plugin(&Source{ID: 1}, idx, idx.Plugins[0])
	want := map[string]string{"4.0.0": "", "3.0.0": "platform_unsupported::linux-arm64,node_platform_missing:n2:linux-arm64", "2.0.0": "", "1.0.0": ""}
	for _, v := range tool.Versions {
		if got := issueCodes(v.UnsupportedReasons); got != want[v.Version] || v.Supported != (got == "") {
			t.Errorf("tool %s: supported=%v reasons %s", v.Version, v.Supported, got)
		}
	}
	if !tool.Supported || tool.LatestVersion != "2.0.0" || tool.UpdateAvailable ||
		issueCodes(tool.UnsupportedReasons) != want["3.0.0"] || tool.UnsupportedVersion != "3.0.0" {
		t.Fatalf("tool: supported=%v latest=%s update=%v reasons %s of %q", tool.Supported, tool.LatestVersion, tool.UpdateAvailable, issueCodes(tool.UnsupportedReasons), tool.UnsupportedVersion)
	}
	// The updater skips the unsupported 3.0.0: from 1.0.0 it offers 2.0.0.
	st.installed["_acme__tool"] = [2]string{"1.0.0", "enabled"}
	if tool = st.plugin(&Source{ID: 1}, idx, idx.Plugins[0]); !tool.UpdateAvailable || tool.LatestVersion != "2.0.0" {
		t.Fatalf("update from 1.0.0: %+v", tool)
	}

	for _, p := range idx.Plugins[1:] {
		m := st.plugin(&Source{ID: 1}, idx, p)
		if m.Supported || m.LatestVersion != "" || len(m.UnsupportedReasons) == 0 || m.UnsupportedVersion != "1.0.0" || m.Versions[0].Supported {
			t.Errorf("%s: supported=%v latest=%q reasons %s of %q", p.Key, m.Supported, m.LatestVersion, issueCodes(m.UnsupportedReasons), m.UnsupportedVersion)
		}
	}

	// A node that does not report its platform, and live nodes that cannot
	// be read: every version with artifacts is unsupported.
	for _, c := range []struct {
		nodes core.NodeRegistry
		code  string
	}{
		{platformNodes{platforms: []string{"linux-amd64", ""}}, "node_platform_unknown:n2:"},
		{failingNodes{}, "cluster_unknown::"},
	} {
		code := c.code
		m := listStateFor(t, c.nodes, nil).plugin(&Source{ID: 1}, idx, idx.Plugins[0])
		if m.Supported != true || m.LatestVersion != "1.0.0" || issueCodes(m.UnsupportedReasons) != code || m.UnsupportedVersion != "3.0.0" {
			t.Errorf("%s: supported=%v latest=%s reasons %s of %q", code, m.Supported, m.LatestVersion, issueCodes(m.UnsupportedReasons), m.UnsupportedVersion)
		}
	}

	// amd64 nodes only: the newest compatible version is supported, no
	// reasons and no version of them.
	amd := listStateFor(t, platformNodes{platforms: []string{"linux-amd64"}}, nil).plugin(&Source{ID: 1}, idx, idx.Plugins[0])
	if amd.LatestVersion != "3.0.0" || len(amd.UnsupportedReasons) != 0 || amd.UnsupportedVersion != "" {
		t.Errorf("amd64 only: latest=%s reasons %s of %q", amd.LatestVersion, issueCodes(amd.UnsupportedReasons), amd.UnsupportedVersion)
	}
}

// The index is fetched again with If-None-Match: a 304 keeps the cached
// copy, for a refresh, an expired cache and an install's fresh read alike;
// a new ETag brings the new index. A plugin no version of which is
// supported stays in the listing.
func TestIndexConditionalFetch(t *testing.T) {
	ctx := context.Background()
	idx := platformIndex()
	raw, _ := json.Marshal(idx)
	etag, full, notModified := `"v1"`, 0, 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/m/index-main/index.json" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			notModified++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		full++
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	s := New(testutil.DB(t), fakeInstaller{}, srv.Client(), Options{BaseURL: srv.URL + "/m/",
		Nodes: platformNodes{platforms: []string{"linux-amd64", "linux-arm64"}}})
	src := seedChannels(t, s)
	now := time.Now()
	s.now = func() time.Time { return now }

	list := func(refresh bool) []MarketPlugin {
		t.Helper()
		l, err := s.ListPlugins(ctx, src, refresh)
		if err != nil || len(l.Plugins) != 3 {
			t.Fatalf("list: %+v %v", l, err)
		}
		return l.Plugins
	}
	if ps := list(false); ps[1].Key != "armonly" || ps[1].Supported {
		t.Fatalf("armonly: %+v", ps[1])
	}
	list(true)
	now = now.Add(cacheTTL)
	list(false)
	if _, err := s.findEntry(ctx, src, "acme", "tool", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if full != 1 || notModified != 3 {
		t.Fatalf("full %d, not modified %d", full, notModified)
	}

	idx.Plugins = idx.Plugins[:1]
	raw, _ = json.Marshal(idx)
	etag = `"v2"`
	if l, err := s.ListPlugins(ctx, src, true); err != nil || len(l.Plugins) != 1 || full != 2 {
		t.Fatalf("changed index: %+v %v (full %d)", l, err, full)
	}
}
