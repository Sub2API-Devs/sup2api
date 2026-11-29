//go:build !windows && !linux && !darwin

package codex

import "runtime"

func detectHostOSLabel() string {
	return runtime.GOOS + " 1.0"
}

func hostSandbox() string {
	return "none"
}
