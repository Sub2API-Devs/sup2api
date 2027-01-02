package install

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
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

// Case 1: Operators with only plugin:install, or ordinary admins with
// plugin:install + plugin:manage + plugin:grant:high (lacking superOnly
// plugin:grant:critical), are refused with 403 before any row is written when
// manually uploading: third-party packages, packages claiming sub2api,
// reduced-permission upgrades of active plugins, or first/next versions of
// built-in plugins.
func TestManualUploadRequiresSuperadminGrantCritical(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	log := testLogger(t)

	var installOnly, ordinaryAdmin int64
	if err := e.db.SQL.QueryRowContext(ctx, `INSERT INTO users (email, password_hash) VALUES ('install-only@x', 'x') RETURNING id`).Scan(&installOnly); err != nil {
		t.Fatal(err)
	}
	if err := e.db.SQL.QueryRowContext(ctx, `INSERT INTO users (email, password_hash) VALUES ('ordinary-admin@x', 'x') RETURNING id`).Scan(&ordinaryAdmin); err != nil {
		t.Fatal(err)
	}
	e.authz.perms[installOnly] = map[string]bool{"plugin:install": true}
	e.authz.perms[ordinaryAdmin] = map[string]bool{
		"plugin:install": true, "plugin:manage": true, PermGrantHigh: true,
		"role:define": true, "role:read": true,
	}

	// Seed an active manually installed plugin (active_app@1.0.0) and an active
	// built-in plugin (builtin_cur@0.1.0).
	activeM := pkgtest.Guard("active_app", "1.0.0", "sub2api")
	activePkg := pkgtest.Build(activeM, pkgtest.Key{})
	if _, err := e.svc.InstallWithConsent(ctx, activePkg, e.admin, UploadOptions{Source: "upload"}, InstallConsent{
		ConsentRequest: grantsWithScopes(activeM),
		PackageSHA256:  pkg.SHA256Hex(activePkg),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rollout.Enable(ctx, "active_app", e.admin); err != nil {
		t.Fatal(err)
	}
	biDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(biDir, "builtin_cur-0.1.0.s2plugin"), pkgtest.Build(pkgtest.Guard("builtin_cur", "0.1.0", "sub2api"), pkgtest.Key{}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, biDir, log); err != nil {
		t.Fatal(err)
	}

	type counts struct{ plugins, versions, publishers, audits int }
	snapshot := func() counts {
		var c counts
		for _, q := range []struct {
			sql string
			dst *int
		}{
			{`SELECT count(*) FROM plugins`, &c.plugins},
			{`SELECT count(*) FROM plugin_versions`, &c.versions},
			{`SELECT count(*) FROM publishers`, &c.publishers},
			{`SELECT count(*) FROM audit_logs`, &c.audits},
		} {
			if err := e.db.SQL.QueryRowContext(ctx, q.sql).Scan(q.dst); err != nil {
				t.Fatal(err)
			}
		}
		return c
	}
	before := snapshot()

	cases := []struct {
		name string
		data []byte
	}{
		{"third-party package", pkgtest.Build(pkgtest.Minimal("tp_pkg", "1.0.0", "acme"), pkgtest.Key{})},
		{"self-declared sub2api package", pkgtest.Build(pkgtest.Minimal("fp_pkg", "1.0.0", "sub2api"), pkgtest.Key{})},
		{"reduced-permission upgrade of active plugin", pkgtest.Build(pkgtest.Minimal("active_app", "1.0.1", "sub2api"), pkgtest.Key{})},
		{"first version of built-in plugin", pkgtest.Build(pkgtest.Minimal("future_bi", "0.1.0", "sub2api"), pkgtest.Key{})},
		{"next version of active built-in plugin", pkgtest.Build(pkgtest.Minimal("builtin_cur", "0.2.0", "sub2api"), pkgtest.Key{})},
	}

	check403 := func(who, op, name string, err error) {
		t.Helper()
		ce := core.AsError(err)
		if ce == nil || ce.Status != 403 || ce.Code != core.ErrPermissionDenied.Code ||
			ce.Details["permission"] != PermGrantCritical || ce.Details["reason"] != "manual_upload_superadmin" {
			t.Fatalf("%s %s (%s) = %v; want 403 manual_upload_superadmin", who, op, name, err)
		}
	}

	for _, actor := range []struct {
		name string
		id   int64
	}{
		{"installOnly", installOnly},
		{"ordinaryAdmin", ordinaryAdmin},
	} {
		for _, tc := range cases {
			for _, src := range []string{"upload", "", "market:spoofed"} {
				_, err := e.svc.ReviewPackage(ctx, tc.data, actor.id, UploadOptions{Source: src})
				check403(actor.name, "ReviewPackage/"+src, tc.name, err)
				_, err = e.svc.Upload(ctx, tc.data, actor.id, UploadOptions{Source: src})
				check403(actor.name, "Upload/"+src, tc.name, err)
				_, err = e.svc.InstallWithConsent(ctx, tc.data, actor.id, UploadOptions{Source: src}, InstallConsent{PackageSHA256: pkg.SHA256Hex(tc.data)})
				check403(actor.name, "InstallWithConsent/"+src, tc.name, err)
			}
		}
	}

	if after := snapshot(); after != before {
		t.Fatalf("refused manual uploads mutated DB: before=%+v after=%+v", before, after)
	}
}

// Case 2: Superadmin (holding plugin:grant:critical) can manually upload,
// approve, enable, and upgrade packages normally, including manually upgrading
// and uninstalling codex after its built-in flag is cleared.
func TestSuperadminManualUploadAndUnbundledCodexLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	log := testLogger(t)

	// Start with codex bundled alongside keep_bi, then boot an image without codex.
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

	// Superadmin manually uploads codex 0.9.13, carries over consent, upgrades, and uninstalls.
	codex0913 := pkgtest.Build(pkgtest.Guard("codex", "0.9.13", "sub2api"), pkgtest.Key{})
	if _, err := e.svc.ReviewPackage(ctx, codex0913, e.admin, UploadOptions{Source: "upload"}); err != nil {
		t.Fatalf("superadmin ReviewPackage codex 0.9.13: %v", err)
	}
	rev, err := e.svc.Upload(ctx, codex0913, e.admin, UploadOptions{Source: "upload"})
	if err != nil || rev.ConsentStatus != ConsentApproved {
		t.Fatalf("superadmin Upload codex 0.9.13: rev=%+v err=%v", rev, err)
	}
	if _, err := e.rollout.Upgrade(ctx, "codex", "0.9.13", e.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Uninstall(ctx, "codex", UninstallOptions{Purge: true}, e.admin); err != nil {
		t.Fatalf("superadmin Uninstall codex: %v", err)
	}
}

// Case 3: Ordinary admin market installs/upgrades and system built-in
// installs/upgrades remain completely unaffected.
func TestOrdinaryAdminMarketInstallAndSystemBuiltinUnaffected(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	log := testLogger(t)

	// 1. Ordinary admin (e.limited: plugin:install + plugin:grant:high, no plugin:grant:critical)
	// installs and upgrades from the market, including carrying over an existing critical grant.
	m1 := pkgtest.Guard("mkt_ok", "1.0.0", "sub2api")
	m1NoCrit := pkgtest.Guard("mkt_ok", "1.0.0", "sub2api")
	m1NoCrit.HostUICompat = ""
	m1NoCrit.UI = nil
	m1NoCrit.HostPermissions = slices.DeleteFunc(m1NoCrit.HostPermissions, func(hp manifest.HostPermission) bool {
		return hp.ID == "ui.native" || hp.ID == "ui.menu"
	})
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
	p2 := pkgtest.Build(m1NoCrit, pkgtest.Key{})
	m2 := *m1NoCrit
	m2.Version = "1.0.1"
	p2 = pkgtest.Build(&m2, pkgtest.Key{})
	if upg, err := e.svc.Upload(ctx, p2, e.limited, mktOpt); err != nil || upg.ConsentStatus != ConsentApproved {
		t.Fatalf("ordinary admin market upgrade: rev=%+v err=%v", upg, err)
	}

	// Also verify market upgrade carrying over an already-granted critical permission (ui.native).
	pCrit1 := pkgtest.Build(m1, pkgtest.Key{})
	m1.Key = "mkt_crit"
	pCrit1 = pkgtest.Build(m1, pkgtest.Key{})
	if _, err := e.svc.InstallWithConsent(ctx, pCrit1, e.admin, mktOpt, InstallConsent{
		ConsentRequest: grantsWithScopes(m1),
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

	// 2. System built-in install (0.1.0) and upgrade (0.2.0) run without operator permissions.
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
