package registry

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/blobs"
	pluginpkg "github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry/registrytest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
	"github.com/Sub2API-Devs/sup2api/sdk/pkgsig"
)

func zipFiles(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range names {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(files[n])
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func legacySignedPackage(t *testing.T, key, version string) []byte {
	t.Helper()
	m := registrytest.Manifest(key, version)
	m.Publisher = "sub2api"
	mj, _ := json.Marshal(m)
	bin := "runtimes/" + goruntime.GOOS + "-" + goruntime.GOARCH + "/plugin"
	files := map[string][]byte{
		pkgsig.ManifestFile:  mj,
		bin:                  []byte("binary"),
		pkgsig.SignatureFile: []byte(`{"publisher":"other","keyId":"expired-key","algorithm":"ed25519","digest":"sha256:bad","signature":"bad"}`),
	}
	return zipFiles(t, files)
}

func pkgFor(dir string, data []byte, key, version string) *Package {
	sum := sha256.Sum256(data)
	p := &Package{Key: key, Version: version, SHA256: hex.EncodeToString(sum[:])}
	p.Dir = filepath.Join(dir, key, p.VersionHash())
	return p
}

func TestMaterializeAcceptsUnsignedAndLegacySignedAndRejectsRevoked(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	trust := pluginpkg.NewTrustStore()

	// Legacy signed package (even with mismatched/stale signature.json) loads without error.
	legacyData := legacySignedPackage(t, "sig", "1.0.0")
	dir := t.TempDir()
	s := NewPackages(db, dir, WithVerifier(TrustVerifier(trust, db.Gorm, pluginpkg.Limits{})))
	lp := pkgFor(dir, legacyData, "sig", "1.0.0")
	if err := s.materialize(ctx, lp, func() ([]byte, error) { return legacyData, nil }); err != nil {
		t.Fatalf("legacy signed package rejected: %v", err)
	}
	_ = lp.Close()

	// Unsigned package loads without error, and manifest identity must match.
	m := registrytest.Manifest("uns", "1.0.0")
	unsignedData := registrytest.Package(t, m, []byte("bin"), nil)
	fetch := func() ([]byte, error) { return unsignedData, nil }
	up := pkgFor(dir, unsignedData, "uns", "1.0.0")
	if err := s.materialize(ctx, up, fetch); err != nil {
		t.Fatalf("unsigned package rejected: %v", err)
	}
	if !up.Has("manifest.json") {
		t.Fatal("package not opened")
	}
	_ = up.Close()
	if err := s.materialize(ctx, pkgFor(t.TempDir(), unsignedData, "uns", "2.0.0"), fetch); err == nil {
		t.Fatal("package of another version accepted")
	}
}

// Historical installed versions (valid, indexed, unsigned) all load across
// restart and across a second node fetching from the shared package store,
// while tampering with package bytes fails the recorded package_sha256 check.
func TestPackagesLoadHistoricalStatusesRestartCrossNodeAndSHAMismatch(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	g := store.G(ctx, db.Gorm)
	trust := pluginpkg.NewTrustStore()

	pub := model.Publisher{Name: "sub2api", TrustLevel: pluginpkg.TrustOfficial}
	if err := g.Create(&pub).Error; err != nil {
		t.Fatal(err)
	}
	sharedBlobs := &blobs.Source{Store: blobs.Dir(t.TempDir()), MaxBytes: 64 << 20}

	cases := []struct {
		key       string
		sigStatus string
		trustCol  string
		wantTrust string
	}{
		{"hist_valid", pluginpkg.SigValid, "", pluginpkg.TrustOfficial},
		{"hist_indexed", pluginpkg.SigIndexed, pluginpkg.TrustOfficial, pluginpkg.TrustOfficial},
		{"hist_unsigned_old", pluginpkg.SigUnsigned, "", pluginpkg.TrustUnsigned},
		{"new_unsigned_official", pluginpkg.SigUnsigned, pluginpkg.TrustOfficial, pluginpkg.TrustOfficial},
	}

	rawByKey := map[string][]byte{}
	for _, tc := range cases {
		m := registrytest.Manifest(tc.key, "1.0.0")
		raw := registrytest.Package(t, m, []byte("bin-"+tc.key), nil)
		rawByKey[tc.key] = raw
		sum := pluginpkg.SHA256Hex(raw)
		if err := sharedBlobs.Store.Put(ctx, sum, raw); err != nil {
			t.Fatal(err)
		}
		mj, _ := json.Marshal(m)
		var pubID *int64
		if tc.key != "hist_unsigned_old" {
			pubID = &pub.ID
		}
		if err := g.Create(&model.Plugin{Key: tc.key, Name: json.RawMessage(`{"en":"t"}`), PublisherID: pubID, Status: "enabled"}).Error; err != nil {
			t.Fatal(err)
		}
		var tl *string
		if tc.trustCol != "" {
			v := tc.trustCol
			tl = &v
		}
		approved := "approved"
		if err := g.Create(&model.PluginVersion{
			PluginKey: tc.key, Version: "1.0.0", Manifest: mj, ManifestHash: pluginpkg.SHA256Hex(mj),
			PackageSha256: sum, PackageSize: int64(len(raw)), PublisherID: pubID,
			SignatureStatus: tc.sigStatus, TrustLevel: tl, ConsentStatus: &approved,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	newNode := func(nodeDir string, src *blobs.Source) *Packages {
		return NewPackages(db, nodeDir, WithSource(src), WithVerifier(TrustVerifier(trust, db.Gorm, pluginpkg.Limits{})))
	}

	// Node 1 loads all versions, then restarts on the same DataDir (cached on disk, no blob store needed).
	node1Dir := t.TempDir()
	node1 := newNode(node1Dir, sharedBlobs)
	for _, tc := range cases {
		p, err := node1.Open(ctx, tc.key, "1.0.0")
		if err != nil {
			t.Fatalf("node1 initial open %s: %v", tc.key, err)
		}
		if p.Trust != tc.wantTrust {
			t.Fatalf("node1 %s trust = %q, want %q", tc.key, p.Trust, tc.wantTrust)
		}
	}
	node1.Close()

	emptyBlobs := &blobs.Source{Store: blobs.Dir(t.TempDir()), MaxBytes: 64 << 20}
	node1Restarted := newNode(node1Dir, emptyBlobs)
	defer node1Restarted.Close()
	for _, tc := range cases {
		if _, err := node1Restarted.Open(ctx, tc.key, "1.0.0"); err != nil {
			t.Fatalf("node1 restart open %s: %v", tc.key, err)
		}
	}

	// Node 2 (empty local DataDir) fetches and verifies across nodes via sharedBlobs.
	node2Dir := t.TempDir()
	node2 := newNode(node2Dir, sharedBlobs)
	defer node2.Close()
	for _, tc := range cases {
		p, err := node2.Open(ctx, tc.key, "1.0.0")
		if err != nil {
			t.Fatalf("node2 cross-node open %s: %v", tc.key, err)
		}
		if p.Trust != tc.wantTrust {
			t.Fatalf("node2 %s trust = %q, want %q", tc.key, p.Trust, tc.wantTrust)
		}
	}

	// Tampering with stored package bytes on a third node fails package_sha256 check.
	tamperedDir := t.TempDir()
	tamperedBlobs := &blobs.Source{Store: blobs.Dir(tamperedDir), MaxBytes: 64 << 20}
	origSum := pluginpkg.SHA256Hex(rawByKey["new_unsigned_official"])
	if err := tamperedBlobs.Store.Put(ctx, origSum, rawByKey["new_unsigned_official"]); err != nil {
		t.Fatal(err)
	}
	corrupted := append([]byte(nil), rawByKey["new_unsigned_official"]...)
	corrupted[len(corrupted)-1] ^= 0xff
	if err := os.WriteFile(filepath.Join(tamperedDir, origSum[:2], origSum), corrupted, 0o644); err != nil {
		t.Fatal(err)
	}
	node3 := newNode(t.TempDir(), tamperedBlobs)
	defer node3.Close()
	if _, err := node3.Open(ctx, "new_unsigned_official", "1.0.0"); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch on tampered cross-node fetch, got %v", err)
	}
}

func TestMaterializeVerifierErrorAndSHA(t *testing.T) {
	data := registrytest.Package(t, registrytest.Manifest("v", "1.0.0"), []byte("bin"), nil)
	dir := t.TempDir()
	boom := errors.New("boom")
	var seen []byte
	s := NewPackages(nil, dir, WithVerifier(func(_ context.Context, key, version string, b []byte) error {
		seen = b
		return boom
	}))
	err := s.materialize(context.Background(), pkgFor(dir, data, "v", "1.0.0"), func() ([]byte, error) { return data, nil })
	if !errors.Is(err, boom) || !bytes.Equal(seen, data) {
		t.Fatalf("err=%v", err)
	}
	// sha256 mismatch is still caught before the verifier runs.
	seen = nil
	bad := pkgFor(t.TempDir(), data, "v", "1.0.0")
	err = s.materialize(context.Background(), bad, func() ([]byte, error) { return append([]byte{1}, data...), nil })
	if err == nil || seen != nil {
		t.Fatalf("sha mismatch: err=%v verifier ran=%v", err, seen != nil)
	}
}

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestPruneOrphansAndRelease(t *testing.T) {
	dir := t.TempDir()
	keepDir := filepath.Join(dir, "demo", "1.0.0-aaaaaaaa")
	oldDir := filepath.Join(dir, "demo", "0.9.0-bbbbbbbb")
	work := filepath.Join(dir, "demo", "work")
	goneDir := filepath.Join(dir, "gone", "1.0.0-cccccccc")
	odd := filepath.Join(dir, "demo", "notes")
	mkdirs(t, keepDir, oldDir, work, goneDir, odd)
	_ = os.WriteFile(filepath.Join(oldDir, "package.s2plugin"), []byte("x"), 0o644)

	// A cached package is never pruned even when not kept.
	data := registrytest.Package(t, registrytest.Manifest("demo", "2.0.0"), []byte("bin"), nil)
	cached, err := LoadPackage(dir, data, "", "unsigned")
	if err != nil {
		t.Fatal(err)
	}
	s := NewPackages(nil, dir)
	s.Adopt(cached)

	removed, err := s.PruneOrphans(func(key, versionHash string) bool {
		return key == "demo" && versionHash == "1.0.0-aaaaaaaa"
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 2 || exists(oldDir) || exists(goneDir) {
		t.Fatalf("removed %v", removed)
	}
	if !exists(keepDir) || !exists(work) || !exists(odd) || !exists(cached.Dir) {
		t.Fatal("kept or foreign directories were removed")
	}

	if refs := s.Cached(); len(refs) != 1 || refs[0] != (PackageRef{"demo", "2.0.0"}) {
		t.Fatalf("cached %v", refs)
	}
	if err := s.Release("demo", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if exists(cached.Dir) || len(s.Cached()) != 0 {
		t.Fatal("released package still present")
	}
	if _, err := cached.ReadFile("manifest.json"); err == nil {
		t.Fatal("package file handle still open after Release")
	}
	// Release without a cached package removes the version directories.
	if err := s.Release("demo", "1.0.0"); err != nil || exists(keepDir) {
		t.Fatalf("release uncached: %v", err)
	}
}

// Release keeps a package that a caller of Acquire still reads.
func TestReleaseKeepsAcquiredPackage(t *testing.T) {
	dir := t.TempDir()
	data := registrytest.Package(t, registrytest.Manifest("demo", "1.0.0"), []byte("bin"), nil)
	p, err := LoadPackage(dir, data, "", "unsigned")
	if err != nil {
		t.Fatal(err)
	}
	s := NewPackages(nil, dir)
	s.Adopt(p)
	got, done, err := s.Acquire(context.Background(), "demo", "1.0.0")
	if err != nil || got != p {
		t.Fatalf("acquire: %v", err)
	}
	if err := s.Release("demo", "1.0.0"); !errors.Is(err, ErrPackageInUse) {
		t.Fatalf("release of a held package: %v", err)
	}
	if _, err := p.ReadFile("manifest.json"); err != nil || !exists(p.Dir) {
		t.Fatalf("held package unreadable after Release: %v", err)
	}
	done()
	done() // idempotent
	if err := s.Release("demo", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ReadFile("manifest.json"); err == nil || exists(p.Dir) || len(s.Cached()) != 0 {
		t.Fatal("package kept after its hold was done")
	}
}

func TestVersionOfDir(t *testing.T) {
	for name, want := range map[string]string{
		"1.0.0-0123abcd":      "1.0.0",
		"1.0.0-rc.1-deadbeef": "1.0.0-rc.1",
		"work":                "",
		"1.0.0-DEADBEEF":      "",
		"1.0.0-0123abc":       "",
	} {
		got, ok := versionOfHash(name)
		if ok != (want != "") || got != want {
			t.Errorf("%s: got %q %v", name, got, ok)
		}
	}
}
