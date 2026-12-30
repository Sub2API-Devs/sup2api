package clibin

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func ageFile(t *testing.T, path string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

var acmeSpec = Spec{BinaryName: "acme-helper", AppDirName: "acme-hub", StateDirEnv: "ACME_HUB_STATE_DIR"}

func extract(stateDir, content, digest string) (ExtractedBinary, error) {
	return ensureContent(stateDir, acmeSpec.BinaryName, []byte(content), digest)
}

func mustDigest(t *testing.T, content string) string {
	t.Helper()
	digest, err := digestOf(contentReader([]byte(content)))
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func assertExtracted(t *testing.T, bin ExtractedBinary, content string) {
	t.Helper()
	got, err := os.ReadFile(bin.Path)
	if err != nil || string(got) != content {
		t.Fatalf("extracted %d bytes, want %d (err=%v)", len(got), len(content), err)
	}
	info, err := os.Lstat(bin.Path)
	if err != nil || info.Mode() != binaryMode {
		t.Fatalf("mode = %v, err=%v", info.Mode(), err)
	}
	parent, err := os.Stat(filepath.Dir(bin.Path))
	if err != nil || parent.Mode().Perm() != dirMode {
		t.Fatalf("directory mode = %v, err=%v", parent.Mode(), err)
	}
	root, err := os.Stat(filepath.Dir(filepath.Dir(bin.Path)))
	if err != nil || root.Mode().Perm() != dirMode {
		t.Fatalf("cli directory mode = %v, err=%v", root.Mode(), err)
	}
}

func TestResolveStateDir(t *testing.T) {
	for _, tc := range []struct{ explicit, xdg, home, want string }{
		{" /srv/hub ", "/xdg", "/home/u", "/srv/hub"},
		{"", "/xdg", "/home/u", "/xdg/acme-hub"},
		{"", "relative", "/home/u", "/home/u/.local/state/acme-hub"},
		{"", "", "/home/u", "/home/u/.local/state/acme-hub"},
		{"", "", "", ""},
	} {
		t.Setenv("XDG_STATE_HOME", tc.xdg)
		t.Setenv("HOME", tc.home)
		got, err := acmeSpec.ResolveStateDir(tc.explicit)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("ResolveStateDir(%q) with XDG=%q HOME=%q = %q, %v; want %q", tc.explicit, tc.xdg, tc.home, got, err, tc.want)
		}
		if err != nil && !strings.Contains(err.Error(), acmeSpec.StateDirEnv) {
			t.Errorf("error does not name %s: %v", acmeSpec.StateDirEnv, err)
		}
	}
	wd, _ := os.Getwd()
	if got, err := acmeSpec.ResolveStateDir("state"); err != nil || got != filepath.Join(wd, "state") {
		t.Errorf("relative explicit directory = %q, %v", got, err)
	}
}

func TestEnsureContentRepairsAlteredFilesWithoutTouchingTheOldInode(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	content := strings.Repeat("fake-cli", 20_000)
	digest := mustDigest(t, content)
	bin, err := extract(stateDir, content, digest)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(stateDir, "cli", digest, "acme-helper"); bin.Path != want || bin.SHA256 != digest {
		t.Fatalf("extracted %+v, want path %s", bin, want)
	}
	assertExtracted(t, bin, content)
	before, _ := os.Stat(bin.Path)
	if _, err := extract(stateDir, content, digest); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(bin.Path); !os.SameFile(before, after) {
		t.Fatal("an intact file was replaced")
	}

	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, damage := range map[string]func() error{
		"truncated": func() error { return os.Truncate(bin.Path, 10) },
		"altered":   func() error { return os.WriteFile(bin.Path, []byte(strings.ToUpper(content)), 0o755) },
		"removed":   func() error { return os.Remove(bin.Path) },
		"mode":      func() error { return os.Chmod(bin.Path, 0o600) },
		"symlink":   func() error { _ = os.Remove(bin.Path); return os.Symlink(outside, bin.Path) },
		"open directories": func() error {
			return errors.Join(os.Chmod(filepath.Dir(bin.Path), 0o777), os.Chmod(filepath.Join(stateDir, "cli"), 0o755))
		},
		"whole tree": func() error { return os.RemoveAll(stateDir) },
	} {
		if err := damage(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		running, _ := os.Open(bin.Path)
		held, _ := os.Stat(bin.Path)
		if _, err := extract(stateDir, content, digest); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		assertExtracted(t, bin, content)
		if now, _ := os.Stat(bin.Path); running != nil && name != "mode" && name != "open directories" && os.SameFile(held, now) {
			t.Fatalf("%s: file was rewritten in place", name)
		}
		_ = running.Close()
	}
	if err := os.WriteFile(filepath.Join(stateDir, "blocked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := extract(filepath.Join(stateDir, "blocked"), content, digest); err == nil {
		t.Fatal("a state directory below a regular file must fail")
	}
}

func TestCleanupStaleKeepsActiveAndUnknownEntries(t *testing.T) {
	stateDir := t.TempDir()
	if err := CleanupStale(stateDir, strings.Repeat("a", 64)); err != nil {
		t.Fatalf("missing cli directory: %v", err)
	}
	active, err := extract(stateDir, "new", mustDigest(t, "new"))
	if err != nil {
		t.Fatal(err)
	}
	old, err := extract(stateDir, "old", mustDigest(t, "old"))
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(stateDir, "cli")
	gone := []string{filepath.Dir(old.Path), filepath.Join(root, ".tmp-1"), filepath.Join(filepath.Dir(active.Path), ".tmp-2")}
	fresh := []string{filepath.Join(root, ".tmp-3"), filepath.Join(filepath.Dir(active.Path), ".tmp-4")}
	kept := append([]string{active.Path, filepath.Join(root, "notes"), filepath.Join(stateDir, ".tmp-outside")}, fresh...)
	for _, path := range append(append([]string{}, gone[1:]...), kept[1:]...) {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		age := staleTempAge + time.Minute
		if slices.Contains(fresh, path) {
			age = staleTempAge - time.Minute
		}
		ageFile(t, path, age)
	}
	if err := CleanupStale(stateDir, active.SHA256); err != nil {
		t.Fatal(err)
	}
	for _, path := range gone {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s survived: %v", path, err)
		}
	}
	for _, path := range kept {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s was removed: %v", path, err)
		}
	}
}

func TestEnsureExtractedUsesTheSpecPayload(t *testing.T) {
	if _, err := acmeSpec.EnsureExtracted(t.TempDir()); err == nil || !strings.Contains(err.Error(), "embedcli") {
		t.Fatalf("err = %v, want it to name -tags embedcli", err)
	}
	empty := acmeSpec
	empty.Enabled = true
	if _, err := empty.EnsureExtracted(t.TempDir()); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty payload: err = %v", err)
	}
	// Two payloads of the same size in one process must not share a digest.
	dir := t.TempDir()
	for _, content := range []string{"helper-one", "helper-two"} {
		spec := empty
		spec.Embedded = []byte(content)
		for range 2 {
			bin, err := spec.EnsureExtracted(dir)
			if err != nil || bin.SHA256 != mustDigest(t, content) {
				t.Fatalf("EnsureExtracted(%q) = %+v, %v", content, bin, err)
			}
			assertExtracted(t, bin, content)
		}
	}
}
