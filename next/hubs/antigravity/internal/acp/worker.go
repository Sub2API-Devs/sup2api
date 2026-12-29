package acp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxScannerLineBytes = 16 * 1024 * 1024
	rpcInitTimeout      = 45 * time.Second
	workerStopGrace     = 2 * time.Second
	workerKillWait      = 2 * time.Second
)

var errWorkerNotRunning = errors.New("ACP worker is not running")

type worker struct {
	accountID   int64
	agyBin      string
	proxyURL    string
	timezone    string
	stateDir    string
	home        *AccountHome
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	stdout      io.ReadCloser
	stopOnce    sync.Once
	writeMu     sync.Mutex
	mu          sync.Mutex
	baselineRT  string
	nextID      int64
	pending     map[int64]rpcWaiter
	turns       map[string]*turnChannel
	doneCh      chan struct{}
	alive       atomic.Bool
	turnsServed atomic.Int64
	lastActive  atomic.Int64
}

func startWorker(ctx context.Context, accountID int64, agyBin, stateDir, proxyURL, timezone, autoCompact string, tok TokenSync) (*worker, error) {
	home, err := PrepareAccountHome(stateDir, accountID, tok)
	if err != nil {
		return nil, err
	}
	TruncateLogFile(home.HomeDir)

	args := []string{
		"acp",
		"--gemini-dir", home.GeminiDir,
		"--agent", home.Profile.AgentName,
		"--include-default-customizations=false",
		"--disable-telemetry",
		"--log-file", home.LogFile,
	}
	cmd := exec.Command(agyBin, args...)
	cmd.Dir = home.WorkspaceDir
	cmd.Env = BuildAccountEnv(home.HomeDir, proxyURL, timezone, autoCompact, home.Profile)
	configureSubprocess(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("acp: start %s: %w", agyBin, err)
	}

	w := &worker{
		accountID:  accountID,
		agyBin:     agyBin,
		proxyURL:   proxyURL,
		timezone:   timezone,
		stateDir:   stateDir,
		home:       home,
		cmd:        cmd,
		stdin:      stdin,
		stdout:     stdout,
		baselineRT: home.BaselineRefresh,
		pending:    make(map[int64]rpcWaiter),
		turns:      make(map[string]*turnChannel),
		doneCh:     make(chan struct{}),
	}
	w.alive.Store(true)
	w.touch()

	go w.readLoop(stdout)
	go w.waitProcess()

	initCtx, cancel := context.WithTimeout(ctx, rpcInitTimeout)
	defer cancel()
	_, err = w.call(initCtx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]bool{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": home.Profile.ClientInfo,
	})
	if err != nil {
		w.stop()
		return nil, err
	}
	return w, nil
}

func (w *worker) touch() { w.lastActive.Store(time.Now().UnixNano()) }

func (w *worker) getBaselineRT() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.baselineRT
}

func (w *worker) setBaselineRT(rt string) {
	w.mu.Lock()
	w.baselineRT = strings.TrimSpace(rt)
	w.mu.Unlock()
}

func (w *worker) activeTurnCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.turns)
}

func (w *worker) waitProcess() {
	_ = w.cmd.Wait()
	w.alive.Store(false)
	close(w.doneCh)
	w.failAllPending()
}

func (w *worker) failAllPending() {
	w.mu.Lock()
	waiters := make([]rpcWaiter, 0, len(w.pending))
	for id, wt := range w.pending {
		waiters = append(waiters, wt)
		delete(w.pending, id)
	}
	w.mu.Unlock()

	errEnv := rpcEnvelope{Error: &rpcErrorObj{Code: -32000, Message: "ACP worker process exited"}}
	for _, wt := range waiters {
		select {
		case wt.resCh <- errEnv:
		default:
		}
	}
}

func (w *worker) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxScannerLineBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) > 0 {
			w.handleLine(line)
		}
	}
}

func (w *worker) registerTurn(sessionID string) *turnChannel {
	tc := newTurnChannel()
	w.mu.Lock()
	w.turns[sessionID] = tc
	w.mu.Unlock()
	return tc
}

func (w *worker) unregisterTurn(sessionID string) {
	w.mu.Lock()
	delete(w.turns, sessionID)
	w.mu.Unlock()
}

func (w *worker) stop() {
	if w.cmd == nil || w.cmd.Process == nil {
		return
	}
	w.stopOnce.Do(func() {
		_ = w.stdin.Close()
		if w.alive.Load() {
			terminateProcessGroup(w.cmd)
		}
	})
	select {
	case <-w.doneCh:
		return
	case <-time.After(workerStopGrace):
	}
	_ = killProcessGroup(w.cmd)
	if w.stdout != nil {
		_ = w.stdout.Close()
	}
	select {
	case <-w.doneCh:
	case <-time.After(workerKillWait):
		w.alive.Store(false)
		w.failAllPending()
	}
}
