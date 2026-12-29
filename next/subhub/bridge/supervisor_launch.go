package bridge

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	textBusyRetries = 3
	textBusyDelay   = 20 * time.Millisecond
)

// launchedProc is a started helper process with its open pipes.
type launchedProc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser
}

// launch starts the helper, retrying briefly on ETXTBSY: a concurrent fork may still hold a write descriptor of
// a binary that was just extracted.
func (s *supervisor) launch(binPath string) (launchedProc, error) {
	for attempt := 0; ; attempt++ {
		proc, err := s.launchOnce(binPath)
		if err == nil {
			return proc, nil
		}
		if attempt >= textBusyRetries || !errors.Is(err, syscall.ETXTBSY) || !sleepCtx(s.stopCtx, textBusyDelay) {
			return launchedProc{}, s.source.explainStartError(binPath, err)
		}
	}
}

func (s *supervisor) launchOnce(binPath string) (launchedProc, error) {
	cmd := exec.Command(binPath, s.buildArgs()...)
	cmd.Env = buildChildEnv(os.Environ(), s.extraEnv, s.tokenEnv, s.token)
	isolateProcessGroup(cmd)
	stdin, stdout, stderr, err := openCommandPipes(cmd)
	if err != nil {
		return launchedProc{}, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return launchedProc{}, err
	}
	return launchedProc{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr}, nil
}

// explainStartError adds the likely cause to exec errors whose text alone is misleading.
func (s binarySource) explainStartError(binPath string, err error) error {
	base := fmt.Errorf("start %s %q: %w", s.spec.BinaryName, binPath, err)
	info, statErr := os.Stat(binPath)
	if statErr != nil {
		return base
	}
	switch {
	case errors.Is(err, os.ErrPermission) && info.Mode().Perm()&0o111 != 0:
		return fmt.Errorf("%w (the file is executable, so its filesystem is probably mounted noexec; point %s, or the directory of %s, at a persistent filesystem that allows execution)", base, s.spec.StateDirEnv, s.binEnv)
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%w (the file exists, so its ELF loader or libc is missing or incompatible; it needs linux/amd64 with glibc >= 2.36, Debian Bookworm or newer)", base)
	default:
		return base
	}
}
