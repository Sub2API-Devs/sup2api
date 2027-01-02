//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

const testExeSuffix = ""

func configureTestCommand(_ *exec.Cmd) {}

func sendGracefulStop(cmd *exec.Cmd) error {
	return cmd.Process.Signal(syscall.SIGTERM)
}
