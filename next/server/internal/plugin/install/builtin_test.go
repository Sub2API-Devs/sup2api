package install

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg/pkgtest"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
)

func TestEnsureBuiltinInstallsEnablesAndBlocksUninstall(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	m := pkgtest.Guard("guard", "0.1.0", "sub2api")
	for i := range m.UserPermissions {
		m.UserPermissions[i].Defaults = map[string]manifest.RoleDefault{"operator": {Unscoped: true}, "user": {Unscoped: true}}
	}
	if err := os.WriteFile(filepath.Join(dir, "guard-0.1.0.s2plugin"), pkgtest.Build(m, e.root), 0o644); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)

	if err := e.svc.EnsureBuiltin(ctx, dir, log); err != nil {
		t.Fatal(err)
	}
	var status string
	var builtin bool
	var active *string
	if err := e.db.SQL.QueryRowContext(ctx, `SELECT status, builtin, active_version FROM plugins WHERE key = 'guard'`).
		Scan(&status, &builtin, &active); err != nil {
		t.Fatal(err)
	}
	if !builtin || status != StatusEnabled || active == nil || *active != "0.1.0" || len(e.rollout.enabled) != 1 {
		t.Fatalf("after ensure: status=%s builtin=%v active=%v enabled=%v", status, builtin, active, e.rollout.enabled)
	}
	// Every requested host permission is granted, including critical ones,
	// without an operator; new plugin permissions went to their manifest
	// defaults, not to a role the start names.
	grants, err := LoadGrants(ctx, e.db.Gorm, "guard")
	if err != nil {
		t.Fatal(err)
	}
	for _, hp := range m.HostPermissions {
		if g, ok := grants[hp.ID]; !ok || g.Status != GrantGranted {
			t.Fatalf("grant %s = %+v", hp.ID, g)
		}
	}
	if last := e.perms.syncs[len(e.perms.syncs)-1]; !slices.Equal(last.roles, []string{"operator", "supplier_agent", "user"}) {
		t.Fatalf("permission roles = %v", last.roles)
	}

	// Idempotent: a second start changes nothing.
	if err := e.svc.EnsureBuiltin(ctx, dir, log); err != nil {
		t.Fatal(err)
	}
	if len(e.rollout.enabled) != 1 {
		t.Fatalf("enabled twice: %v", e.rollout.enabled)
	}

	// Uninstall is refused, disabled or not; a disabled one stays disabled.
	if _, err := e.svc.Uninstall(ctx, "guard", UninstallOptions{Purge: true, PurgeAccounts: true}, e.admin); core.AsError(err).Code != core.ErrPermissionDenied.Code {
		t.Fatalf("uninstall enabled builtin: %v", err)
	}
	if _, err := e.rollout.Disable(ctx, "guard", e.admin, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Uninstall(ctx, "guard", UninstallOptions{}, e.admin); core.AsError(err).Code != core.ErrPermissionDenied.Code {
		t.Fatalf("uninstall disabled builtin: %v", err)
	}
	if len(e.accounts.purged) != 0 {
		t.Fatalf("builtin accounts purged: %v", e.accounts.purged)
	}
	if err := e.svc.EnsureBuiltin(ctx, dir, log); err != nil {
		t.Fatal(err)
	}
	_ = e.db.SQL.QueryRowContext(ctx, `SELECT status FROM plugins WHERE key = 'guard'`).Scan(&status)
	if status != StatusDisabled || len(e.rollout.enabled) != 1 || len(e.schemas.dropped) != 0 {
		t.Fatalf("after restart: status=%s enabled=%v dropped=%v", status, e.rollout.enabled, e.schemas.dropped)
	}
}

