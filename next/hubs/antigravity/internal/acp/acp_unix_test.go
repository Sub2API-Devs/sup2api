//go:build unix

package acp_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
)

func TestSubprocessGroupKillPreventsGrandchildStdoutDeadlock(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "fake-agy-grandchild")
	// Spawns a background grandchild inheriting stdout (fd 1) and ignoring SIGTERM so only process-group
	// termination + bounded pipe close prevents worker.stop() / RunUsageCommand from hanging forever.
	script := `#!/usr/bin/env python3
import json, os, signal, subprocess, sys, time

home = os.environ.get("HOME", "")
signal.signal(signal.SIGTERM, signal.SIG_IGN)

grandchild = subprocess.Popen(
    [sys.executable, "-c", "import signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); time.sleep(60)"],
    close_fds=False
)
with open(os.path.join(home, "grandchild.pid"), "w") as pf:
    pf.write(str(grandchild.pid))

if len(sys.argv) >= 3 and sys.argv[1] == "-p" and sys.argv[2] == "/usage":
    time.sleep(60)
    sys.exit(0)

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method", "")
    if method == "initialize":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1}}) + "\n")
        sys.stdout.flush()
    elif method == "session/new":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": "sess_gc_12345678", "configOptions": [{"id": "model", "currentValue": "gemini-2.5-flash", "options": [{"value": "gemini-2.5-flash"}]}]}}) + "\n")
        sys.stdout.flush()
    elif method == "session/prompt":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": "sess_gc_12345678", "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "ok"}}}}) + "\n")
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn"}}) + "\n")
        sys.stdout.flush()
    elif method == "session/close":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {}}) + "\n")
        sys.stdout.flush()
time.sleep(60)
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	pool := acp.NewPool(acp.PoolConfig{
		StateDir:     tmp,
		IdleTimeout:  time.Minute,
		ReapInterval: time.Hour,
	})
	defer func() { _ = pool.Close(context.Background()) }()

	_, err := pool.ExecuteTurn(context.Background(), acp.TurnInput{
		AccountID: 42,
		AgyBin:    bin,
		Model:     "gemini-2.5-flash",
		Tokens:    acp.TokenSync{RefreshToken: "1//0gTestGrandchildToken"},
		Request: map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "ping"}}}},
		},
	}, nil)
	if err != nil {
		t.Fatalf("ExecuteTurn failed: %v", err)
	}

	accDir := acp.AccountDir(tmp, 42)
	gpid := readPIDFile(t, filepath.Join(accDir, "grandchild.pid"))
	if err := syscall.Kill(gpid, 0); err != nil {
		t.Fatalf("expected grandchild pid %d alive before RemoveAccount: %v", gpid, err)
	}

	done := make(chan struct{})
	start := time.Now()
	go func() {
		pool.RemoveAccount(42, false)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("RemoveAccount / worker.stop() deadlocked on grandchild holding stdout!")
	}
	if elapsed := time.Since(start); elapsed >= 6*time.Second {
		t.Fatalf("worker.stop() took too long: %s", elapsed)
	}
	waitPIDGone(t, gpid)

	// Also verify RunUsageCommand kills the entire process group on context timeout without hanging in CombinedOutput.
	usageCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	uStart := time.Now()
	_, _, uErr := pool.RunUsageCommand(usageCtx, acp.TurnInput{AccountID: 43, AgyBin: bin, Timezone: "UTC", Tokens: acp.TokenSync{RefreshToken: "1//0gUsageTimeoutToken"}})
	if uErr == nil {
		t.Fatal("expected timeout error from hanging RunUsageCommand")
	}
	if elapsed := time.Since(uStart); elapsed >= 5*time.Second {
		t.Fatalf("RunUsageCommand hung on grandchild holding stdout: %s", elapsed)
	}
	ugpid := readPIDFile(t, filepath.Join(acp.AccountDir(tmp, 43), "grandchild.pid"))
	waitPIDGone(t, ugpid)
}

// When agy itself exits, whatever it left running in its process group goes too.
func TestGrandchildDiesWithExitedAgy(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "agy")
	script := "#!/bin/sh\nsleep 60 >/dev/null 2>&1 </dev/null &\necho $! > \"$HOME/grandchild.pid\"\nexit 3\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	pool := acp.NewPool(acp.PoolConfig{StateDir: tmp, ReapInterval: time.Hour})
	defer func() { _ = pool.Close(context.Background()) }()
	if _, err := pool.ExecuteTurn(context.Background(), acp.TurnInput{AccountID: 5, AgyBin: bin}, nil); err == nil {
		t.Fatal("expected the exited agy to fail the turn")
	}
	waitPIDGone(t, readPIDFile(t, filepath.Join(acp.AccountDir(tmp, 5), "grandchild.pid")))
}

func readPIDFile(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file %s: %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid pid %q in %s", string(raw), path)
	}
	return pid
}

func waitPIDGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("grandchild process %d leaked alive after process group kill", pid)
}
