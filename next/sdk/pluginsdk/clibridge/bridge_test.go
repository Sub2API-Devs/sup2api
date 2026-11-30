package clibridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

func TestHelperProcess(t *testing.T) {
	mode := os.Getenv("CLIBRIDGE_TEST_HELPER_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "crash":
		_, _ = fmt.Fprintln(os.Stderr, "simulated helper crash detail")
		os.Exit(2)
	case "serve":
		var network, addr string
		for i := 0; i < len(os.Args); i++ {
			switch os.Args[i] {
			case "--unix":
				if i+1 < len(os.Args) {
					network = "unix"
					addr = os.Args[i+1]
				}
			case "--bind":
				if i+1 < len(os.Args) {
					ln, err := net.Listen("tcp", os.Args[i+1])
					if err != nil {
						os.Exit(1)
					}
					defer ln.Close()
					network = "tcp"
					addr = ln.Addr().String()
				}
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(readyBanner{Network: network, Addr: addr, Version: "1.0.0-test"})
		if os.Getenv("CLIBRIDGE_TEST_EXIT_SOON") == "1" {
			time.Sleep(80 * time.Millisecond)
			os.Exit(0)
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
}

func TestMaybeStartReturnsNilWithoutExecEnv(t *testing.T) {
	t.Setenv(protocol.EnvExecBinDir, "")
	t.Setenv("TEST_CLI_OVERRIDE", "")

	b, err := MaybeStart(context.Background(), Config{
		Label:       "demo",
		BinaryName:  "nonexistent-helper-cli",
		EnvOverride: "TEST_CLI_OVERRIDE",
	})
	if err != nil {
		t.Fatalf("MaybeStart error: %v", err)
	}
	if b != nil || b.UpstreamTransport() != nil {
		t.Fatalf("expected nil bridge when %s is unset", protocol.EnvExecBinDir)
	}
	h, err := b.Health(context.Background())
	if err != nil || !h.GetHealthy() {
		t.Fatalf("expected nil bridge Health=true, got %+v %v", h, err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("nil bridge Close: %v", err)
	}
}

func TestChildEnvironmentStripsSecretsAndInjectsToken(t *testing.T) {
	hostEnv := []string{
		"PATH=/usr/bin",
		"SSL_CERT_FILE=/etc/ssl/cert.pem",
		"SUB2API_MASTER_KEY=super-secret",
		"DATABASE_URL=postgres://secret",
		"CUSTOM_CA=/tmp/ca.pem",
		"DEMO_BRIDGE_TOKEN=spoofed",
	}
	got := childEnvironment(hostEnv, []string{"CUSTOM_CA"}, "DEMO_BRIDGE_TOKEN", "real-token")
	joined := strings.Join(got, "\n")
	if strings.Contains(joined, "SUB2API_MASTER_KEY") || strings.Contains(joined, "DATABASE_URL") || strings.Contains(joined, "spoofed") {
		t.Fatalf("secret leaked into child env: %q", joined)
	}
	if !strings.Contains(joined, "DEMO_BRIDGE_TOKEN=real-token") || !strings.Contains(joined, "CUSTOM_CA=/tmp/ca.pem") {
		t.Fatalf("missing expected env vars in: %q", joined)
	}
}

func TestPreferredUnixSocketSanitizesLabel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PLUGIN_UNIX_SOCKET_DIR", dir)
	got := preferredUnixSocket("Codex/CLI")
	if runtime.GOOS == "windows" {
		if got != "" {
			t.Fatalf("expected empty unix socket on windows, got %q", got)
		}
		return
	}
	want := filepath.Join(dir, "codex-cli.sock")
	if got != want {
		t.Fatalf("preferredUnixSocket = %q, want %q", got, want)
	}
}

func TestResolveBinaryStrictInManagedBinDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(protocol.EnvExecBinDir, dir)
	// Even if "go" exists in PATH, managed SUB2API_PLUGIN_BIN_DIR must NOT fall back to PATH.
	if _, err := ResolveBinary(Config{Label: "demo", BinaryName: "go"}); err == nil {
		t.Fatal("expected error when helper is absent from SUB2API_PLUGIN_BIN_DIR")
	}
}

func TestStartCrashStderrAndTCPHealthLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLUGIN_UNIX_SOCKET_DIR", "")
	t.Setenv("TEST_HELPER_BIN", exe)

	// 1. Crash on startup captures stderr detail without race.
	t.Setenv("CLIBRIDGE_TEST_HELPER_MODE", "crash")
	_, err = Start(context.Background(), Config{
		Label:             "demo",
		BinaryName:        "test",
		ArgsPrefix:        []string{"-test.run=^TestHelperProcess$", "--", "serve"},
		EnvOverride:       "TEST_HELPER_BIN",
		BridgeTokenEnv:    "DEMO_TOK",
		ExtraInheritedEnv: []string{"CLIBRIDGE_TEST_HELPER_MODE"},
	})
	if err == nil || !strings.Contains(err.Error(), "simulated helper crash detail") {
		t.Fatalf("expected stderr detail on crash, got %v", err)
	}

	// 2. TCP serve starts healthy, then reports Healthy=false after process exit.
	t.Setenv("CLIBRIDGE_TEST_HELPER_MODE", "serve")
	t.Setenv("CLIBRIDGE_TEST_EXIT_SOON", "1")
	b, err := Start(context.Background(), Config{
		Label:             "demo",
		BinaryName:        "test",
		ArgsPrefix:        []string{"-test.run=^TestHelperProcess$", "--", "serve"},
		EnvOverride:       "TEST_HELPER_BIN",
		BridgeTokenEnv:    "DEMO_TOK",
		ExtraInheritedEnv: []string{"CLIBRIDGE_TEST_HELPER_MODE", "CLIBRIDGE_TEST_EXIT_SOON"},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if ut := b.UpstreamTransport(); ut == nil || ut.GetNetwork() != "tcp" || ut.GetAddress() == "" {
		t.Fatalf("unexpected transport: %+v", ut)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		h, _ := b.Health(context.Background())
		if !h.GetHealthy() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expected TCP bridge Health=false after helper exit")
		}
		time.Sleep(25 * time.Millisecond)
	}
}
