//go:build !linux

package acp

import (
	"io"
	"os/exec"
)

// startTerminal starts cmd with pipes instead of a terminal: the Hub is only deployed on Linux.
func startTerminal(cmd *exec.Cmd, out io.Writer) (*terminal, error) {
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	wait := func() error {
		err := cmd.Wait()
		killOrphanedGroup(cmd)
		return err
	}
	return &terminal{input: input, enter: "\n", wait: wait}, nil
}
