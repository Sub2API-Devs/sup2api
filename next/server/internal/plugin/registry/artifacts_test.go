package registry_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	pluginpkg "github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry/registrytest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// A version recorded with artifacts (a store version, a package per
// platform) is loaded on each node from the package of its platform; the
// version hash and asset URLs stay the reference package's (the installing
// node's), the directory is the node's own package. A version without
// artifacts loads its one package on every node; a node whose platform the
// artifacts lack, or a package whose manifest.json is not the version's,
// fails to load.
func TestPackagesLoadThisPlatformsArtifact(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	m := registrytest.Manifest("demo", "1.0.0")
	ref := registrytest.Package(t, m, []byte("amd64 binary"), nil)
	registrytest.Install(t, db, m, ref, registrytest.DefaultGrants(), "enabled")
	refSum := pluginpkg.SHA256Hex(ref)

	open := func(platform string) (*registry.Package, error) {
		s := registry.NewPackages(db, t.TempDir(), registry.WithSource(registrytest.Source()), registry.WithPlatform(platform))
		defer s.Close()
		return s.Open(ctx, m.ID(), m.Version)
	}
	// No artifacts: the one package on every node.
	p, err := open("linux-arm64")
	if err != nil || p.SHA256 != refSum || p.RefSHA256 != "" {
		t.Fatalf("without artifacts: %+v %v", p, err)
	}

	// The arm64 package: the same version (manifest.json), another binary.
	arm := registrytest.Package(t, m, []byte("arm64 binary"), map[string][]byte{"runtimes/linux-arm64/plugin": []byte("arm64 binary")})
	armSum := pluginpkg.SHA256Hex(arm)
	if err := registrytest.Source().Store.Put(ctx, armSum, arm); err != nil {
		t.Fatal(err)
	}
	setArtifacts := func(a pluginpkg.Artifacts) {
		raw, _ := json.Marshal(a)
		if err := db.Gorm.Model(&model.PluginVersion{}).Where("plugin_key = ? AND version = ?", m.ID(), m.Version).Update("artifacts", raw).Error; err != nil {
			t.Fatal(err)
		}
	}
	setArtifacts(pluginpkg.Artifacts{
		"linux-amd64": {URL: "", SHA256: refSum, Size: int64(len(ref))},
		"linux-arm64": {URL: "", SHA256: strings.ToUpper(armSum), Size: int64(len(arm))},
	})
	p, err = open("linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	if p.SHA256 != armSum || p.RefSHA256 != refSum || p.VersionHash() != core.PluginVersionHash(m.Version, refSum) ||
		filepath.Base(p.Dir) != core.PluginVersionHash(m.Version, armSum) || p.AssetBase() != core.PluginAssetBase(m.ID(), core.PluginVersionHash(m.Version, refSum)) {
		t.Fatalf("arm64 node: sha %s ref %s dir %s asset %s", p.SHA256, p.RefSHA256, p.Dir, p.AssetBase())
	}
	if p, err = open("linux-amd64"); err != nil || p.SHA256 != refSum || p.RefSHA256 != "" {
		t.Fatalf("reference platform: %+v %v", p, err)
	}
	// A platform the version has no package for: the version does not load.
	if _, err := open("linux-riscv64"); err == nil || !strings.Contains(err.Error(), "no package for linux-riscv64") {
		t.Fatalf("missing platform: %v", err)
	}
	// A package of another version (manifest.json differs).
	m2 := registrytest.Manifest("demo", "1.0.0")
	m2.Description = map[string]string{"en": "other"}
	other := registrytest.Package(t, m2, []byte("arm64 binary"), nil)
	if err := registrytest.Source().Store.Put(ctx, pluginpkg.SHA256Hex(other), other); err != nil {
		t.Fatal(err)
	}
	setArtifacts(pluginpkg.Artifacts{"linux-arm64": {SHA256: pluginpkg.SHA256Hex(other), Size: int64(len(other))}})
	if _, err := open("linux-arm64"); err == nil || !strings.Contains(err.Error(), "manifest.json is not the version's") {
		t.Fatalf("other manifest: %v", err)
	}
}
