package bridge

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func writeScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	path := filepath.Join(t.TempDir(), "cli.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

type syncBuffer struct {
	mu sync.Mutex
	sb strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.String()
}

func TestBinarySourceHasNoSearchPath(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	for _, path := range []string{missing, dir} {
		if _, err := Start(context.Background(), codexConfig(Config{CLIBin: path, StateDir: dir})); !errors.Is(err, ErrBinaryNotFound) || !strings.Contains(err.Error(), "CODEX_HUB_CLI_BIN") {
			t.Fatalf("CLIBin %q: err = %v, want ErrBinaryNotFound", path, err)
		}
	}
	// Neither PATH nor ./bin nor the former SUB2API_CODEX_CLI is consulted.
	cli := writeScript(t, `echo '{"addr":"x"}'; cat`)
	for _, rel := range []string{"sub2api-codex-cli", filepath.Join("bin", "sub2api-codex-cli")} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(cli, filepath.Join(dir, rel)); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	t.Setenv("PATH", dir)
	t.Setenv("SUB2API_CODEX_CLI", cli)
	if _, err := Start(context.Background(), codexConfig(Config{StateDir: dir})); !errors.Is(err, ErrBinaryNotFound) || !strings.Contains(err.Error(), "embedcli") {
		t.Fatalf("err = %v, want ErrBinaryNotFound naming -tags embedcli", err)
	}
}

// A helper that prints its ready banner and crashes right after must not look healthy.
func TestHealthReportsCrashLoopAfterReadyBanner(t *testing.T) {
	logs := &syncBuffer{}
	client, err := Start(context.Background(), codexConfig(Config{
		CLIBin: writeScript(t, `echo '{"network":"unix","addr":"/nowhere","version":"crash"}'; exit 7`),
		Logger: slog.New(slog.NewTextHandler(logs, nil)),
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	waitUntil(t, "an unhealthy report", func() bool { return !client.Health().Healthy })
	for range 20 { // and it stays unhealthy across respawns
		if h := client.Health(); h.Healthy || !strings.Contains(h.Message, "exit status 7") {
			t.Fatalf("health during the crash loop = %+v", h)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if out := logs.String(); !strings.Contains(out, "source=explicit") || !strings.Contains(out, "version=crash") {
		t.Fatalf("start log lacks source or version: %s", out)
	}
}

func TestHealthRecoversOnlyAfterStableUptime(t *testing.T) {
	client, err := Start(context.Background(), codexConfig(Config{CLIBin: writeScript(t, `echo '{"network":"unix","addr":"/nowhere"}'; exec cat >/dev/null`)}))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	setState := func(failures int, uptime time.Duration) {
		client.sup.mu.Lock()
		defer client.sup.mu.Unlock()
		client.sup.failures, client.sup.startedAt = failures, time.Now().Add(-uptime)
	}
	if h := client.Health(); !h.Healthy {
		t.Fatalf("health after a first start = %+v", h)
	}
	setState(unhealthyFailures, 0)
	if h := client.Health(); h.Healthy {
		t.Fatal("healthy right after a respawn that followed repeated failures")
	}
	setState(unhealthyFailures, healthyUptime)
	if h := client.Health(); !h.Healthy {
		t.Fatalf("health after a stable uptime = %+v", h)
	}
	// The next exit of a stable helper starts a new failure streak.
	_ = client.sup.cmd.Process.Kill()
	waitUntil(t, "the failure streak to reset", func() bool {
		client.sup.mu.Lock()
		defer client.sup.mu.Unlock()
		return client.sup.failures == 0
	})
}

func TestHelperRunsInItsOwnProcessGroup(t *testing.T) {
	client, err := Start(context.Background(), codexConfig(Config{CLIBin: writeScript(t, `echo '{"network":"unix","addr":"/nowhere"}'; exec cat >/dev/null`)}))
	if err != nil {
		t.Fatal(err)
	}
	pid := client.sup.cmd.Process.Pid
	out, err := exec.Command("ps", "-o", "pgid=", "-p", fmt.Sprint(pid)).Output()
	if err != nil {
		t.Skipf("ps: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != fmt.Sprint(pid) {
		t.Fatalf("helper pgid = %s, want its own pid %d", got, pid)
	}
	start := time.Now()
	if err := client.Close(); err != nil || time.Since(start) > time.Second {
		t.Fatalf("Close took %s, err=%v; stdin EOF must stop the helper", time.Since(start), err)
	}
}

func TestLaunchRetriesTextBusy(t *testing.T) {
	path := writeScript(t, `echo '{"network":"unix","addr":"/nowhere"}'; exec cat >/dev/null`)
	if runtime.GOOS != "linux" {
		t.Skip("ETXTBSY semantics are Linux specific")
	}
	writer, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Start(context.Background(), codexConfig(Config{CLIBin: path})); !errors.Is(err, syscall.ETXTBSY) {
		_ = writer.Close()
		t.Skipf("kernel does not report ETXTBSY here: %v", err)
	}
	time.AfterFunc(textBusyDelay, func() { _ = writer.Close() })
	client, err := Start(context.Background(), codexConfig(Config{CLIBin: path}))
	if err != nil {
		t.Fatalf("a writer that closes within the retry window must not fail the start: %v", err)
	}
	_ = client.Close()
}

func TestStartErrorsNameTheLikelyCause(t *testing.T) {
	exe := writeScript(t, "true")
	for _, tc := range []struct {
		path string
		err  error
		want string
	}{
		{exe, &fs.PathError{Op: "fork/exec", Path: exe, Err: syscall.EACCES}, "noexec"},
		{exe, &fs.PathError{Op: "fork/exec", Path: exe, Err: syscall.EPERM}, "CODEX_HUB_STATE_DIR"},
		{exe, &fs.PathError{Op: "fork/exec", Path: exe, Err: syscall.ENOENT}, "glibc >= 2.36"},
	} {
		got := binarySource{spec: codexConfig(Config{}).BinarySpec, binEnv: "CODEX_HUB_CLI_BIN"}.explainStartError(tc.path, tc.err)
		if !errors.Is(got, tc.err) || !strings.Contains(got.Error(), tc.want) {
			t.Errorf("explainStartError(%v) = %v, want it to mention %q", tc.err, got, tc.want)
		}
	}
	missing := binarySource{spec: codexConfig(Config{}).BinarySpec, binEnv: "CODEX_HUB_CLI_BIN"}.explainStartError(exe+"-gone", syscall.ENOENT)
	if strings.Contains(missing.Error(), "glibc") {
		t.Errorf("a missing file must not be blamed on libc: %v", missing)
	}
}
