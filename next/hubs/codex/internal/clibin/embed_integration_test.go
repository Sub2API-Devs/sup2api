//go:build embedcli

package clibin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestEmbeddedExtractVerifyAndTamperRecovery(t *testing.T) {
	spec := Spec()
	if !spec.HasEmbedded() || len(spec.Embedded) < 1<<20 || !bytes.HasPrefix(spec.Embedded, []byte("\x7fELF")) {
		t.Fatalf("embedded binary is %d bytes, want a real ELF executable", len(spec.Embedded))
	}
	want := sha256.Sum256(spec.Embedded)
	stateDir := t.TempDir()
	bin, err := spec.EnsureExtracted(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if bin.SHA256 != hex.EncodeToString(want[:]) || !strings.HasSuffix(bin.Path, "/cli/"+bin.SHA256+"/sub2api-codex-cli") {
		t.Fatalf("extracted %+v", bin)
	}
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
	if _, err := spec.EnsureExtracted(stateDir); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(bin.Path); err != nil || !bytes.Equal(got, spec.Embedded) {
		t.Fatalf("a tampered binary was not replaced: %v", err)
	}
}
