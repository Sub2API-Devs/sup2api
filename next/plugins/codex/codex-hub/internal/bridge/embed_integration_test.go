//go:build embedcli

package bridge

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Runs the embedded Rust helper: extraction, /http, a SIGKILL with the extracted file removed, and Close.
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
	client, err := Start(context.Background(), Config{StateDir: stateDir, AllowPrivate: true})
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

	call := func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := client.DoHTTP(ctx, CallSpec{AccountID: 5, Method: http.MethodPost, URL: upstream.URL + "/echo", Body: []byte("ping")})
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return string(body), err
	}
	if got, err := call(); err != nil || got != "rust:ping" {
		t.Fatalf("call = %q, err=%v", got, err)
	}

	client.sup.mu.Lock()
	first, binPath := client.sup.cmd.Process, client.sup.cmd.Path
	client.sup.mu.Unlock()
	if !strings.HasPrefix(binPath, stateDir) {
		t.Fatalf("helper runs from %s, want below %s", binPath, stateDir)
	}
	if err := os.Remove(binPath); err != nil {
		t.Fatal(err)
	}
	if err := first.Kill(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the helper to be extracted again and respawned", func() bool {
		got, err := call()
		return err == nil && got == "rust:ping"
	})
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("binary was not extracted again: %v", err)
	}

	client.sup.mu.Lock()
	second := client.sup.cmd
	client.sup.mu.Unlock()
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if second.Process.Pid == first.Pid || second.ProcessState == nil || !second.ProcessState.Success() {
		t.Fatalf("respawned helper pid %d (first %d) ended with %v, want a clean exit on stdin EOF", second.Process.Pid, first.Pid, second.ProcessState)
	}
}
