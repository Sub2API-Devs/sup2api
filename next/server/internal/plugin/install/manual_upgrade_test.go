package install

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg/pkgtest"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
)

func grantsWithScopes(m *manifest.Manifest) ConsentRequest {
	var req ConsentRequest
	for _, hp := range m.HostPermissions {
		req.Grants = append(req.Grants, GrantInput{Permission: hp.ID, Scope: hp.Scope})
	}
	return req
}

func stripCriticalUI(m *manifest.Manifest) *manifest.Manifest {
	m.HostUICompat = ""
	m.UI = nil
	m.HostPermissions = slices.DeleteFunc(m.HostPermissions, func(hp manifest.HostPermission) bool {
		return hp.ID == "ui.native" || hp.ID == "ui.menu"
	})
	return m
}

// An operator holding plugin:install and the grant permissions required by the
// package (without superadmin / plugin:grant:critical) can manually preview,
// upload, approve, enable, and upgrade packages, including manually upgrading
// and uninstalling codex after its built-in flag is cleared.
func TestOperatorManualUploadLifecycleAndUnbundledCodex(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	log := testLogger(t)

	var operator int64
	if err := e.db.SQL.QueryRowContext(ctx, `INSERT INTO users (email, password_hash) VALUES ('operator@x', 'x') RETURNING id`).Scan(&operator); err != nil {
		t.Fatal(err)
	}
	e.authz.perms[operator] = map[string]bool{
		"plugin:install":   true,
		"plugin:manage":    true,
		"plugin:uninstall": true,
		PermGrantHigh:      true,
	}

	// 1. Non-superadmin operator manually uploads, approves, enables, and upgrades
	// a package whose permissions require up to plugin:grant:high (including db.schema).
	v1m := stripCriticalUI(pkgtest.Guard("fp_app", "1.0.0", "sub2api"))
	v1pkg := pkgtest.Build(v1m, pkgtest.Key{})
	if _, err := e.svc.ReviewPackage(ctx, v1pkg, operator, UploadOptions{Source: "upload"}); err != nil {
		t.Fatalf("operator ReviewPackage 1.0.0: %v", err)
	}
	rev1, err := e.svc.Upload(ctx, v1pkg, operator, UploadOptions{Source: "upload"})
	if err != nil || rev1.ConsentStatus != ConsentAwaiting {
		t.Fatalf("operator Upload 1.0.0: rev=%+v err=%v", rev1, err)
	}
	if _, err := e.svc.Consent(ctx, "fp_app", "1.0.0", grantsWithScopes(v1m), operator); err != nil {
		t.Fatalf("operator Consent 1.0.0: %v", err)
	}
	if _, err := e.rollout.Enable(ctx, "fp_app", operator); err != nil {
		t.Fatalf("operator Enable 1.0.0: %v", err)
	}

	// Same permissions in 1.1.0: consent carries over automatically.
	v2m := stripCriticalUI(pkgtest.Guard("fp_app", "1.1.0", "sub2api"))
	rev2, err := e.svc.Upload(ctx, pkgtest.Build(v2m, pkgtest.Key{}), operator, UploadOptions{Source: "upload"})
	if err != nil || rev2.ConsentStatus != ConsentApproved {
		t.Fatalf("operator Upload 1.1.0 carry-over: rev=%+v err=%v", rev2, err)
	}
	if _, err := e.rollout.Upgrade(ctx, "fp_app", "1.1.0", operator); err != nil {
		t.Fatal(err)
	}

	// Added medium-risk permission (log) in 1.2.0: awaits consent, operator approves and upgrades.
	v3m := stripCriticalUI(pkgtest.Guard("fp_app", "1.2.0", "sub2api"))
	v3m.HostPermissions = append(v3m.HostPermissions, manifest.HostPermission{ID: "log"})
	rev3, err := e.svc.Upload(ctx, pkgtest.Build(v3m, pkgtest.Key{}), operator, UploadOptions{Source: "upload"})
	if err != nil || rev3.ConsentStatus != ConsentAwaiting {
		t.Fatalf("operator Upload 1.2.0 added perm: rev=%+v err=%v", rev3, err)
	}
	if _, err := e.svc.Consent(ctx, "fp_app", "1.2.0", grantsWithScopes(v3m), operator); err != nil {
		t.Fatalf("operator Consent 1.2.0: %v", err)
	}
	if _, err := e.rollout.Upgrade(ctx, "fp_app", "1.2.0", operator); err != nil {
		t.Fatal(err)
	}

	// 2. Unbundled codex (builtin cleared on image boot): operator manually uploads
	// codex 0.9.13 (carrying over existing grants), upgrades, and uninstalls.
	dirWithCodex := t.TempDir()
	keepPkg := pkgtest.Build(pkgtest.Minimal("keep_bi", "0.1.0", "sub2api"), pkgtest.Key{})
	codex0912 := pkgtest.Build(pkgtest.Guard("codex", "0.9.12", "sub2api"), pkgtest.Key{})
	if err := os.WriteFile(filepath.Join(dirWithCodex, "keep_bi-0.1.0.s2plugin"), keepPkg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirWithCodex, "codex-0.9.12.s2plugin"), codex0912, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, dirWithCodex, log); err != nil {
		t.Fatal(err)
	}

	dirWithoutCodex := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirWithoutCodex, "keep_bi-0.1.0.s2plugin"), keepPkg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, dirWithoutCodex, log); err != nil {
		t.Fatal(err)
	}
	if bi, err := IsBuiltin(ctx, e.db.Gorm, "codex"); err != nil || bi {
		t.Fatalf("codex builtin after removal = %v, %v; want false", bi, err)
	}

	codex0913 := pkgtest.Build(pkgtest.Guard("codex", "0.9.13", "sub2api"), pkgtest.Key{})
	if _, err := e.svc.ReviewPackage(ctx, codex0913, operator, UploadOptions{Source: "upload"}); err != nil {
		t.Fatalf("operator ReviewPackage codex 0.9.13: %v", err)
	}
	revCodex, err := e.svc.Upload(ctx, codex0913, operator, UploadOptions{Source: "upload"})
	if err != nil || revCodex.ConsentStatus != ConsentApproved {
		t.Fatalf("operator Upload codex 0.9.13: rev=%+v err=%v", revCodex, err)
	}
	if _, err := e.rollout.Upgrade(ctx, "codex", "0.9.13", operator); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Uninstall(ctx, "codex", UninstallOptions{Purge: true}, operator); err != nil {
		t.Fatalf("operator Uninstall codex: %v", err)
	}
}

