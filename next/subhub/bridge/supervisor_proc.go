package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"
)

func openCommandPipes(cmd *exec.Cmd) (io.WriteCloser, io.ReadCloser, io.ReadCloser, error) {
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open helper stdin: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return nil, nil, nil, fmt.Errorf("open helper stdout: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		return nil, nil, nil, fmt.Errorf("open helper stderr: %w", err)
	}
	return stdinPipe, stdoutPipe, stderrPipe, nil
}

type tailBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (t *tailBuffer) appendLine(line string) {
	t.mu.Lock()
	if t.buf.Len() < 4096 {
		t.buf.WriteString(line)
		t.buf.WriteByte('\n')
	}
	t.mu.Unlock()
}

func (t *tailBuffer) text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(t.buf.String())
}

func (s *supervisor) startStderrReader(stderrPipe io.ReadCloser, pipeWG *sync.WaitGroup) *tailBuffer {
	tb := &tailBuffer{}
	go func() {
		defer pipeWG.Done()
		sc := bufio.NewScanner(stderrPipe)
		sc.Buffer(make([]byte, 0, 4096), 64*1024)
		for sc.Scan() {
			line := s.redactor.Redact(sc.Text())
			tb.appendLine(line)
			s.logStderr(line)
		}
		// The scanner gives up at an oversized line. An unread pipe would block the helper at its next message.
		_, _ = io.Copy(io.Discard, stderrPipe)
	}()
	return tb
}

func (s *supervisor) logStderr(line string) {
	clean := s.redactor.Redact(line)
	level := slog.LevelDebug
	trimmed := strings.TrimPrefix(clean, s.name+": ")
	if strings.HasPrefix(trimmed, "warning:") {
		level = slog.LevelWarn
	}
	s.log.Log(context.Background(), level, s.name, "stderr", clean)
}

func (s *supervisor) startStdoutReader(stdoutPipe io.ReadCloser, pipeWG *sync.WaitGroup) <-chan bannerResult {
	readyCh := make(chan bannerResult, 1)
	go func() {
		defer pipeWG.Done()
		rd := bufio.NewReaderSize(stdoutPipe, stdoutReadBufBytes)
		defer func() { _, _ = io.Copy(io.Discard, rd) }()
		line, err := rd.ReadBytes('\n')
		if err != nil {
			readyCh <- bannerResult{err: fmt.Errorf("read helper ready banner: %w", err)}
			return
		}
		var bn readyBanner
		if jErr := json.Unmarshal(line, &bn); jErr != nil || strings.TrimSpace(bn.Addr) == "" {
			readyCh <- bannerResult{err: fmt.Errorf("invalid helper ready banner %q: %v", strings.TrimSpace(string(line)), jErr)}
			return
		}
		readyCh <- bannerResult{banner: bn}
		streamStdoutLines(rd, maxStdoutLineBytes, s.dispatchStdoutLine)
	}()
	return readyCh
}

func (s *supervisor) setOnStdoutLine(fn func([]byte)) {
	if s == nil {
		return
	}
	if fn == nil {
		s.onStdoutLine.Store(nil)
		return
	}
	s.onStdoutLine.Store(&fn)
}

func (s *supervisor) dispatchStdoutLine(line []byte) {
	if fnPtr := s.onStdoutLine.Load(); fnPtr != nil && *fnPtr != nil {
		(*fnPtr)(line)
	}
}

func (s *supervisor) watchRespawn() {
	backoff := respawnBaseDelay
	for {
		done, closed := s.snapshotProcState()
		if closed {
			return
		}
		waitDelay, nextBackoff, ok := s.waitForExitAndComputeDelay(done, backoff)
		if !ok {
			return
		}
		backoff = nextBackoff
		if !sleepCtx(s.stopCtx, waitDelay) {
			return
		}
		if err := s.spawnAndStore(s.stopCtx); err != nil {
			if s.stopCtx.Err() != nil {
				return
			}
			s.recordFailure(err)
		}
	}
}

func (s *supervisor) snapshotProcState() (chan struct{}, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.procDone, s.closed
}

