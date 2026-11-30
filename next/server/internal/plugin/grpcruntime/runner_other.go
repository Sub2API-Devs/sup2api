//go:build !linux

package grpcruntime

import "os/exec"

func configureProcessGroup(*exec.Cmd) {}

func killProcessGroup(int) {}