// Ordinary admin market installs/upgrades and system built-in installs/upgrades
// work without plugin:grant:critical.
func TestOrdinaryAdminMarketInstallAndSystemBuiltinUnaffected(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	log := testLogger(t)

	m1NoCrit := stripCriticalUI(pkgtest.Guard("mkt_ok", "1.0.0", "sub2api"))
	p1 := pkgtest.Build(m1NoCrit, pkgtest.Key{})
	mktOpt := fromMarket("1", "sub2api", pkg.TrustOfficial)
	if _, err := e.svc.ReviewPackage(ctx, p1, e.limited, mktOpt); err != nil {
		t.Fatalf("ordinary admin market ReviewPackage: %v", err)
	}
	if _, err := e.svc.InstallWithConsent(ctx, p1, e.limited, mktOpt, InstallConsent{
		ConsentRequest: grantsWithScopes(m1NoCrit),
		PackageSHA256:  pkg.SHA256Hex(p1),
	}); err != nil {
		t.Fatalf("ordinary admin market InstallWithConsent: %v", err)
	}
	if _, err := e.rollout.Enable(ctx, "mkt_ok", e.limited); err != nil {
		t.Fatal(err)
	}
	m2 := *m1NoCrit
	m2.Version = "1.0.1"
	if upg, err := e.svc.Upload(ctx, pkgtest.Build(&m2, pkgtest.Key{}), e.limited, mktOpt); err != nil || upg.ConsentStatus != ConsentApproved {
		t.Fatalf("ordinary admin market upgrade: rev=%+v err=%v", upg, err)
	}

	mCrit1 := pkgtest.Guard("mkt_crit", "1.0.0", "sub2api")
	pCrit1 := pkgtest.Build(mCrit1, pkgtest.Key{})
	if _, err := e.svc.InstallWithConsent(ctx, pCrit1, e.admin, mktOpt, InstallConsent{
		ConsentRequest: grantsWithScopes(mCrit1),
		PackageSHA256:  pkg.SHA256Hex(pCrit1),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rollout.Enable(ctx, "mkt_crit", e.admin); err != nil {
		t.Fatal(err)
	}
	mCrit2 := pkgtest.Guard("mkt_crit", "1.0.1", "sub2api")
	if upg, err := e.svc.Upload(ctx, pkgtest.Build(mCrit2, pkgtest.Key{}), e.limited, mktOpt); err != nil || upg.ConsentStatus != ConsentApproved {
		t.Fatalf("ordinary admin market upgrade carrying critical grant: rev=%+v err=%v", upg, err)
	}

	dir1 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir1, "sys_bi-0.1.0.s2plugin"), pkgtest.Build(pkgtest.Guard("sys_bi", "0.1.0", "sub2api"), pkgtest.Key{}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, dir1, log); err != nil {
		t.Fatalf("EnsureBuiltin 0.1.0: %v", err)
	}
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "sys_bi-0.2.0.s2plugin"), pkgtest.Build(pkgtest.Guard("sys_bi", "0.2.0", "sub2api"), pkgtest.Key{}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, dir2, log); err != nil {
		t.Fatalf("EnsureBuiltin 0.2.0: %v", err)
	}
	if !slices.Contains(e.rollout.upgraded, "sys_bi@0.2.0") {
		t.Fatalf("expected sys_bi@0.2.0 upgrade, got %v", e.rollout.upgraded)
	}
}

