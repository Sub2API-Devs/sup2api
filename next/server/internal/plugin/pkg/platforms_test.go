package pkg_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg/pkgtest"
)

// liveNodes is a core.NodeRegistry whose LiveNodes answers nodes or err.
type liveNodes struct {
	core.NodeRegistry
	nodes []core.NodeStatus
	err   error
}

func (l liveNodes) LiveNodes(context.Context) ([]core.NodeStatus, error) { return l.nodes, l.err }

func issues(t *testing.T, err error) []pkg.PlatformIssue {
	t.Helper()
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Code != "platform_unavailable" {
		t.Fatalf("want 409 platform_unavailable, got %v", err)
	}
	is, _ := ce.Details["issues"].([]pkg.PlatformIssue)
	return is
}

func codes(is []pkg.PlatformIssue) string {
	var out []string
	for _, i := range is {
		out = append(out, i.Code+":"+i.NodeID+":"+i.Platform)
	}
	return strings.Join(out, ",")
}

// Every live node's platform must have a package; a node that does not
// report its platform (an older core) does not pass, nor does a cluster
// whose nodes cannot be read.
func TestCheckClusterPlatforms(t *testing.T) {
	ctx := context.Background()
	arts := pkg.Artifacts{"linux-amd64": {URL: "u", SHA256: strings.Repeat("a", 64), Size: 1}}
	amd := core.NodeStatus{NodeID: "n1", OS: "linux", Arch: "amd64"}
	arm := core.NodeStatus{NodeID: "n2", OS: "linux", Arch: "arm64"}
	arm2 := core.NodeStatus{NodeID: "n3", OS: "linux", Arch: "arm64"}
	old := core.NodeStatus{NodeID: "n4"}

	if err := pkg.CheckClusterPlatforms(ctx, liveNodes{nodes: []core.NodeStatus{amd}}, "linux-amd64", arts.Supports); err != nil {
		t.Fatalf("covered: %v", err)
	}
	got := codes(issues(t, pkg.CheckClusterPlatforms(ctx, liveNodes{nodes: []core.NodeStatus{amd, arm, arm2}}, "linux-amd64", arts.Supports)))
	if got != "platform_unsupported::linux-arm64,node_platform_missing:n2:linux-arm64,node_platform_missing:n3:linux-arm64" {
		t.Fatalf("missing platform: %s", got)
	}
	if got := codes(issues(t, pkg.CheckClusterPlatforms(ctx, liveNodes{nodes: []core.NodeStatus{amd, old}}, "linux-amd64", arts.Supports))); got != "node_platform_unknown:n4:" {
		t.Fatalf("unknown platform: %s", got)
	}
	if got := codes(issues(t, pkg.CheckClusterPlatforms(ctx, liveNodes{err: errors.New("redis down")}, "linux-amd64", arts.Supports))); got != "cluster_unknown::" {
		t.Fatalf("redis error: %s", got)
	}
	// Without a node registry this node alone is checked.
	if err := pkg.CheckClusterPlatforms(ctx, nil, "linux-arm64", arts.Supports); err == nil {
		t.Fatal("this node's platform unsupported, no error")
	}
}

// PackageSupports requires the plugin binary and every exec helper of the
// platform.
func TestPackageSupports(t *testing.T) {
	m := pkgtest.Guard("demo", "1.0.0", "sub2api")
	files := pkgtest.FilesFor(m, "linux-amd64")
	if s := pkg.PackageSupports(m, files); !s("linux-amd64") || s("linux-arm64") || s("bad") {
		t.Fatal("binary platforms")
	}
	m.HostPermissions = append(m.HostPermissions, manifestExec("runtimes/{os}-{arch}/helper"))
	files = pkgtest.FilesFor(m, "linux-amd64")
	delete(files, "runtimes/linux-amd64/helper")
	if pkg.PackageSupports(m, files)("linux-amd64") {
		t.Fatal("missing helper supported")
	}
}

func manifestExec(tpl string) manifest.HostPermission {
	return manifest.HostPermission{ID: "exec", Scope: map[string]any{"binaries": []any{tpl}}}
}
