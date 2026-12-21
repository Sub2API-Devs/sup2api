//go:build linux

package persona

import (
	"os"
	"strings"
	"syscall"
)

// DetectHostOSLabel resolves the host Linux distribution and version purely
// from release files (/etc/lsb-release, /etc/os-release, etc.) without
// spawning external subprocesses.
func DetectHostOSLabel() string {
	_, err := os.Stat("/etc/rpi-issue")
	rpi := err == nil
	if label, ok := OSInfoFromReleaseFiles(func(p string) (string, bool) {
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			return "", false
		}
		return string(raw), true
	}, rpi); ok {
		return label
	}
	return "Linux Unknown"
}

// HostSandbox returns the official codex-rs sandbox tag for the current GOOS.
func HostSandbox() string {
	return "seccomp"
}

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
