// Package clibin embeds the Rust transport helper sub2api-codex-cli into the codex-hub binary
// (-tags embedcli, linux/amd64) and extracts it into a persistent, executable state directory.
package clibin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// StateDirEnv names the environment variable selecting the state directory.
	StateDirEnv = "CODEX_HUB_STATE_DIR"

	binaryName  = "sub2api-codex-cli"
	cliDirName  = "cli"
	appDirName  = "codex-hub"
	tempPrefix  = ".tmp-"
	dirMode     = 0o700
	binaryMode  = 0o755
	hashBufSize = 64 << 10
	// staleTempAge keeps CleanupStale away from a temporary file that is still being written.
	staleTempAge = 10 * time.Minute
)

var (
	digestDirRegex = regexp.MustCompile(`^[0-9a-f]{64}$`)

	embeddedSHA256 = sync.OnceValues(func() (string, error) { return digestOf(contentReader(embeddedBinary)) })
)

// ExtractedBinary describes a verified sub2api-codex-cli executable on disk.
type ExtractedBinary struct {
	Path   string
	SHA256 string
}

// HasEmbedded reports whether this build carries an embedded sub2api-codex-cli.
func HasEmbedded() bool { return embedEnabled }

// ResolveStateDir returns the absolute state directory: explicit, else $XDG_STATE_HOME/codex-hub, else
// $HOME/.local/state/codex-hub. It never falls back to /tmp or /dev/shm, which are often mounted noexec
// or cleaned while the hub is running.
func ResolveStateDir(explicit string) (string, error) {
	if dir := strings.TrimSpace(explicit); dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", fmt.Errorf("clibin: resolve %s: %w", StateDirEnv, err)
		}
		return abs, nil
	}
	// The XDG specification requires relative values to be ignored.
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); filepath.IsAbs(xdg) {
		return filepath.Join(xdg, appDirName), nil
	}
	if home := strings.TrimSpace(os.Getenv("HOME")); filepath.IsAbs(home) {
		return filepath.Join(home, ".local", "state", appDirName), nil
	}
	return "", fmt.Errorf("clibin: no state directory: set %s to a persistent directory on an executable filesystem", StateDirEnv)
}

// EnsureExtracted returns the embedded binary at <stateDir>/cli/<sha256>/sub2api-codex-cli. Every call hashes
// the file on disk again and atomically replaces it when it is missing, truncated, or altered.
func EnsureExtracted(stateDir string) (ExtractedBinary, error) {
	if !embedEnabled {
		return ExtractedBinary{}, errors.New("clibin: this build has no embedded sub2api-codex-cli (build with -tags embedcli)")
	}
	if embeddedBinary == "" {
		return ExtractedBinary{}, errors.New("clibin: embedded sub2api-codex-cli is empty; rebuild codex-hub with a valid binary")
	}
	digest, err := embeddedSHA256()
	if err != nil {
		return ExtractedBinary{}, fmt.Errorf("clibin: hash embedded binary: %w", err)
	}
	return ensureContent(stateDir, embeddedBinary, digest)
}

func ensureContent(stateDir, content, digest string) (ExtractedBinary, error) {
	dir := filepath.Join(stateDir, cliDirName, digest)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return ExtractedBinary{}, fmt.Errorf("clibin: create state directory: %w", err)
	}
	// MkdirAll leaves the mode of existing directories alone.
	for _, private := range []string{filepath.Dir(dir), dir} {
		if err := os.Chmod(private, dirMode); err != nil {
			return ExtractedBinary{}, fmt.Errorf("clibin: restrict state directory: %w", err)
		}
	}
	bin := ExtractedBinary{Path: filepath.Join(dir, binaryName), SHA256: digest}
	if isIntact(bin) {
		return bin, nil
	}
	if err := writeAtomically(dir, bin.Path, content); err != nil {
		return ExtractedBinary{}, fmt.Errorf("clibin: extract %s: %w", bin.Path, err)
	}
	if !isIntact(bin) {
		return ExtractedBinary{}, fmt.Errorf("clibin: %s does not match sha256 %s after extraction", bin.Path, digest)
	}
	return bin, nil
}

// isIntact reports whether bin is a regular file with the expected digest and mode.
func isIntact(bin ExtractedBinary) bool {
	info, err := os.Lstat(bin.Path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(bin.Path)
	if err != nil {
		return false
	}
	defer f.Close()
	digest, err := digestOf(f)
	if err != nil || digest != bin.SHA256 {
		return false
	}
	return info.Mode().Perm() == binaryMode || os.Chmod(bin.Path, binaryMode) == nil
}

// writeAtomically renames a fully synced temporary file over target, so a running process keeps its old inode
// and never causes ETXTBSY.
func writeAtomically(dir, target, content string) (err error) {
	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = io.Copy(tmp, contentReader(content)); err != nil {
		return err
	}
	if err = tmp.Chmod(binaryMode); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

// CleanupStale removes the extraction directories of other versions and temporary files older than
// staleTempAge under <stateDir>/cli. Unknown names are left alone. Call it only while the active binary is running.
func CleanupStale(stateDir, activeSHA256 string) error {
	root := filepath.Join(stateDir, cliDirName)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("clibin: list stale binaries: %w", err)
	}
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		staleDigest := digestDirRegex.MatchString(name) && name != activeSHA256
		file := filepath.Join(root, name)
		if staleDigest || strings.HasPrefix(name, tempPrefix) && isStaleTemp(file) {
			errs = append(errs, os.RemoveAll(file))
		}
	}
	leftovers, err := filepath.Glob(filepath.Join(root, activeSHA256, tempPrefix+"*"))
	errs = append(errs, err)
	for _, file := range leftovers {
		if isStaleTemp(file) {
			errs = append(errs, os.Remove(file))
		}
	}
	return errors.Join(errs...)
}

func isStaleTemp(file string) bool {
	info, err := os.Lstat(file)
	return err == nil && time.Since(info.ModTime()) > staleTempAge
}

// contentReader hides strings.Reader.WriteTo, which would copy the whole payload to the heap for writers
// without WriteString.
func contentReader(content string) io.Reader {
	return struct{ io.Reader }{strings.NewReader(content)}
}

func digestOf(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.CopyBuffer(h, r, make([]byte, hashBufSize)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
