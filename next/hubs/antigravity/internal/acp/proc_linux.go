package acp

import "syscall"

// setParentDeathSignal makes the kernel kill agy when the Hub dies without cleaning up (SIGKILL, OOM). The signal is
// tied to the thread that forked; Go only ends a thread when a goroutine exits while locked to it, which the Hub
// never does.
func setParentDeathSignal(attr *syscall.SysProcAttr) { attr.Pdeathsig = syscall.SIGKILL }
