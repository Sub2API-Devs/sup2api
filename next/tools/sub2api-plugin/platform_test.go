package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// artifactRelease is the tag of demo 0.3.0, released a package per platform.
const artifactRelease = "demo-v0.3.0"

// platformPlugin is demoPlugin with an arm64 runtime too and an overlay
// (testdata/art) releasing 0.3.0 for cores from 0.1.325.
func platformPlugin(t *testing.T) string {
	t.Helper()
	dir := demoPlugin(t)
	writeFile(t, filepath.Join(dir, "runtimes", "linux-arm64", "plugin"), "ELF-arm64")
	writeFile(t, filepath.Join(dir, "testdata", "art", "manifest.patch.json"), `{"version": "0.3.0", "hostCompat": ">=0.1.325 <0.2.0"}`)
	return dir
}

// packPlatforms packs the shared files of dir (with extra flags) once and a
// package per platform from them into a new directory.
func packPlatforms(t *testing.T, dir string, extra ...string) (amd, arm, shared string) {
	t.Helper()
	out := t.TempDir()
	shared = strings.TrimSpace(runOK(t, append([]string{"pack", "--dir", dir, "--shared-only", "--skip-db-check", "--out-dir", out}, extra...)...))
	pack := func(plat string) string {
		return strings.TrimSpace(runOK(t, "pack", "--dir", dir, "--shared", shared, "--platform", plat, "--out-dir", out))
	}
	return pack("linux/amd64"), pack("linux/arm64"), shared
}

func TestPackSharedAndCompare(t *testing.T) {
	dir := platformPlugin(t)
	amd, arm, shared := packPlatforms(t, dir)
	if filepath.Base(shared) != "demo-0.1.0-shared.tar" || filepath.Base(amd) != "demo-0.1.0-linux-amd64.s2plugin" || filepath.Base(arm) != "demo-0.1.0-linux-arm64.s2plugin" {
		t.Fatalf("names %s %s %s", shared, amd, arm)
	}
	sharedFiles, err := readSharedTar(shared)
	if err != nil {
		t.Fatal(err)
	}
	if len(runtimeDirs(sharedFiles)) != 0 || sharedFiles["ui/native/entry.js"] == nil || sharedFiles[sourceFile] == nil {
		t.Fatalf("shared files: %v", slices.Sorted(maps.Keys(sharedFiles)))
	}
	a, _ := inspectPackage(amd)
	b, _ := inspectPackage(arm)
	if a.sharedDigest != b.sharedDigest || a.sha256 == b.sha256 {
		t.Fatalf("shared digests %s %s", a.sharedDigest, b.sharedDigest)
	}
	if plat, err := packagePlatform(b.files, b.m); err != nil || plat != "linux-arm64" || b.files["runtimes/linux-amd64/plugin"] != nil {
		t.Fatalf("arm64 package: %s %v", plat, err)
	}
	if out := runOK(t, "compare", amd, arm); !strings.Contains(out, "2 platform package(s), shared digest "+a.sharedDigest) {
		t.Fatalf("compare: %s", out)
	}
	// A package packed straight from the directory has the same shared files.
	direct := strings.TrimSpace(runOK(t, "pack", "--dir", dir, "--platform", "linux/arm64", "--skip-db-check", "--out-dir", t.TempDir()))
	runOK(t, "compare", amd, direct)

	// The UI rebuilt between two platforms: compare names the file.
	writeFile(t, filepath.Join(dir, "ui", "native", "dist", "entry.js"), `export function register() { return 1 }`)
	drifted := strings.TrimSpace(runOK(t, "pack", "--dir", dir, "--platform", "linux/arm64", "--skip-db-check", "--out-dir", t.TempDir()))
	if msg := runFail(t, "compare", amd, drifted); !strings.Contains(msg, "ui/native/entry.js differs") {
		t.Fatalf("drift: %s", msg)
	}
	if msg := runFail(t, "compare", amd, amd); !strings.Contains(msg, "are both linux-amd64 packages") {
		t.Fatalf("same platform twice: %s", msg)
	}
	if msg := runFail(t, "compare", packLegacy(t, demoPlugin(t), t.TempDir(), "--skip-db-check")); !strings.Contains(msg, "carries 2 platforms") {
		t.Fatalf("two-platform package: %s", msg)
	}
	// The shared tar has no runtimes; --shared-only takes no platform.
	if msg := runFail(t, "pack", "--dir", dir, "--shared-only", "--platform", "linux/amd64", "--out-dir", t.TempDir()); !strings.Contains(msg, "--shared-only takes") {
		t.Fatalf("shared-only with platform: %s", msg)
	}
}

// artifactFixture is newRegFixture plus demo 0.3.0 released as an amd64
// and an arm64 package; the base registry lists 0.3.0 with the amd64
// package only, the arm64 one added to the release afterwards.
type artifactFixture struct {
	*regFixture
	amd, arm string
}

