//go:build linux

package codex

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// detectHostOSLabel is os_info::get() on Linux (3.14.0): `lsb_release -a`
// first, then the release files, else "Linux Unknown".
func detectHostOSLabel() string {
	rpi := fileExists("/etc/rpi-issue")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// os_info parses stdout whenever the command could be spawned, whatever
	// its exit status.
	out, err := exec.CommandContext(ctx, "lsb_release", "-a").Output()
	var exitErr *exec.ExitError
	if err == nil || errors.As(err, &exitErr) {
		if label, ok := osInfoFromLSBRelease(string(out), rpi); ok {
			return label
		}
	}
	if label, ok := osInfoFromReleaseFiles(func(p string) (string, bool) {
		raw, err := os.ReadFile(p)
		if err != nil {
			return "", false
		}
		return string(raw), true
	}, rpi); ok {
		return label
	}
	return "Linux Unknown"
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func hostSandbox() string {
	return "landlock"
}

// legacyHostOSLabel is the former Linux reading (osinfo_legacy.go).
func legacyHostOSLabel() string {
	for _, path := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		if raw, err := os.ReadFile(path); err == nil {
			if label := legacyLinuxOSRelease(string(raw)); label != "" {
				return label
			}
		}
	}
	var uts syscall.Utsname
	if err := syscall.Uname(&uts); err == nil {
		var buf []byte
		for _, c := range uts.Release {
			if c == 0 {
				break
			}
			buf = append(buf, byte(c))
		}
		if trimmed := strings.TrimSpace(string(buf)); trimmed != "" {
			return "Linux " + trimmed
		}
	}
	return "Linux 6.0"
}
