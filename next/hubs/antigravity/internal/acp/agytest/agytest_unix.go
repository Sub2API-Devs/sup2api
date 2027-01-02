//go:build !windows

package agytest

import (
	"os/exec"
	"testing"
)

func writeLauncher(_ testing.TB, _ string) {}

// PythonCommand builds an exec.Cmd invoking python3 for test helpers.
func PythonCommand(_ testing.TB, args ...string) *exec.Cmd {
	return exec.Command("python3", args...)
}
