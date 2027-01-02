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

func guardWithoutNativeUI(key, version, publisher string) *manifest.Manifest {
	m := pkgtest.Guard(key, version, publisher)
	m.HostUICompat = ""
	m.UI = nil
	m.HostPermissions = slices.DeleteFunc(m.HostPermissions, func(hp manifest.HostPermission) bool {
		return hp.ID == "ui.native" || hp.ID == "ui.menu"
	})
	return m
}

// The review says beforehand what the consent will ask for db.schema
// (needs_db_schema_unconfined, the same dbSchemaUnconfined the consent
// checks), and which user permissions the consent creates (new).
func TestReviewConsentFlags(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := pkgtest.Guard("guard", "0.1.0", "sub2api")
	if _, err := e.svc.Upload(ctx, pkgtest.Build(m, e.root), e.admin, fromMarket("1", "sub2api", pkg.TrustOfficial)); err != nil {
		t.Fatal(err)
	}
	review := func() *Review {
		t.Helper()
		r, err := e.svc.Review(ctx, "guard", "0.1.0", e.admin)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	// Official store-indexed publisher: no override needed.
	if r := review(); r.NeedsDBSchemaUnconfined {
		t.Fatal("official store-indexed plugin flagged")
	}
	// The catalog has one of the two permissions already: only the other is new.
	if _, err := e.db.SQL.ExecContext(ctx, `INSERT INTO permissions (key, module, label, source, plugin_key, status)
VALUES ('plugin.guard:`+m.UserPermissions[0].Key+`', 'plugin.guard', '{"en":"x"}', 'plugin', 'guard', 'active')`); err != nil {
		t.Fatal(err)
	}
	if r := review(); r.UserPermissions[0].New || !r.UserPermissions[1].New {
		t.Fatalf("new flags = %+v", r.UserPermissions)
	}

	// A verified (not official) store version: flagged, and the consent of a
	// caller without the override is refused.
	if _, err := e.db.SQL.ExecContext(ctx, `UPDATE plugin_versions SET trust_level = 'verified' WHERE plugin_key = 'guard'`); err != nil {
		t.Fatal(err)
	}
	if r := review(); !r.NeedsDBSchemaUnconfined {
		t.Fatal("verified plugin not flagged")
	}
	delete(e.authz.perms[e.admin], "plugin:grant:db_schema_unconfined")
	_, err := e.svc.Consent(ctx, "guard", "0.1.0", ConsentRequest{Grants: explicitGuardGrants()}, e.admin)
	if core.AsError(err).Code != core.ErrPermissionDenied.Code {
		t.Fatalf("consent without the override: %v", err)
	}
}

// Manual uploads (non-indexed, non-builtin) always treat the publisher as
// unverified for db.schema gating, requiring plugin:grant:db_schema_unconfined
// both when self-declaring sub2api and when declaring another publisher.
func TestManualUploadDBSchemaRequiresUnconfinedForOfficialAndThirdParty(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	for _, tc := range []struct {
		publisher string
		pluginKey string
	}{
		{publisher: "sub2api", pluginKey: "fp_db"},
		{publisher: "acme", pluginKey: "_acme__tp_db"},
	} {
		t.Run(tc.publisher, func(t *testing.T) {
			key := "fp_db"
			if tc.publisher != "sub2api" {
				key = "tp_db"
			}
			m := guardWithoutNativeUI(key, "1.0.0", tc.publisher)
			data := pkgtest.Build(m, pkgtest.Key{})

			prev, err := e.svc.ReviewPackage(ctx, data, e.limited, UploadOptions{Source: "upload"})
			if err != nil || !prev.NeedsDBSchemaUnconfined {
				t.Fatalf("ReviewPackage(%s): needs=%v err=%v", tc.publisher, prev != nil && prev.NeedsDBSchemaUnconfined, err)
			}
			up, err := e.svc.Upload(ctx, data, e.limited, UploadOptions{Source: "upload"})
			if err != nil || !up.NeedsDBSchemaUnconfined {
				t.Fatalf("Upload(%s): needs=%v err=%v", tc.publisher, up != nil && up.NeedsDBSchemaUnconfined, err)
			}
			stored, err := e.svc.Review(ctx, tc.pluginKey, "1.0.0", e.limited)
			if err != nil || !stored.NeedsDBSchemaUnconfined {
				t.Fatalf("Review(%s): needs=%v err=%v", tc.publisher, stored != nil && stored.NeedsDBSchemaUnconfined, err)
			}

			// e.limited holds plugin:install + plugin:grant:high, but lacks plugin:grant:db_schema_unconfined.
			_, err = e.svc.Consent(ctx, tc.pluginKey, "1.0.0", grantsWithScopes(m), e.limited)
			if ce := core.AsError(err); ce == nil || ce.Code != core.ErrPermissionDenied.Code || ce.Details["permission"] != "plugin:grant:db_schema_unconfined" {
				t.Fatalf("Consent(%s) without db_schema_unconfined = %v", tc.publisher, err)
			}

			// e.admin holds plugin:grant:db_schema_unconfined and can approve.
			if _, err := e.svc.Consent(ctx, tc.pluginKey, "1.0.0", grantsWithScopes(m), e.admin); err != nil {
				t.Fatalf("Consent(%s) with db_schema_unconfined: %v", tc.publisher, err)
			}

			// Re-granting a revoked db.schema on a manual-upload version via SetGrant also requires db_schema_unconfined.
			if err := e.svc.RevokeGrant(ctx, tc.pluginKey, "db.schema", e.admin); err != nil {
				t.Fatalf("RevokeGrant(%s): %v", tc.publisher, err)
			}
			if _, err := e.svc.SetGrant(ctx, tc.pluginKey, "db.schema", nil, e.limited); core.AsError(err) == nil || core.AsError(err).Details["permission"] != "plugin:grant:db_schema_unconfined" {
				t.Fatalf("SetGrant(%s) without db_schema_unconfined = %v", tc.publisher, err)
			}
			if _, err := e.svc.SetGrant(ctx, tc.pluginKey, "db.schema", nil, e.admin); err != nil {
				t.Fatalf("SetGrant(%s) with db_schema_unconfined: %v", tc.publisher, err)
			}
		})
	}

	// Official store-indexed sub2api package with db.schema remains approvable by e.limited (plugin:grant:high only).
	mktM := guardWithoutNativeUI("mkt_db", "1.0.0", "sub2api")
	mktData := pkgtest.Build(mktM, pkgtest.Key{})
	mktOpt := fromMarket("1", "sub2api", pkg.TrustOfficial)
	mktPrev, err := e.svc.ReviewPackage(ctx, mktData, e.limited, mktOpt)
	if err != nil || mktPrev.NeedsDBSchemaUnconfined {
		t.Fatalf("store ReviewPackage: needs=%v err=%v", mktPrev != nil && mktPrev.NeedsDBSchemaUnconfined, err)
	}
	if _, err := e.svc.InstallWithConsent(ctx, mktData, e.limited, mktOpt, InstallConsent{
		ConsentRequest: grantsWithScopes(mktM),
		PackageSHA256:  pkg.SHA256Hex(mktData),
	}); err != nil {
		t.Fatalf("store InstallWithConsent by e.limited: %v", err)
	}
}
