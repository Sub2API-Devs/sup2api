//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"syscall"
)

const testExeSuffix = ".exe"

func configureTestCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
}

func sendGracefulStop(cmd *exec.Cmd) error {
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GenerateConsoleCtrlEvent")
	r1, _, e1 := proc.Call(uintptr(syscall.CTRL_BREAK_EVENT), uintptr(cmd.Process.Pid))
	if r1 == 0 {
		return fmt.Errorf("GenerateConsoleCtrlEvent: %w", e1)
	}
	return nil
}
