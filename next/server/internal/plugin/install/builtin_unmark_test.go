package install

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg/pkgtest"
)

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

	// 2. Mixed-version guard: while any live node runs a different core version
	// (either older or newer than this node), defer unmarking to avoid oscillation.
	wantTrimmed, err := e.svc.BuiltinRequirements(trimmedDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, peerVer := range []string{"0.1.289", "99.0.0"} {
		e.svc.d.Nodes = staticLiveNodes{nodes: []core.NodeStatus{
			{NodeID: "node-self", BootID: "b1", HostVersion: testHostVersion, OS: runtime.GOOS, Arch: runtime.GOARCH},
			{NodeID: "node-peer", BootID: "b2", HostVersion: peerVer, OS: runtime.GOOS, Arch: runtime.GOARCH},
		}}
		if ok, err := e.svc.BuiltinsReady(ctx, wantTrimmed, builtinTestGeneration{version: "0.1.0"}); err != nil || !ok {
			t.Fatalf("peer=%s BuiltinsReady = %v, %v; want true", peerVer, ok, err)
		}
		if ok, err := e.svc.BuiltinsInstalled(ctx, wantTrimmed); err != nil || !ok {
			t.Fatalf("peer=%s mixed-version BuiltinsInstalled = %v, %v; want true (deferred)", peerVer, ok, err)
		}
		if ok, err := e.svc.BuiltinsCommitted(ctx, wantTrimmed); err != nil || ok {
			t.Fatalf("peer=%s mixed-version BuiltinsCommitted = %v, %v; want false (not yet converged)", peerVer, ok, err)
		}
		if err := e.svc.EnsureBuiltin(ctx, trimmedDir, log); err != nil {
			t.Fatalf("peer=%s EnsureBuiltin: %v", peerVer, err)
		}
		if _, bi, _ := pluginState("drop_bi"); !bi {
			t.Fatalf("unmarked builtin while peer running %s was live", peerVer)
		}
	}

	// 3. Once all live nodes run HostVersion, startup reconciliation triggers and clears builtin=false.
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