func newArtifactFixture(t *testing.T) *artifactFixture {
	t.Helper()
	f := newRegFixture(t)
	dir := platformPlugin(t)
	amd, arm, shared := packPlatforms(t, dir, "--overlay", "testdata/art")
	f.gh.addAsset(t, artifactRelease, amd)
	f.gh.addAsset(t, artifactRelease, shared) // not a package: ignored
	runOK(t, "registry", "add-version", "--registry", f.base, "--plugin", demoRef, "--tag", artifactRelease)
	f.gh.addAsset(t, artifactRelease, arm)
	return &artifactFixture{regFixture: f, amd: amd, arm: arm}
}

func TestRegistryArtifacts(t *testing.T) {
	f := newArtifactFixture(t)
	v := readVersionFile(t, f.base, demoRef, "0.3.0")
	if v.legacy() || v.URL != "" || len(v.Artifacts) != 1 ||
		v.Artifacts["linux-amd64"].URL != "https://github.com/acme/demo/releases/download/demo-v0.3.0/demo-0.3.0-linux-amd64.s2plugin" {
		t.Fatalf("0.3.0 = %+v", v)
	}
	// A new version released per platform registers every platform.
	head := f.head(t)
	if err := os.Remove(filepath.Join(head, "plugins", "tester", "demo", "versions", "0.3.0.json")); err != nil {
		t.Fatal(err)
	}
	runOK(t, "registry", "add-version", "--registry", head, "--plugin", demoRef, "--tag", artifactRelease)
	both := readVersionFile(t, head, demoRef, "0.3.0")
	if len(both.Artifacts) != 2 || both.HostCompat != ">=0.1.325 <0.2.0" {
		t.Fatalf("0.3.0 = %+v", both)
	}

	// index.json: the legacy version under both keys, still with its
	// top-level package; the new one with artifacts only.
	out := filepath.Join(t.TempDir(), "index.json")
	runOK(t, "index", "--registry", head, "--out", out)
	var idx struct {
		Plugins []struct {
			Versions []map[string]any `json:"versions"`
		} `json:"plugins"`
	}
	raw, _ := os.ReadFile(out)
	if err := json.Unmarshal(raw, &idx); err != nil {
		t.Fatal(err)
	}
	for _, iv := range idx.Plugins[0].Versions {
		arts, _ := iv["artifacts"].(map[string]any)
		_, top := iv["url"]
		switch iv["version"] {
		case "0.1.0":
			amd, _ := arts["linux-amd64"].(map[string]any)
			arm, _ := arts["linux-arm64"].(map[string]any)
			if !top || len(arts) != 2 || amd["url"] != iv["url"] || arm["sha256"] != iv["sha256"] {
				t.Fatalf("legacy entry = %v", iv)
			}
		case "0.3.0":
			if top || len(arts) != 2 {
				t.Fatalf("0.3.0 entry = %v", iv)
			}
		}
	}
}

func TestRegistryAppendArtifact(t *testing.T) {
	f := newArtifactFixture(t)
	head := f.head(t)
	runOK(t, "registry", "add-artifact", "--registry", head, "--plugin", demoRef, "--tag", artifactRelease, "--platform", "linux/arm64")
	v := readVersionFile(t, head, demoRef, "0.3.0")
	if len(v.Artifacts) != 2 || !strings.HasSuffix(v.Artifacts["linux-arm64"].URL, "/demo-0.3.0-linux-arm64.s2plugin") {
		t.Fatalf("0.3.0 = %+v", v)
	}
	if msg := runFail(t, "registry", "add-artifact", "--registry", head, "--plugin", demoRef, "--tag", artifactRelease, "--platform", "linux/arm64"); !strings.Contains(msg, "already lists artifacts.linux-arm64") {
		t.Fatalf("second add: %s", msg)
	}
	if msg := runFail(t, "registry", "add-artifact", "--registry", head, "--plugin", demoRef, "--tag", "v0.1.0", "--platform", "linux/arm64"); !strings.Contains(msg, "gains none") {
		t.Fatalf("legacy version: %s", msg)
	}
	res := f.check(t, head, "alice", true)
	if len(res.Versions) != 1 || joined(res.Versions[0].Appended) != "linux-arm64" || len(res.Versions[0].Platforms) != 2 {
		t.Fatalf("appended: %+v", res.Versions)
	}

	edit := func(change func(*regVersion)) string {
		h := f.head(t)
		bad := readVersionFile(t, head, demoRef, "0.3.0")
		change(&bad)
		writeVersionFile(t, h, demoRef, bad)
		return h
	}
	for name, tc := range map[string]struct {
		change func(*regVersion)
		want   string
	}{
		"changed key": {func(v *regVersion) {
			a := v.Artifacts["linux-amd64"]
			a.Size++
			v.Artifacts["linux-amd64"] = a
		}, "artifacts.linux-amd64 of a published version cannot change or go"},
		"dropped key": {func(v *regVersion) { delete(v.Artifacts, "linux-amd64") }, "artifacts.linux-amd64 of a published version cannot change or go"},
		"wrong size": {func(v *regVersion) {
			a := v.Artifacts["linux-arm64"]
			a.Size++
			v.Artifacts["linux-arm64"] = a
		}, "artifacts.linux-arm64: the package is sha256"},
		"other field": {func(v *regVersion) { v.SourceDigest = "sha256:" + strings.Repeat("0", 64) }, "may only add deprecated and artifacts"},
	} {
		t.Run(name, func(t *testing.T) {
			res := f.check(t, edit(tc.change), "alice", false)
			if !strings.Contains(joined(res.Errors), tc.want) {
				t.Fatalf("errors = %q, want %q", res.Errors, tc.want)
			}
		})
	}

	// A legacy version cannot gain artifacts.
	h := f.head(t)
	old := readVersionFile(t, f.base, demoRef, "0.1.0")
	old.Artifacts = map[string]regArtifact{"linux-arm64": v.Artifacts["linux-arm64"]}
	old.URL, old.SHA256, old.Size = "", "", 0
	writeVersionFile(t, h, demoRef, old)
	if res := f.check(t, h, "alice", false); len(res.Errors) == 0 {
		t.Fatal("a legacy version gained artifacts")
	}

	// The release gained a package of another build: not a platform package.
	g := newArtifactFixture(t)
	other := platformPlugin(t)
	writeFile(t, filepath.Join(other, "ui", "native", "dist", "entry.js"), `export function register() { return 2 }`)
	_, drifted, _ := packPlatforms(t, other, "--overlay", "testdata/art")
	g.gh.files[artifactRelease+"/"+filepath.Base(g.arm)] = drifted
	for i, a := range g.gh.releases[artifactRelease].Assets {
		if a.Name == filepath.Base(g.arm) {
			sum, _, _ := fileSHA256(drifted)
			g.gh.releases[artifactRelease].Assets[i].Digest = "sha256:" + sum
		}
	}
	if msg := runFail(t, "registry", "add-artifact", "--registry", g.head(t), "--plugin", demoRef, "--tag", artifactRelease, "--platform", "linux/arm64"); !strings.Contains(msg, "ui/native/entry.js differs") {
		t.Fatalf("drifted package: %s", msg)
	}
}

