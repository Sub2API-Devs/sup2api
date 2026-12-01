package install

import (
	"context"
	"encoding/json"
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

// storeVersion is guard 0.1.0 as a store version with a package for host and
// for other: the packages and the upload options of a market install.
func storeVersion(host, other string) (hostPkg, otherPkg []byte, opt UploadOptions) {
	m := pkgtest.Guard("guard", "0.1.0", "sub2api")
	hostPkg, otherPkg = pkgtest.Zip(pkgtest.FilesFor(m, host)), pkgtest.Zip(pkgtest.FilesFor(m, other))
	arts := pkg.Artifacts{
		host:  {URL: "https://x/" + host, SHA256: pkg.SHA256Hex(hostPkg), Size: int64(len(hostPkg))},
		other: {URL: "https://x/" + other, SHA256: pkg.SHA256Hex(otherPkg), Size: int64(len(otherPkg))},
	}
	indexed := &pkg.IndexedPublisher{Name: "sub2api", Trust: pkg.TrustOfficial, Status: pkg.PublisherActive}
	return hostPkg, otherPkg, UploadOptions{Source: "market:1", PackageURL: "https://x/" + host, Indexed: indexed, Artifacts: arts}
}

// otherNode makes e's service a node of platform (its own package).
func otherNode(e *env, platform string) {
	e.svc.opt.GOOS, e.svc.opt.GOARCH, _ = manifest.SplitPlatform(platform)
}

// hostAndOther are this host's platform and the other store platform.
func hostAndOther() (string, string) {
	host := manifest.PlatformKey(runtime.GOOS, runtime.GOARCH)
	if host == "linux-arm64" {
		return host, "linux-amd64"
	}
	return host, "linux-arm64"
}

// The review and the install with consent of a store version may reach
// nodes of different platforms: the consent given on the review of one
// platform's package installs the other's, which the version row records.
func TestStoreInstallAcrossPlatforms(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	host, other := hostAndOther()
	e.svc.d.Nodes = platformNodes{host, other}
	hostPkg, otherPkg, opt := storeVersion(host, other)

	r, err := e.svc.ReviewPackage(ctx, hostPkg, e.admin, opt)
	if err != nil || r.PackageSHA256 != pkg.SHA256Hex(hostPkg) {
		t.Fatalf("review on %s: %+v %v", host, r, err)
	}
	otherNode(e, other)
	consent := InstallConsent{ConsentRequest: ConsentRequest{Grants: explicitGuardGrants()}, PackageSHA256: r.PackageSHA256}
	if _, err := e.svc.InstallWithConsent(ctx, otherPkg, e.admin, opt, consent); err != nil {
		t.Fatalf("install on %s with the %s review's consent: %v", other, host, err)
	}
	var v model.PluginVersion
	if err := versionRow(e.db.Gorm, "guard", "0.1.0").Take(&v).Error; err != nil {
		t.Fatal(err)
	}
	if v.PackageSha256 != pkg.SHA256Hex(otherPkg) || core.ValueOr(v.ConsentStatus, "") != ConsentApproved {
		t.Fatalf("version %s %v", v.PackageSha256, v.ConsentStatus)
	}
	// A package of neither platform is still another package.
	consent.PackageSHA256 = strings.Repeat("c", 64)
	if _, err := e.svc.InstallWithConsent(ctx, otherPkg, e.admin, opt, consent); core.AsError(err).Code != ErrPackageChanged.Code {
		t.Fatalf("consent on another package: %v", err)
	}
}

// Once a node of one platform recorded a store version, a node of the other
// platform reviews and installs it as the same version: no conflict, the
// review reports the recorded reference package, and the row keeps it.
func TestStoreVersionRecordedByOtherPlatform(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	host, other := hostAndOther()
	e.svc.d.Nodes = platformNodes{host, other}
	hostPkg, otherPkg, opt := storeVersion(host, other)
	ref := pkg.SHA256Hex(hostPkg)

	if r, err := e.svc.Upload(ctx, hostPkg, e.admin, opt); err != nil || r.ConsentStatus != ConsentAwaiting {
		t.Fatalf("record on %s: %+v %v", host, r, err)
	}
	otherNode(e, other)
	if ok, err := e.svc.storedIdentical(ctx, mustOpen(t, e, otherPkg)); err != nil || !ok {
		t.Fatalf("stored identical %v %v", ok, err)
	}
	r, err := e.svc.ReviewPackage(ctx, otherPkg, e.admin, opt)
	if err != nil || r.PackageSHA256 != ref || r.PackageSize != int64(len(hostPkg)) || r.ConsentStatus != ConsentAwaiting {
		t.Fatalf("review on %s: %+v %v", other, r, err)
	}
	consent := InstallConsent{ConsentRequest: ConsentRequest{Grants: explicitGuardGrants()}, PackageSHA256: r.PackageSHA256}
	res, err := e.svc.InstallWithConsent(ctx, otherPkg, e.admin, opt, consent)
	if err != nil || res.Review.PackageSHA256 != ref {
		t.Fatalf("install on %s: %+v %v", other, res, err)
	}
	var v model.PluginVersion
	if err := versionRow(e.db.Gorm, "guard", "0.1.0").Take(&v).Error; err != nil {
		t.Fatal(err)
	}
	if v.PackageSha256 != ref || core.ValueOr(v.ConsentStatus, "") != ConsentApproved {
		t.Fatalf("version %s %v", v.PackageSha256, v.ConsentStatus)
	}
	// Other content under the same version is still a conflict.
	changed := pkgtest.Guard("guard", "0.1.0", "sub2api")
	changed.HostPermissions = append(changed.HostPermissions, manifest.HostPermission{ID: "log"})
	if _, err := e.svc.Upload(ctx, pkgtest.Zip(pkgtest.FilesFor(changed, other)), e.admin, opt); core.AsError(err).Code != "conflict" {
		t.Fatalf("other content: %v", err)
	}
}

func mustOpen(t *testing.T, e *env, data []byte) *pkg.Package {
	t.Helper()
	p, err := pkg.Open(data, e.svc.Limits())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// On a node disguised by SUB2API_TEST_NODE_PLATFORM a built-in package
// (the image's, with the real platform's binaries) is validated for
// BuiltinGOOS/BuiltinGOARCH; any other package for the node's platform.
func TestBuiltinValidatedForRealPlatform(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	host, other := hostAndOther()
	otherNode(e, other)
	e.svc.opt.BuiltinGOOS, e.svc.opt.BuiltinGOARCH = e.svc.opt.GOOS, e.svc.opt.GOARCH
	e.svc.d.Nodes = platformNodes{} // the content check alone
	m := pkgtest.Guard("guard", "0.1.0", "sub2api")
	data := pkgtest.Zip(pkgtest.Sign(pkgtest.FilesFor(m, host), "sub2api", e.root))

	if _, err := e.svc.Upload(ctx, data, 0, UploadOptions{Source: SourceBuiltin}); !strings.Contains(errJSON(err), "binary_missing") {
		t.Fatalf("built-in for %s on an undisguised %s node: %v", host, other, err)
	}
	e.svc.opt.BuiltinGOOS, e.svc.opt.BuiltinGOARCH = runtime.GOOS, runtime.GOARCH
	if _, err := e.svc.Upload(ctx, data, e.admin, UploadOptions{Source: "upload"}); !strings.Contains(errJSON(err), "binary_missing") {
		t.Fatalf("upload for %s on a %s node: %v", host, other, err)
	}
	if _, err := e.svc.Upload(ctx, data, 0, UploadOptions{Source: SourceBuiltin}); err != nil {
		t.Fatalf("built-in on a node disguised as %s: %v", other, err)
	}
}

// errJSON is err as its API response body.
func errJSON(err error) string {
	b, _ := json.Marshal(core.AsError(err))
	return string(b)
}
