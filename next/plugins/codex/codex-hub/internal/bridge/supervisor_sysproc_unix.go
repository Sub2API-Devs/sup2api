//go:build unix

package bridge

import (
	"os/exec"
	"syscall"
)

// isolateProcessGroup keeps terminal signals such as Ctrl-C away from the helper, so the hub can drain requests
// before it closes the helper's stdin. Pdeathsig is not used: it fires when the creating thread exits, not the process.
func isolateProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