func (s *supervisor) waitForExitAndComputeDelay(done chan struct{}, backoff time.Duration) (time.Duration, time.Duration, bool) {
	if done == nil {
		return backoff, min(backoff*2, respawnMaxDelay), true
	}
	select {
	case <-s.stopCtx.Done():
		return 0, backoff, false
	case <-done:
	}
	stable, exitErr := s.clearExitedProc(done)
	if s.stopCtx.Err() != nil {
		return 0, backoff, false
	}
	if stable {
		s.log.Warn(s.name+" exited; respawning", "err", exitErr)
		return 0, respawnBaseDelay, true
	}
	s.recordFailure(exitErr)
	return backoff, min(backoff*2, respawnMaxDelay), true
}

// clearExitedProc forgets an exited helper and describes its exit. A stable run ends the failure streak.
func (s *supervisor) clearExitedProc(done chan struct{}) (stable bool, exitErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	uptime := time.Since(s.startedAt)
	stable = uptime >= healthyUptime
	state := "unknown exit state"
	if s.procDone == done {
		state = s.cmd.ProcessState.String()
		s.procDone = nil
	}
	if stable {
		s.failures, s.lastErrMsg = 0, ""
	}
	return stable, fmt.Errorf("exited %s after startup: %s", uptime.Round(time.Millisecond), state)
}

// recordFailure counts a failed spawn or a helper that exited before it was stable.
func (s *supervisor) recordFailure(err error) {
	s.mu.Lock()
	s.failures++
	s.lastErrMsg = err.Error()
	failures := s.failures
	s.mu.Unlock()
	s.log.Warn(s.name+" failed", "failures", failures, "err", err)
}

func killProcessAndWait(cmd *exec.Cmd, stdinPipe io.WriteCloser, done chan struct{}) {
	if stdinPipe != nil {
		_ = stdinPipe.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	<-done
}

func terminateProc(cmd *exec.Cmd, stdin io.WriteCloser, done chan struct{}) {
	if stdin != nil {
		_ = stdin.Close()
	}
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
	}
}

func isClosedChan(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func buildChildEnv(hostEnv, extraAllowed []string, tokenKey, tokenVal string) []string {
	allowed := make(map[string]struct{}, len(baseInheritedEnv)+len(extraAllowed))
	for _, k := range baseInheritedEnv {
		allowed[strings.ToUpper(k)] = struct{}{}
	}
	for _, k := range extraAllowed {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			allowed[strings.ToUpper(trimmed)] = struct{}{}
		}
	}
	tokenUpper := strings.ToUpper(tokenKey)
	out := make([]string, 0, len(allowed)+1)
	for _, kv := range hostEnv {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if upper != tokenUpper {
			if _, keep := allowed[upper]; keep {
				out = append(out, kv)
			}
		}
	}
	if tokenKey != "" {
		out = append(out, tokenKey+"="+tokenVal)
	}
	return out
}

func streamStdoutLines(rd *bufio.Reader, maxLineBytes int, onLine func([]byte)) {
	var acc []byte
	discarding := false
	for {
		frag, err := rd.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			acc, discarding = appendLineFragment(acc, frag, maxLineBytes, discarding)
			continue
		}
		acc, discarding = flushCompletedLine(acc, frag, maxLineBytes, discarding, onLine)
		if err != nil {
			return
		}
	}
}

func appendLineFragment(acc, frag []byte, maxLineBytes int, discarding bool) ([]byte, bool) {
	if discarding {
		return acc, true
	}
	if len(acc)+len(frag) > maxLineBytes {
		return acc[:0], true
	}
	return append(acc, frag...), false
}

func flushCompletedLine(acc, frag []byte, maxLineBytes int, discarding bool, onLine func([]byte)) ([]byte, bool) {
	if len(frag) == 0 && len(acc) == 0 {
		return acc, discarding
	}
	if discarding {
		return acc[:0], false
	}
	if len(acc) == 0 {
		emitTrimmedLine(frag, maxLineBytes, onLine)
		return acc, false
	}
	if len(acc)+len(frag) <= maxLineBytes {
		acc = append(acc, frag...)
		emitTrimmedLine(acc, maxLineBytes, onLine)
	}
	return acc[:0], false
}

func emitTrimmedLine(raw []byte, maxLineBytes int, onLine func([]byte)) {
	trimmed := bytes.TrimRight(raw, "\r\n")
	if len(trimmed) == 0 || len(trimmed) > maxLineBytes {
		return
	}
	cp := make([]byte, len(trimmed))
	copy(cp, trimmed)
	onLine(cp)
}
