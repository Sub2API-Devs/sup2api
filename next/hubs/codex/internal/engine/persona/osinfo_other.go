//go:build !windows && !linux && !darwin

package persona

import "runtime"

// DetectHostOSLabel returns a fallback OS label on non-Linux/Windows/macOS targets.
func DetectHostOSLabel() string {
	return runtime.GOOS + " 1.0"
}

// HostSandbox returns the official codex-rs sandbox tag for the current GOOS.
func HostSandbox() string {
	return "seccomp"
}

func legacyHostOSLabel() string {
	return DetectHostOSLabel()
}