// An early unsigned plugin (plugins.publisher_id IS NULL) uninstalled into
// plugin_key_retirements with publisher_id IS NULL can be previewed and
// reinstalled cleanly, claiming the retired key for its publisher just like
// upgrading an installed NULL-publisher plugin does.
func TestNullPublisherRetiredKeyReclaimedOnReinstall(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	v1 := pkgtest.Build(pkgtest.Minimal("legacy_uns", "1.0.0", "sub2api"), pkgtest.Key{})
	if _, err := e.svc.Upload(ctx, v1, e.admin, UploadOptions{Source: "upload"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Consent(ctx, "legacy_uns", "1.0.0", ConsentRequest{}, e.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.SQL.ExecContext(ctx, `UPDATE plugins SET publisher_id = NULL WHERE key = 'legacy_uns'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Uninstall(ctx, "legacy_uns", UninstallOptions{}, e.admin); err != nil {
		t.Fatal(err)
	}
	var retiredPub *int64
	if err := e.db.SQL.QueryRowContext(ctx, `SELECT publisher_id FROM plugin_key_retirements WHERE plugin_key = 'legacy_uns'`).Scan(&retiredPub); err != nil || retiredPub != nil {
		t.Fatalf("retired publisher_id = %v, err=%v; want nil", retiredPub, err)
	}

	v2 := pkgtest.Build(pkgtest.Minimal("legacy_uns", "1.1.0", "sub2api"), pkgtest.Key{})
	if _, err := e.svc.ReviewPackage(ctx, v2, e.admin, UploadOptions{Source: "upload"}); err != nil {
		t.Fatalf("ReviewPackage after NULL-publisher uninstall: %v", err)
	}
	if _, err := e.svc.Upload(ctx, v2, e.admin, UploadOptions{Source: "upload"}); err != nil {
		t.Fatalf("Upload reinstall after NULL-publisher uninstall: %v", err)
	}
	if err := e.db.SQL.QueryRowContext(ctx, `SELECT publisher_id FROM plugin_key_retirements WHERE plugin_key = 'legacy_uns'`).Scan(&retiredPub); err != nil || retiredPub == nil || *retiredPub == 0 {
		t.Fatalf("claimed retired publisher_id = %v, err=%v; want non-null", retiredPub, err)
	}
}
