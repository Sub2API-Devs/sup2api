//go:build !windows && !linux && !darwin

package codex

import "runtime"

func detectHostOSLabel() string {
	return runtime.GOOS + " 1.0"
}

func hostSandbox() string {
	return "seccomp"
}

// legacyHostOSLabel is the former reading (osinfo_legacy.go), unchanged here.
func legacyHostOSLabel() string { return detectHostOSLabel() }
