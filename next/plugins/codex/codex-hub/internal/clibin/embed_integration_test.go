//go:build embedcli

package clibin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEmbeddedExtractVerifyTamperRecoveryAndStaleCleanup(t *testing.T) {
	if !HasEmbedded() || len(embeddedBinary) < 1<<20 || !strings.HasPrefix(embeddedBinary, "\x7fELF") {
		t.Fatalf("embedded binary is %d bytes, want a real ELF executable", len(embeddedBinary))
	}
	stateDir := t.TempDir()
	bin, err := EnsureExtracted(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if bin.SHA256 != mustDigest(t, embeddedBinary) {
		t.Fatalf("digest = %s", bin.SHA256)
	}
	assertExtracted(t, bin, embeddedBinary)
	// Unknown flags make the CLI exit by itself; reaching its own error proves that the file executes here.
	if out, err := exec.Command(bin.Path, "serve", "--no-such-flag").CombinedOutput(); err == nil || !strings.Contains(string(out), "no-such-flag") {
		t.Fatalf("running the extracted binary: %v\n%s", err, out)
	}

	f, err := os.OpenFile(bin.Path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("tampered"), 4096); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := EnsureExtracted(stateDir); err != nil {
		t.Fatal(err)
	}
	assertExtracted(t, bin, embeddedBinary)

	stale := filepath.Join(stateDir, "cli", strings.Repeat("0", 64))
	leftover := filepath.Join(filepath.Dir(bin.Path), ".tmp-123")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leftover, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ageFile(t, leftover, staleTempAge+time.Minute)
	if err := CleanupStale(stateDir, bin.SHA256); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{stale, leftover} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s survived: %v", path, err)
		}
	}
	assertExtracted(t, bin, embeddedBinary)
}
