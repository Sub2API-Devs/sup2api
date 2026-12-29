// Package clibin extracts the transport helper a Hub binary embeds into a persistent, executable state directory.
// The Hub owns the go:embed directive and passes the payload in a Spec.
package clibin

import (
	"bytes"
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
	cliDirName  = "cli"
	tempPrefix  = ".tmp-"
	dirMode     = 0o700
	binaryMode  = 0o755
	hashBufSize = 64 << 10
	// staleTempAge keeps CleanupStale away from a temporary file that is still being written.
	staleTempAge = 10 * time.Minute
)

var digestDirRegex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Spec describes the helper of one Hub.
type Spec struct {
	BinaryName  string // file name of the helper
	AppDirName  string // directory below the user's state directory; also names the Hub in messages
	StateDirEnv string // environment variable selecting the state directory, for messages
	Embedded    []byte // the executable; never modified
	Enabled     bool   // whether this build carries the helper
}

// ExtractedBinary describes a verified helper executable on disk.
type ExtractedBinary struct {
	Path   string
	SHA256 string
}

// HasEmbedded reports whether this build carries the helper.
func (s Spec) HasEmbedded() bool { return s.Enabled }

// ResolveStateDir returns the absolute state directory: explicit, else $XDG_STATE_HOME/<AppDirName>, else
// $HOME/.local/state/<AppDirName>. It never falls back to /tmp or /dev/shm, which are often mounted noexec
// or cleaned while the hub is running.
func (s Spec) ResolveStateDir(explicit string) (string, error) {
	if dir := strings.TrimSpace(explicit); dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", fmt.Errorf("clibin: resolve %s: %w", s.StateDirEnv, err)
		}
		return abs, nil
	}
	// The XDG specification requires relative values to be ignored.
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); filepath.IsAbs(xdg) {
		return filepath.Join(xdg, s.AppDirName), nil
	}
	if home := strings.TrimSpace(os.Getenv("HOME")); filepath.IsAbs(home) {
		return filepath.Join(home, ".local", "state", s.AppDirName), nil
	}
	return "", fmt.Errorf("clibin: no state directory: set %s to a persistent directory on an executable filesystem", s.StateDirEnv)
}

// EnsureExtracted returns the embedded binary at <stateDir>/cli/<sha256>/<BinaryName>. Every call hashes
// the file on disk again and atomically replaces it when it is missing, truncated, or altered.
func (s Spec) EnsureExtracted(stateDir string) (ExtractedBinary, error) {
	if !s.Enabled {
		return ExtractedBinary{}, fmt.Errorf("clibin: this build has no embedded %s (build with -tags embedcli)", s.BinaryName)
	}
	if len(s.Embedded) == 0 {
		return ExtractedBinary{}, fmt.Errorf("clibin: embedded %s is empty; rebuild %s with a valid binary", s.BinaryName, s.AppDirName)
	}
	digest, err := embeddedDigest(s.Embedded)
	if err != nil {
		return ExtractedBinary{}, fmt.Errorf("clibin: hash embedded binary: %w", err)
	}
	return ensureContent(stateDir, s.BinaryName, s.Embedded, digest)
}

type payloadKey struct {
	first *byte
	size  int
}

// digests remembers the digest of each embedded payload; the helper is resolved again before every spawn.
var digests sync.Map // payloadKey -> string

func embeddedDigest(payload []byte) (string, error) {
	key := payloadKey{&payload[0], len(payload)}
	if d, ok := digests.Load(key); ok {
		return d.(string), nil
	}
	d, err := digestOf(contentReader(payload))
	if err == nil {
		digests.Store(key, d)
	}
	return d, err
}

func ensureContent(stateDir, binaryName string, content []byte, digest string) (ExtractedBinary, error) {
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
func writeAtomically(dir, target string, content []byte) (err error) {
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

// contentReader hides bytes.Reader.WriteTo, so the payload is read in small blocks instead of one huge write that
// faults every page in at once.
func contentReader(content []byte) io.Reader {
	return struct{ io.Reader }{bytes.NewReader(content)}
}

func digestOf(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.CopyBuffer(h, r, make([]byte, hashBufSize)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
