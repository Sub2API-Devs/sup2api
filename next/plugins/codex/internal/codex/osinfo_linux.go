//go:build linux

package codex

import (
	"os"
	"strings"
)

func detectHostOSLabel() string {
	for _, path := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		if raw, err := os.ReadFile(path); err == nil {
			if label := parseLinuxOSRelease(string(raw)); label != "" {
				return label
			}
		}
	}
	if rel, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		if trimmed := strings.TrimSpace(string(rel)); trimmed != "" {
			return "Linux " + trimmed
		}
	}
	return "Linux 6.0"
}

func hostSandbox() string {
	return "landlock"
}