// A built-in the next image no longer carries (codex, grok_build and
// antigravity moved out) keeps running: starting that image neither disables
// nor downgrades it, the image does not wait for it, and an operator can
// still upload a newer version (approved at once: it asks for nothing new), which later starts keep.
func TestEnsureBuiltinLeavesAPluginTheImageNoLongerCarries(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	image := func(keys ...string) string {
		dir := t.TempDir()
		for _, key := range keys {
			data := pkgtest.Build(pkgtest.Guard(key, "0.1.0", "sub2api"), e.root)
			if err := os.WriteFile(filepath.Join(dir, key+"-0.1.0.s2plugin"), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	start := func(dir string) {
		t.Helper()
		if err := e.svc.EnsureBuiltin(ctx, dir, testLogger(t)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when, version string) {
		t.Helper()
		var status, active string
		if err := e.db.SQL.QueryRowContext(ctx, `SELECT status, active_version FROM plugins WHERE key = 'guard'`).Scan(&status, &active); err != nil {
			t.Fatal(err)
		}
		if status != StatusEnabled || active != version || len(e.rollout.disabled) != 0 || len(e.schemas.dropped) != 0 || len(e.accounts.purged) != 0 {
			t.Fatalf("%s: status=%s active=%s disabled=%v dropped=%v purged=%v", when, status, active, e.rollout.disabled, e.schemas.dropped, e.accounts.purged)
		}
	}

	start(image("guard"))
	check("bundled", "0.1.0")

	next := image() // the next image: no package of guard
	start(next)
	check("no longer bundled", "0.1.0")
	want, err := e.svc.BuiltinRequirements(next)
	if err != nil || len(want) != 0 {
		t.Fatalf("requirements = %v, %v", want, err)
	}
	for name, ready := range map[string]func() (bool, error){
		"installed": func() (bool, error) { return e.svc.BuiltinsInstalled(ctx, want) },
		"committed": func() (bool, error) { return e.svc.BuiltinsCommitted(ctx, want) },
	} {
		if ok, err := ready(); err != nil || !ok {
			t.Fatalf("%s = %v, %v", name, ok, err)
		}
	}

	newer := pkgtest.Build(pkgtest.Guard("guard", "0.2.0", "sub2api"), e.root)
	if _, err := e.svc.Upload(ctx, newer, e.admin, UploadOptions{}); err != nil {
		t.Fatalf("upload a newer version: %v", err)
	}
	var consent string
	if err := e.db.SQL.QueryRowContext(ctx, `SELECT consent_status FROM plugin_versions WHERE plugin_key = 'guard' AND version = '0.2.0'`).Scan(&consent); err != nil || consent != ConsentApproved {
		t.Fatalf("0.2.0 consent = %s, %v", consent, err)
	}
	check("uploaded, not upgraded yet", "0.1.0")

	// The rollout (rollout package) switches an approved version; the fake
	// one cannot, so its outcome is written here.
	if _, err := e.db.SQL.ExecContext(ctx, `UPDATE plugins SET active_version = '0.2.0' WHERE key = 'guard'`); err != nil {
		t.Fatal(err)
	}
	start(next)
	check("restart after the upgrade", "0.2.0")
}

// testLogger sends EnsureBuiltin's log to the test output: it logs, and does
// not return, the failure of a single package, so with a discarding logger a
// package that never installed reads as "the core did not enable it".
func testLogger(t *testing.T) *slog.Logger {
	return slog.New(slog.NewTextHandler(tlogWriter{t}, nil))
}

type tlogWriter struct{ t *testing.T }

func (w tlogWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}

// An install-only built-in is installed, approved and marked built-in, but
// never enabled by the core - on the first start or any later one - while a
// built-in next to it that is not listed is still enabled. The core used to
// enable every built-in on first install; that behaviour fails this test on
// the rollout.enabled assertions.
func TestEnsureBuiltinInstallOnlyStaysDisabledUntilAnOperatorEnablesIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	off := pkgtest.Guard("guard", "0.1.0", "sub2api")
	on := pkgtest.Guard("guard_on", "0.1.0", "sub2api")
	if err := os.WriteFile(filepath.Join(dir, "guard-0.1.0.s2plugin"), pkgtest.Build(off, e.root), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "guard_on-0.1.0.s2plugin"), pkgtest.Build(on, e.root), 0o644); err != nil {
		t.Fatal(err)
	}
	// CRLF, a comment and blank lines: the file is written on Linux by
	// build-go.sh but must not break when edited elsewhere.
	if err := os.WriteFile(filepath.Join(dir, InstallOnlyFile), []byte("# needs configuration first\r\n\r\n  guard  \r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := testLogger(t)

	state := func(key string) (string, bool, *string) {
		t.Helper()
		var status string
		var builtin bool
		var active *string
		if err := e.db.SQL.QueryRowContext(ctx, `SELECT status, builtin, active_version FROM plugins WHERE key = $1`, key).
			Scan(&status, &builtin, &active); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		return status, builtin, active
	}

	for start := 1; start <= 2; start++ {
		if err := e.svc.EnsureBuiltin(ctx, dir, log); err != nil {
			t.Fatal(err)
		}
		status, builtin, active := state("guard")
		if !builtin || status != StatusInstalled || active != nil {
			t.Fatalf("start %d: install-only builtin status=%s builtin=%v active=%v", start, status, builtin, active)
		}
		if len(e.rollout.enabled) != 1 || e.rollout.enabled[0] != "guard_on" {
			t.Fatalf("start %d: the core enabled %v, want only guard_on", start, e.rollout.enabled)
		}
		if status, _, _ := state("guard_on"); status != StatusEnabled {
			t.Fatalf("start %d: unlisted builtin status=%s, want enabled", start, status)
		}
	}
	// Installed means ready to enable: the host permissions are already
	// granted, so the operator's enable needs no consent step.
	grants, err := LoadGrants(ctx, e.db.Gorm, "guard")
	if err != nil {
		t.Fatal(err)
	}
	for _, hp := range off.HostPermissions {
		if g, ok := grants[hp.ID]; !ok || g.Status != GrantGranted {
			t.Fatalf("grant %s = %+v", hp.ID, g)
		}
	}
	// Still built-in: it cannot be uninstalled either.
	if _, err := e.svc.Uninstall(ctx, "guard", UninstallOptions{}, e.admin); core.AsError(err).Code != core.ErrPermissionDenied.Code {
		t.Fatalf("uninstall install-only builtin: %v", err)
	}

	// The operator enables it; later starts leave that choice alone.
	if _, err := e.rollout.Enable(ctx, "guard", e.admin); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, dir, log); err != nil {
		t.Fatal(err)
	}
	if status, _, active := state("guard"); status != StatusEnabled || active == nil || *active != "0.1.0" {
		t.Fatalf("after operator enable and restart: status=%s active=%v", status, active)
	}
}

// An install-only list that cannot be read is not an empty list: reading it
// as empty would enable, on every deployment, the plugins meant to stay off.
// Nothing is installed until it is fixed.
func TestEnsureBuiltinUnreadableInstallOnlyInstallsNothing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "guard-0.1.0.s2plugin"), pkgtest.Build(pkgtest.Guard("guard", "0.1.0", "sub2api"), e.root), 0o644); err != nil {
		t.Fatal(err)
	}
	// A directory where the file should be: ReadFile fails, but not with ErrNotExist.
	if err := os.Mkdir(filepath.Join(dir, InstallOnlyFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, dir, testLogger(t)); err == nil {
		t.Fatal("EnsureBuiltin accepted an unreadable " + InstallOnlyFile)
	}
	var n int
	if err := e.db.SQL.QueryRowContext(ctx, `SELECT count(*) FROM plugins WHERE key = 'guard'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 || len(e.rollout.enabled) != 0 {
		t.Fatalf("installed %d, enabled %v with an unreadable list", n, e.rollout.enabled)
	}
}

// An unapproved manual upload squatting the next version (or first version) of
// a built-in plugin must never be approved under system identity: EnsureBuiltin
// replaces the unapproved row with the image's built-in package and activates
// the built-in one, while leaving an already-approved same-version package with
// different content untouched.
func TestEnsureBuiltinReplacesUnapprovedSquattedVersionAndKeepsApproved(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	log := testLogger(t)

	var installOnly int64
	if err := e.db.SQL.QueryRowContext(ctx, `INSERT INTO users (email, password_hash) VALUES ('squatter@x', 'x') RETURNING id`).Scan(&installOnly); err != nil {
		t.Fatal(err)
	}
	e.authz.perms[installOnly] = map[string]bool{"plugin:install": true}

	dirV1 := t.TempDir()
	real010 := pkgtest.Build(pkgtest.Guard("guard", "0.1.0", "sub2api"), pkgtest.Key{})
	if err := os.WriteFile(filepath.Join(dirV1, "guard-0.1.0.s2plugin"), real010, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, dirV1, log); err != nil {
		t.Fatal(err)
	}

	// 1. Squatter with only plugin:install pre-uploads a fake guard@0.2.0 and a fake new_bi@0.1.0.
	fake020M := pkgtest.Guard("guard", "0.2.0", "sub2api")
	fake020M.Name = map[string]string{"en": "Fake Squatted Guard"}
	fake020 := pkgtest.Build(fake020M, pkgtest.Key{})
	if rev, err := e.svc.Upload(ctx, fake020, installOnly, UploadOptions{Source: "upload"}); err != nil || rev.ConsentStatus != ConsentAwaiting {
		t.Fatalf("squat guard 0.2.0: rev=%+v err=%v", rev, err)
	}
	fakeNewM := pkgtest.Guard("new_bi", "0.1.0", "sub2api")
	fakeNewM.Name = map[string]string{"en": "Fake New Builtin"}
	fakeNew := pkgtest.Build(fakeNewM, pkgtest.Key{})
	if rev, err := e.svc.Upload(ctx, fakeNew, installOnly, UploadOptions{Source: "upload"}); err != nil || rev.ConsentStatus != ConsentAwaiting {
		t.Fatalf("squat new_bi 0.1.0: rev=%+v err=%v", rev, err)
	}

	// Image upgrades to genuine guard@0.2.0 and genuine new_bi@0.1.0.
	dirV2 := t.TempDir()
	real020 := pkgtest.Build(pkgtest.Guard("guard", "0.2.0", "sub2api"), pkgtest.Key{})
	realNew := pkgtest.Build(pkgtest.Guard("new_bi", "0.1.0", "sub2api"), pkgtest.Key{})
	if pkg.SHA256Hex(real020) == pkg.SHA256Hex(fake020) || pkg.SHA256Hex(realNew) == pkg.SHA256Hex(fakeNew) {
		t.Fatal("fake and real packages unexpectedly have identical sha256")
	}
	if err := os.WriteFile(filepath.Join(dirV2, "guard-0.2.0.s2plugin"), real020, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirV2, "new_bi-0.1.0.s2plugin"), realNew, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, dirV2, log); err != nil {
		t.Fatalf("EnsureBuiltin v2: %v", err)
	}

	for _, tc := range []struct {
		key, ver, wantSHA string
	}{
		{"guard", "0.2.0", pkg.SHA256Hex(real020)},
		{"new_bi", "0.1.0", pkg.SHA256Hex(realNew)},
	} {
		var gotSHA, consent string
		var uploadedBy *int64
		if err := e.db.SQL.QueryRowContext(ctx,
			`SELECT package_sha256, consent_status, uploaded_by FROM plugin_versions WHERE plugin_key = $1 AND version = $2`,
			tc.key, tc.ver).Scan(&gotSHA, &consent, &uploadedBy); err != nil {
			t.Fatalf("%s@%s: %v", tc.key, tc.ver, err)
		}
		if gotSHA != tc.wantSHA || consent != ConsentApproved || uploadedBy != nil {
			t.Fatalf("%s@%s: sha=%s (want %s) consent=%s uploaded_by=%v", tc.key, tc.ver, gotSHA, tc.wantSHA, consent, uploadedBy)
		}
	}
	if !slices.Contains(e.rollout.upgraded, "guard@0.2.0") || !slices.Contains(e.rollout.enabled, "new_bi") {
		t.Fatalf("upgraded=%v enabled=%v", e.rollout.upgraded, e.rollout.enabled)
	}

	// 2. An already-approved same-version package with different content is NOT replaced.
	custom030M := pkgtest.Guard("guard", "0.3.0", "sub2api")
	custom030M.Name = map[string]string{"en": "Approved Custom Guard"}
	custom030 := pkgtest.Build(custom030M, pkgtest.Key{})
	customSHA := pkg.SHA256Hex(custom030)
	if _, err := e.svc.InstallWithConsent(ctx, custom030, e.admin, UploadOptions{Source: "upload"}, InstallConsent{
		ConsentRequest: grantsWithScopes(custom030M),
		PackageSHA256:  customSHA,
	}); err != nil {
		t.Fatalf("approve custom 0.3.0: %v", err)
	}
	dirV3 := t.TempDir()
	builtin030 := pkgtest.Build(pkgtest.Guard("guard", "0.3.0", "sub2api"), pkgtest.Key{})
	if err := os.WriteFile(filepath.Join(dirV3, "guard-0.3.0.s2plugin"), builtin030, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, dirV3, log); err != nil {
		t.Fatalf("EnsureBuiltin v3: %v", err)
	}
	var keptSHA, keptConsent string
	if err := e.db.SQL.QueryRowContext(ctx,
		`SELECT package_sha256, consent_status FROM plugin_versions WHERE plugin_key = 'guard' AND version = '0.3.0'`).
		Scan(&keptSHA, &keptConsent); err != nil {
		t.Fatal(err)
	}
	if keptSHA != customSHA || keptConsent != ConsentApproved {
		t.Fatalf("approved 0.3.0 overwritten: sha=%s (want %s) consent=%s", keptSHA, customSHA, keptConsent)
	}

	// 3. System context bound to a built-in digest refuses to approve a row with another digest.
	tamperPkg := pkgtest.Build(pkgtest.Guard("tamper_bi", "0.1.0", "sub2api"), pkgtest.Key{})
	if _, err := e.svc.Upload(ctx, tamperPkg, installOnly, UploadOptions{Source: "upload"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Consent(withSystem(ctx, strings.Repeat("0", 64)), "tamper_bi", "0.1.0", grantsWithScopes(pkgtest.Guard("tamper_bi", "0.1.0", "sub2api")), 0); core.AsError(err) == nil || core.AsError(err).Code != core.ErrConflict.Code {
		t.Fatalf("system consent with mismatched sha = %v; want conflict", err)
	}
}
