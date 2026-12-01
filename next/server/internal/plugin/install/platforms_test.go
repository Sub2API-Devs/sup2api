package install

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg/pkgtest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// platformNodes are live nodes running the given platforms ("" for a core
// that does not report one).
type platformNodes []string

func (p platformNodes) LiveNodes(context.Context) ([]core.NodeStatus, error) {
	out := make([]core.NodeStatus, len(p))
	for i, plat := range p {
		out[i].NodeID = "n" + string(rune('1'+i))
		out[i].OS, out[i].Arch, _ = manifest.SplitPlatform(plat)
	}
	return out, nil
}

func (platformNodes) NodeID() string                                     { return "n1" }
func (platformNodes) BootID() string                                     { return "b1" }
func (platformNodes) IsAlive(context.Context, string) (bool, error)      { return true, nil }
func (platformNodes) ReportPlugin(context.Context, string, string) error { return nil }
func (platformNodes) Healthy() bool                                      { return true }

// An upload (one package for every node) must carry the binaries of every
// live node's platform; a market install's artifacts must list them and are
// recorded on the version; a built-in package is not checked.
func TestUploadPlatformCheck(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	host := manifest.PlatformKey(runtime.GOOS, runtime.GOARCH)
	other := "linux-arm64"
	if host == other {
		other = "linux-amd64"
	}
	e.svc.d.Nodes = platformNodes{host, other}
	m := pkgtest.Guard("guard", "0.1.0", "sub2api")
	one := pkgtest.Zip(pkgtest.Sign(pkgtest.FilesFor(m, host), "sub2api", e.root))

	_, err := e.svc.Upload(ctx, one, e.admin, UploadOptions{Source: "upload"})
	if ce := core.AsError(err); ce.Code != "platform_unavailable" || !strings.Contains(ce.Message, "node n2 ("+other+") has no package") {
		t.Fatalf("upload without %s: %v", other, err)
	}
	if _, err := e.svc.ReviewPackage(ctx, one, e.admin, UploadOptions{Source: "upload"}); core.AsError(err).Code != "platform_unavailable" {
		t.Fatalf("review without %s: %v", other, err)
	}
	// A node of an older core: its platform is unknown.
	e.svc.d.Nodes = platformNodes{host, ""}
	if _, err := e.svc.Upload(ctx, one, e.admin, UploadOptions{Source: "upload"}); !strings.Contains(core.AsError(err).Message, "its core is too old") {
		t.Fatalf("unknown platform: %v", err)
	}
	// A built-in package is the image's: not checked.
	if _, err := e.svc.Upload(ctx, one, 0, UploadOptions{Source: SourceBuiltin}); err != nil {
		t.Fatalf("built-in: %v", err)
	}

	// The market's artifacts decide for a store version; they are recorded.
	e.svc.d.Nodes = platformNodes{host, other}
	m2 := pkgtest.Guard("guard", "0.2.0", "sub2api")
	data := pkgtest.Zip(pkgtest.FilesFor(m2, host))
	sum := pkg.SHA256Hex(data)
	arts := pkg.Artifacts{host: {URL: "https://x/" + host, SHA256: sum, Size: int64(len(data))}}
	indexed := &pkg.IndexedPublisher{Name: "sub2api", Trust: pkg.TrustOfficial, Status: pkg.PublisherActive}
	opt := UploadOptions{Source: "market:1", PackageURL: "https://x/" + host, Indexed: indexed, Artifacts: arts}
	if _, err := e.svc.Upload(ctx, data, e.admin, opt); core.AsError(err).Code != "platform_unavailable" {
		t.Fatalf("artifacts without %s: %v", other, err)
	}
	opt.Artifacts = pkg.Artifacts{host: arts[host], other: {URL: "https://x/" + other, SHA256: strings.Repeat("b", 64), Size: 7}}
	if _, err := e.svc.Upload(ctx, data, e.admin, opt); err != nil {
		t.Fatalf("artifacts for every node: %v", err)
	}
	var v model.PluginVersion
	if err := versionRow(e.db.Gorm, "guard", "0.2.0").Take(&v).Error; err != nil {
		t.Fatal(err)
	}
	got, err := pkg.ParseArtifacts(v.Artifacts)
	if err != nil || len(got) != 2 || got[other].SHA256 != strings.Repeat("b", 64) || v.PackageSha256 != sum {
		t.Fatalf("recorded %s artifacts %+v %v", v.PackageSha256, got, err)
	}
}
