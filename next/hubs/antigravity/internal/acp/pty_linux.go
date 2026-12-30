package acp

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"golang.org/x/sys/unix"
)

// startTerminal starts cmd on its own pseudo-terminal and copies what it prints to out. agy only offers its login on
// a terminal.
func startTerminal(cmd *exec.Cmd, out io.Writer) (*terminal, error) {
	master, slave, err := openPTY()
	if err != nil {
		return nil, fmt.Errorf("acp: open pseudo-terminal: %w", err)
	}
	defer slave.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	// A session leader also leads its process group, so killing the group works as for every other agy process.
	cmd.SysProcAttr.Setpgid = false
	cmd.SysProcAttr.Setsid, cmd.SysProcAttr.Setctty = true, true
	if err := cmd.Start(); err != nil {
		_ = master.Close()
		return nil, err
	}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(out, master) // ends with EIO once nobody has the slave open
	}()
	wait := func() error {
		err := cmd.Wait()
		killOrphanedGroup(cmd)
		select {
		case <-copied:
		case <-time.After(subprocessWaitDelay):
		}
		_ = master.Close()
		return err
	}
	return &terminal{input: master, enter: "\r", wait: wait}, nil
}

func openPTY() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	number, err := unlockPTY(master)
	if err == nil {
		slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

// unlockPTY makes the slave usable and returns its number. The terminal is wide enough that no URL gets wrapped.
func unlockPTY(master *os.File) (number uint32, err error) {
	raw, err := master.SyscallConn()
	if err != nil {
		return 0, err
	}
	ctlErr := raw.Control(func(fd uintptr) {
		if err = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); err != nil {
			return
		}
		if err = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: 50, Col: 8192}); err != nil {
			return
		}
		number, err = unix.IoctlGetUint32(int(fd), unix.TIOCGPTN)
	})
	if ctlErr != nil {
		return 0, ctlErr
	}
	return number, err
}
