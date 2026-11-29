//go:build linux

package codex

import (
	"os"
	"strings"
	"syscall"
)

func detectHostOSLabel() string {
	for _, path := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		if raw, err := os.ReadFile(path); err == nil {
			if label := parseLinuxOSRelease(string(raw)); label != "" {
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

func hostSandbox() string {
	return "landlock"
}
