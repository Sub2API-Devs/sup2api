//go:build !unix

package bridge

import "os/exec"

func isolateProcessGroup(*exec.Cmd) {}