// A version listing artifacts must exclude cores that read none, and each
// platform has a package of its own.
func TestRegistryArtifactRules(t *testing.T) {
	f := newRegFixture(t)
	amd, _, _ := packPlatforms(t, platformPlugin(t)) // 0.1.0 for >=0.1.0
	f.gh.addAsset(t, "plugin-demo-v0.1.0", amd)
	if msg := runFail(t, "registry", "add-version", "--registry", f.head(t), "--plugin", demoRef, "--tag", "plugin-demo-v0.1.0"); !strings.Contains(msg, "admits a core older than 0.1.325") {
		t.Fatalf("host_compat: %s", msg)
	}
	sha := strings.Repeat("a", 64)
	v := regVersion{Version: "1.0.0", HostCompat: ">=0.1.325", ReleaseURL: "https://github.com/a/b/releases/tag/v1", Artifacts: map[string]regArtifact{
		"linux-amd64": {URL: "https://github.com/a/b/releases/download/v1/b-1.0.0-linux-amd64.s2plugin", SHA256: sha, Size: 1},
		"linux-arm64": {URL: "https://github.com/a/b/releases/download/v1/b-1.0.0-linux-arm64.s2plugin", SHA256: sha, Size: 1},
	}}
	if p := joined(checkVersion("1.0.0", &v)); !strings.Contains(p, "is the package of linux-amd64") {
		t.Fatalf("one package, two keys: %s", p)
	}
	v.Artifacts["linux-arm64"] = regArtifact{URL: v.Artifacts["linux-arm64"].URL, SHA256: strings.Repeat("b", 64), Size: 1}
	v.Artifacts["darwin-arm64"] = v.Artifacts["linux-arm64"]
	if p := joined(checkVersion("1.0.0", &v)); !strings.Contains(p, `platform "darwin-arm64" is not one of`) {
		t.Fatalf("unknown platform: %s", p)
	}
	delete(v.Artifacts, "darwin-arm64")
	v.URL = v.Artifacts["linux-amd64"].URL
	if p := joined(checkVersion("1.0.0", &v)); !strings.Contains(p, "not both") {
		t.Fatalf("both forms: %s", p)
	}
}

// registry import (a local market) gathers a version's platform packages
// in one version file.
func TestRegistryImportPlatforms(t *testing.T) {
	reg := t.TempDir()
	amd, arm, _ := packPlatforms(t, platformPlugin(t))
	runOK(t, "registry", "import", "--registry", reg, "--repo", "acme/demo", amd)
	runOK(t, "registry", "import", "--registry", reg, "--repo", "acme/demo", arm, amd)
	v := readVersionFile(t, reg, "tester/demo", "0.1.0")
	if v.URL != "" || v.Artifacts["linux-amd64"].URL != "demo-0.1.0-linux-amd64.s2plugin" || v.Artifacts["linux-arm64"].URL != "demo-0.1.0-linux-arm64.s2plugin" {
		t.Fatalf("version = %+v", v)
	}
	runOK(t, "index", "--registry", reg, "--out", filepath.Join(t.TempDir(), "index.json"), "--dev")
}
