package install

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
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

type staticLiveNodes struct {
	core.NodeRegistry
	nodes []core.NodeStatus
}

func (n staticLiveNodes) LiveNodes(context.Context) ([]core.NodeStatus, error) { return n.nodes, nil }

func TestEnsureBuiltinUnmarksRemovedPluginGuardsMisClearAndHandlesRollingAndRollback(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	log := testLogger(t)

	fullDir := t.TempDir()
	keepPkg := pkgtest.Build(pkgtest.Minimal("keep_bi", "0.1.0", "sub2api"), e.root)
	dropPkg := pkgtest.Build(pkgtest.Minimal("drop_bi", "0.1.0", "sub2api"), e.root)
	if err := os.WriteFile(filepath.Join(fullDir, "keep_bi-0.1.0.s2plugin"), keepPkg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fullDir, "drop_bi-0.1.0.s2plugin"), dropPkg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, fullDir, log); err != nil {
		t.Fatal(err)
	}

	pluginState := func(key string) (status string, builtin bool, active string) {
		t.Helper()
		var act *string
		if err := e.db.SQL.QueryRowContext(ctx, `SELECT status, builtin, active_version FROM plugins WHERE key = $1`, key).
			Scan(&status, &builtin, &act); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if act != nil {
			active = *act
		}
		return status, builtin, active
	}

	if st, bi, act := pluginState("drop_bi"); st != StatusEnabled || !bi || act != "0.1.0" {
		t.Fatalf("initial drop_bi: status=%s builtin=%v active=%s", st, bi, act)
	}

	// 1. Mis-clear guards: empty config, missing dir, empty dir, unreadable install-only.txt,
	// and a corrupt .s2plugin alongside a valid one must all leave drop_bi builtin=true.
	trimmedDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(trimmedDir, "keep_bi-0.1.0.s2plugin"), keepPkg, 0o644); err != nil {
		t.Fatal(err)
	}
	corruptDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(corruptDir, "keep_bi-0.1.0.s2plugin"), keepPkg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "drop_bi-bad.s2plugin"), []byte("not-a-zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	badInstallOnlyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badInstallOnlyDir, "keep_bi-0.1.0.s2plugin"), keepPkg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(badInstallOnlyDir, InstallOnlyFile), 0o755); err != nil {
		t.Fatal(err)
	}

	emptyDir := t.TempDir()
	for _, guardDir := range []string{"", filepath.Join(t.TempDir(), "missing"), emptyDir, corruptDir, badInstallOnlyDir} {
		_ = e.svc.EnsureBuiltin(ctx, guardDir, log)
		if _, bi, _ := pluginState("drop_bi"); !bi {
			t.Fatalf("mis-cleared builtin flag for guardDir=%q", guardDir)
		}
	}
	emptyReq, err := e.svc.BuiltinRequirements(emptyDir)
	if err != nil || len(emptyReq) != 0 {
		t.Fatalf("empty BuiltinRequirements: %v %v", emptyReq, err)
	}
	if ok, err := e.svc.BuiltinsInstalled(ctx, emptyReq); err != nil || !ok {
		t.Fatalf("empty BuiltinsInstalled = %v, %v; want true", ok, err)
	}

	// 2. Mixed-version rolling upgrade guard: while an older node is live, do not oscillate.
	e.svc.d.Nodes = staticLiveNodes{nodes: []core.NodeStatus{
		{NodeID: "node-new", BootID: "b1", HostVersion: testHostVersion},
		{NodeID: "node-old", BootID: "b2", HostVersion: "0.1.289"},
	}}
	wantTrimmed, err := e.svc.BuiltinRequirements(trimmedDir)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := e.svc.BuiltinsInstalled(ctx, wantTrimmed); err != nil || !ok {
		t.Fatalf("mixed-version BuiltinsInstalled = %v, %v; want true (deferred)", ok, err)
	}
	if ok, err := e.svc.BuiltinsCommitted(ctx, wantTrimmed); err != nil || ok {
		t.Fatalf("mixed-version BuiltinsCommitted = %v, %v; want false (not yet converged)", ok, err)
	}
	if err := e.svc.EnsureBuiltin(ctx, trimmedDir, log); err != nil {
		t.Fatal(err)
	}
	if _, bi, _ := pluginState("drop_bi"); !bi {
		t.Fatal("unmarked builtin while older node was still live")
	}

	// 3. Once all live nodes run >= HostVersion, startup reconciliation triggers and clears builtin=false.
	e.svc.d.Nodes = staticLiveNodes{nodes: []core.NodeStatus{
		{NodeID: "node-1", BootID: "b1", HostVersion: testHostVersion, OS: runtime.GOOS, Arch: runtime.GOARCH},
		{NodeID: "node-2", BootID: "b3", HostVersion: testHostVersion, OS: runtime.GOOS, Arch: runtime.GOARCH},
	}}
	if ok, err := e.svc.BuiltinsReady(ctx, wantTrimmed, builtinTestGeneration{version: "0.1.0"}); err != nil || !ok {
		t.Fatalf("BuiltinsReady blocked by removed builtin: %v, %v", ok, err)
	}
	if ok, err := e.svc.BuiltinsInstalled(ctx, wantTrimmed); err != nil || ok {
		t.Fatalf("BuiltinsInstalled before unmark = %v, %v; want false", ok, err)
	}
	if ok, err := e.svc.BuiltinsCommitted(ctx, wantTrimmed); err != nil || ok {
		t.Fatalf("BuiltinsCommitted before unmark = %v, %v; want false", ok, err)
	}
	if err := e.svc.EnsureBuiltin(ctx, trimmedDir, log); err != nil {
		t.Fatal(err)
	}
	if st, bi, act := pluginState("drop_bi"); st != StatusEnabled || bi || act != "0.1.0" {
		t.Fatalf("after unmark drop_bi: status=%s builtin=%v active=%s", st, bi, act)
	}
	if _, bi, _ := pluginState("keep_bi"); !bi {
		t.Fatal("keep_bi lost builtin flag")
	}
	if ok, err := e.svc.BuiltinsInstalled(ctx, wantTrimmed); err != nil || !ok {
		t.Fatalf("BuiltinsInstalled after unmark = %v, %v; want true", ok, err)
	}
	if ok, err := e.svc.BuiltinsCommitted(ctx, wantTrimmed); err != nil || !ok {
		t.Fatalf("BuiltinsCommitted after unmark = %v, %v; want true", ok, err)
	}

	// 4. Manual unsigned upgrade succeeds, and rollback to old bundle re-marks builtin without downgrading.
	rev, err := e.svc.Upload(ctx, pkgtest.Build(pkgtest.Minimal("drop_bi", "0.2.0", "sub2api"), pkgtest.Key{}), e.admin, UploadOptions{Source: "upload"})
	if err != nil || rev.ConsentStatus != ConsentApproved {
		t.Fatalf("manual unsigned upgrade upload: err=%v rev=%+v", err, rev)
	}
	if _, err := e.db.SQL.ExecContext(ctx, `UPDATE plugins SET active_version = '0.2.0' WHERE key = 'drop_bi'`); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EnsureBuiltin(ctx, fullDir, log); err != nil {
		t.Fatalf("rollback EnsureBuiltin: %v", err)
	}
	if st, bi, act := pluginState("drop_bi"); st != StatusEnabled || !bi || act != "0.2.0" {
		t.Fatalf("after rollback: status=%s builtin=%v active=%s", st, bi, act)
	}

	// 5. Removing again clears builtin=false and allows uninstallation.
	e.svc.d.Nodes = emptyNodes{}
	if err := e.svc.EnsureBuiltin(ctx, trimmedDir, log); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Uninstall(ctx, "keep_bi", UninstallOptions{Purge: true}, e.admin); core.AsError(err).Code != core.ErrPermissionDenied.Code {
		t.Fatalf("still-bundled keep_bi should block uninstall: %v", err)
	}
	if _, err := e.svc.Uninstall(ctx, "drop_bi", UninstallOptions{Purge: true}, e.admin); err != nil {
		t.Fatalf("uninstall unbundled drop_bi: %v", err)
	}
	var count int
	if err := e.db.SQL.QueryRowContext(ctx, `SELECT count(*) FROM plugins WHERE key = 'drop_bi'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("drop_bi rows left = %d, err = %v", count, err)
	}
}
