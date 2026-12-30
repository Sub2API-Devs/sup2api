//go:build embedcli

package bridge

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	subhubbridge "github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

// Runs the embedded Rust helper: extraction, /http, a SIGKILL with the extracted file removed,
// a SIGTERM while stdin stays open, and Close.
func TestEmbeddedRealCLIServeRespawnAndGracefulClose(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write([]byte("rust:" + string(body)))
	}))
	defer upstream.Close()

	stateDir := t.TempDir()
	stale := filepath.Join(stateDir, "cli", strings.Repeat("0", 64))
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	client, err := Start(context.Background(), subhubbridge.Config{StateDir: stateDir, AllowPrivate: true}, &Compression{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if h := client.Health(); !h.Healthy || h.Version == "" {
		t.Fatalf("health = %+v", h)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale version directory survived the start: %v", err)
	}

	serves := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := client.DoHTTP(ctx, subhubbridge.CallSpec{AccountID: 5, Method: http.MethodPost, URL: upstream.URL + "/echo", Body: []byte("ping")})
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return err == nil && string(body) == "rust:ping"
	}
	if !serves() {
		t.Fatal("the first call failed")
	}

	first, binPath := helperProcess(t, stateDir)
	if first == 0 {
		t.Fatalf("no helper runs below %s", stateDir)
	}
	if err := os.Remove(binPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the helper to be extracted again and respawned", serves)
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("binary was not extracted again: %v", err)
	}

	second, _ := helperProcess(t, stateDir)
	if second == first || second == 0 {
		t.Fatalf("helper pid %d was not replaced after SIGKILL", first)
	}
	// The supervisor still holds stdin open, so only the signal can end the helper.
	if err := syscall.Kill(second, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the helper to be replaced after SIGTERM", func() bool {
		pid, _ := helperProcess(t, stateDir)
		return pid != second && pid != 0 && serves()
	})

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the helper to end after Close", func() bool {
		pid, _ := helperProcess(t, stateDir)
		return pid == 0
	})
}

// helperProcess finds the running executable below stateDir.
func helperProcess(t *testing.T, stateDir string) (pid int, binPath string) {
	t.Helper()
	links, err := filepath.Glob("/proc/[0-9]*/exe")
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		exe, err := os.Readlink(link)
		if err == nil && strings.HasPrefix(exe, stateDir+"/") {
			pid, _ = strconv.Atoi(filepath.Base(filepath.Dir(link)))
			return pid, strings.TrimSuffix(exe, " (deleted)")
		}
	}
	return 0, ""
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}
