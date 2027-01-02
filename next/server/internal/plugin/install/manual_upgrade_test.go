package install

import (
	"context"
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

// Manual upload upgrades must verify that the operator holds the grant
// permissions for carried-over high/critical/unconfined-db.schema host
// permissions too; market upgrades continue carrying over without re-checking.
func TestManualUploadUpgradeChecksCarriedGrantPermissions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	var installOnly int64
	if err := e.db.SQL.QueryRowContext(ctx, `INSERT INTO users (email, password_hash) VALUES ('install-only@x', 'x') RETURNING id`).Scan(&installOnly); err != nil {
		t.Fatal(err)
	}
	e.authz.perms[installOnly] = map[string]bool{"plugin:install": true}

	critManifest := func(ver string) *manifest.Manifest {
		return pkgtest.Guard("crit_app", ver, "sub2api")
	}

	// Install and activate 1.0.0 as admin (holds plugin:grant:critical and plugin:grant:high).
	m1 := critManifest("1.0.0")
	if _, err := e.svc.Upload(ctx, pkgtest.Build(m1, pkgtest.Key{}), e.admin, UploadOptions{Source: "upload"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Consent(ctx, "crit_app", "1.0.0", grantsWithScopes(m1), e.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.SQL.ExecContext(ctx, `UPDATE plugins SET status = 'enabled', active_version = '1.0.0' WHERE key = 'crit_app'`); err != nil {
		t.Fatal(err)
	}

	// 1. One-step manual upload upgrade (InstallWithConsent) with carried critical grant:
	// rejected for installOnly and e.limited (who lacks PermGrantCritical), undone cleanly.
	v2 := pkgtest.Build(critManifest("1.0.1"), pkgtest.Key{})
	rev, err := e.svc.ReviewPackage(ctx, v2, e.limited, UploadOptions{Source: "upload"})
	if err != nil {
		t.Fatal(err)
	}
	for _, actor := range []int64{installOnly, e.limited} {
		_, err := e.svc.InstallWithConsent(ctx, v2, actor, UploadOptions{Source: "upload"}, InstallConsent{PackageSHA256: rev.PackageSHA256})
		if ce := core.AsError(err); ce == nil || ce.Code != core.ErrPermissionDenied.Code || ce.Details["permission"] != PermGrantCritical {
			t.Fatalf("actor=%d InstallWithConsent carried critical = %v", actor, err)
		}
	}

	// 2. Two-step manual upload (Upload without consent) does not auto-carry-over for
	// e.limited: leaves version in awaiting_consent, and Consent rejects e.limited.
	upRev, err := e.svc.Upload(ctx, v2, e.limited, UploadOptions{Source: "upload"})
	if err != nil || upRev.ConsentStatus != ConsentAwaiting {
		t.Fatalf("two-step Upload by e.limited = %+v, err=%v; want awaiting_consent", upRev, err)
	}
	if _, err := e.svc.Consent(ctx, "crit_app", "1.0.1", ConsentRequest{}, e.limited); core.AsError(err) == nil || core.AsError(err).Details["permission"] != PermGrantCritical {
		t.Fatalf("Consent by e.limited = %v", err)
	}
	if _, err := e.svc.Consent(ctx, "crit_app", "1.0.1", ConsentRequest{}, e.admin); err != nil {
		t.Fatalf("Consent by e.admin: %v", err)
	}

	// 3. Market upgrade (Indexed != nil) carrying over critical grants still succeeds for installOnly.
	v3 := pkgtest.Build(critManifest("1.0.2"), pkgtest.Key{})
	offIdx := &pkg.IndexedPublisher{Name: "sub2api", Trust: pkg.TrustOfficial, Status: pkg.PublisherActive}
	mktRev, err := e.svc.Upload(ctx, v3, installOnly, UploadOptions{Source: "market:1", Indexed: offIdx})
	if err != nil || mktRev.ConsentStatus != ConsentApproved {
		t.Fatalf("market upgrade carry-over = %+v, err=%v", mktRev, err)
	}

	// 4. Carried-over high permission (gateway.hook + db.schema) on manual upload requires
	// PermGrantHigh, and non-official carried-over db.schema requires plugin:grant:db_schema_unconfined.
	highManifest := func(ver string) *manifest.Manifest {
		m := critManifest(ver)
		m.Key = "high_app"
		m.Publisher = "acme"
		m.HostUICompat = ""
		m.UI = nil
		m.HostPermissions = slices.DeleteFunc(m.HostPermissions, func(hp manifest.HostPermission) bool {
			return hp.ID == "ui.native" || hp.ID == "ui.menu"
		})
		return m
	}
	e.authz.perms[e.admin]["plugin:grant:db_schema_unconfined"] = true
	hm1 := highManifest("1.0.0")
	if _, err := e.svc.Upload(ctx, pkgtest.Build(hm1, pkgtest.Key{}), e.admin, UploadOptions{Source: "upload"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Consent(ctx, "_acme__high_app", "1.0.0", grantsWithScopes(hm1), e.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.SQL.ExecContext(ctx, `UPDATE plugins SET status = 'enabled', active_version = '1.0.0' WHERE key = '_acme__high_app'`); err != nil {
		t.Fatal(err)
	}
	hv2 := pkgtest.Build(highManifest("1.0.1"), pkgtest.Key{})
	hrev, err := e.svc.ReviewPackage(ctx, hv2, installOnly, UploadOptions{Source: "upload"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.InstallWithConsent(ctx, hv2, e.limited, UploadOptions{Source: "upload"}, InstallConsent{PackageSHA256: hrev.PackageSHA256}); errCode(err) != core.ErrPermissionDenied.Code {
		t.Fatalf("e.limited without db_schema_unconfined = %v", err)
	}
	e.authz.perms[installOnly]["plugin:grant:db_schema_unconfined"] = true
	_, err = e.svc.InstallWithConsent(ctx, hv2, installOnly, UploadOptions{Source: "upload"}, InstallConsent{PackageSHA256: hrev.PackageSHA256})
	if ce := core.AsError(err); ce == nil || ce.Details["permission"] != PermGrantHigh {
		t.Fatalf("installOnly without PermGrantHigh = %v", err)
	}
	e.authz.perms[e.limited]["plugin:grant:db_schema_unconfined"] = true
	if _, err := e.svc.InstallWithConsent(ctx, hv2, e.limited, UploadOptions{Source: "upload"}, InstallConsent{PackageSHA256: hrev.PackageSHA256}); err != nil {
		t.Fatalf("e.limited with PermGrantHigh + db_schema_unconfined: %v", err)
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

// carryOverConsent converts only insufficient host grant permissions into
// awaiting_consent; any other permission_denied error during auto-consent must
// still be returned to the caller.
func TestCarryOverConsentOnlyDefersInsufficientGrantRights(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	v1 := pkgtest.Minimal("carry_err", "1.0.0", "sub2api")
	if _, err := e.svc.Upload(ctx, pkgtest.Build(v1, pkgtest.Key{}), e.admin, UploadOptions{Source: "upload"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Consent(ctx, "carry_err", "1.0.0", ConsentRequest{}, e.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.SQL.ExecContext(ctx, `UPDATE plugins SET status = 'enabled', active_version = '1.0.0' WHERE key = 'carry_err'`); err != nil {
		t.Fatal(err)
	}

	// Add a low-risk user permission with default role grant so RoleGrantsNeedConsent
	// is false and carryOverConsent reaches checkGrantable -> CanGrantToRoles.
	v2 := pkgtest.Minimal("carry_err", "1.0.1", "sub2api")
	v2.UserPermissions = []manifest.UserPermission{{
		Key:      "items:read",
		Label:    manifest.LocalizedText{"en": "Read items"},
		Risk:     manifest.RiskLow,
		Defaults: map[string]manifest.RoleDefault{"operator": {Unscoped: true}},
	}}
	e.perms.denyRoles = core.ErrPermissionDenied.WithMessage("you cannot assign or revoke this role")
	defer func() { e.perms.denyRoles = nil }()

	_, err := e.svc.Upload(ctx, pkgtest.Build(v2, pkgtest.Key{}), e.admin, UploadOptions{Source: "upload"})
	if ce := core.AsError(err); ce == nil || ce.Code != core.ErrPermissionDenied.Code {
		t.Fatalf("Upload with non-grant permission_denied = %v; want permission_denied error", err)
	}
}
