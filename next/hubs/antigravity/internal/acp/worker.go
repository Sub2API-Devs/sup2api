package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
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
	maxRPCLineBytes = 256 << 20 // guards the Hub's memory; real lines are far smaller
	rpcInitTimeout  = 45 * time.Second
	workerStopGrace = 2 * time.Second
	workerKillWait  = 2 * time.Second
	writeQueueSize  = 256
)

var (
	errWorkerNotRunning = errors.New("ACP worker is not running")
	errRPCLineTooLong   = errors.New("ACP worker sent an oversized line")
)

var workerSerial atomic.Uint64

// workerSpec identifies what a worker was started with; a different spec needs a new process.
type workerSpec struct {
	agyBin   string
	proxyURL string
	timezone string
}

type worker struct {
	id        uint64 // rises with every start
	accountID int64
	spec      workerSpec
	home      *AccountHome
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	stopOnce  sync.Once
	writeCh   chan []byte
	doneCh    chan struct{} // closed when the process has exited

	mu      sync.Mutex
	nextID  int64
	pending map[int64]rpcWaiter
	turns   map[string]*turnChannel

	creds    workerCreds
	slot     *accountSlot
	planType atomic.Pointer[string] // the subscription agy reported last

	alive       atomic.Bool
	inFlight    atomic.Int32 // leases held by ExecuteTurn; a leased worker is never stopped for housekeeping
	turnsServed atomic.Int64
	lastActive  atomic.Int64
}

func startWorker(ctx context.Context, home *AccountHome, spec workerSpec, slot *accountSlot, in TurnInput) (*worker, error) {
	if slot.active.Load() == 0 { // a draining predecessor still reads its own part of the log
		TruncateLogFile(home.HomeDir)
	}

	cmd := exec.Command(spec.agyBin,
		"acp",
		"--gemini-dir", home.GeminiDir,
		"--agent", home.Profile.AgentName,
		"--include-default-customizations=false",
		"--disable-telemetry",
		"--log-file", home.LogFile,
	)
	cmd.Dir = home.WorkspaceDir
	cmd.Env = BuildAccountEnv(home.HomeDir, spec.proxyURL, spec.timezone, defaultAutoCompact, home.Profile)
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
		return nil, fmt.Errorf("acp: start %s: %w", spec.agyBin, err)
	}

	w := &worker{
		id:        workerSerial.Add(1),
		accountID: in.AccountID,
		spec:      spec,
		home:      home,
		cmd:       cmd,
		stdin:     stdin,
		stdout:    stdout,
		writeCh:   make(chan []byte, writeQueueSize),
		doneCh:    make(chan struct{}),
		pending:   make(map[int64]rpcWaiter),
		turns:     make(map[string]*turnChannel),
		creds:     newWorkerCreds(home.BaselineRefresh, in.CredVersion),
		slot:      slot,
	}
	w.alive.Store(true)
	w.touch()

	go w.readLoop(stdout)
	go w.writeLoop()
	go w.waitProcess()

	if err := w.initialize(ctx); err != nil {
		w.stop()
		return nil, err
	}
	return w, nil
}

func (w *worker) initialize(ctx context.Context) error {
	initCtx, cancel := context.WithTimeout(ctx, rpcInitTimeout)
	defer cancel()
	reply, err := w.call(initCtx, "", "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]bool{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": w.home.Profile.ClientInfo,
	})
	if err != nil && initCtx.Err() != nil && ctx.Err() == nil {
		return &ACPError{Status: 504, Message: "ACP worker did not finish its handshake in time"}
	}
	w.noteTier(reply)
	return err
}

// noteTier remembers the subscription a reply names, if any.
func (w *worker) noteTier(reply json.RawMessage) {
	if tier := tierInReply(reply); tier != "" {
		w.planType.Store(&tier)
	}
}

func (w *worker) tier() string {
	if tier := w.planType.Load(); tier != nil {
		return *tier
	}
	return ""
}

func (w *worker) touch() { w.lastActive.Store(time.Now().UnixNano()) }

func (w *worker) exited() bool {
	select {
	case <-w.doneCh:
		return true
	default:
		return false
	}
}

func (w *worker) waitProcess() {
	_ = w.cmd.Wait()
	killOrphanedGroup(w.cmd)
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
		wt.resCh <- errEnv // buffered, and only the goroutine that removed the waiter sends
	}
}

// readLoop owns the subprocess's stdout. Without it no call can ever finish, so whatever ends it also ends the worker.
func (w *worker) readLoop(r io.Reader) {
	defer w.abandon()
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := readLine(br, maxRPCLineBytes)
		if line = bytes.TrimSpace(line); len(line) > 0 && !errors.Is(err, errRPCLineTooLong) {
			w.handleLine(line)
		}
		if err != nil {
			return
		}
	}
}

// abandon marks the worker dead, wakes everything that waits for it and stops the process.
func (w *worker) abandon() {
	w.alive.Store(false)
	w.mu.Lock()
	turns := make([]*turnChannel, 0, len(w.turns))
	for _, tc := range w.turns {
		turns = append(turns, tc)
	}
	w.mu.Unlock()
	for _, tc := range turns {
		tc.close()
	}
	w.failAllPending()
	go w.stop()
}

func readLine(br *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(line)+len(frag) > limit {
			return nil, errRPCLineTooLong
		}
		line = append(line, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

// writeLoop owns stdin, so that a subprocess that stopped reading can block neither the read loop nor a caller whose
// context ends.
func (w *worker) writeLoop() {
	for {
		select {
		case raw := <-w.writeCh:
			if _, err := w.stdin.Write(raw); err != nil {
				w.abandon()
				return
			}
		case <-w.doneCh:
			return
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

// stop terminates the process group and waits for it, for at most workerStopGrace+workerKillWait.
func (w *worker) stop() {
	w.stopOnce.Do(func() {
		_ = w.stdin.Close()
		if !w.exited() {
			terminateProcessGroup(w.cmd)
		}
	})
	select {
	case <-w.doneCh:
		return
	case <-time.After(workerStopGrace):
	}
	_ = killProcessGroup(w.cmd)
	_ = w.stdout.Close()
	select {
	case <-w.doneCh:
	case <-time.After(workerKillWait):
		w.alive.Store(false)
		w.failAllPending()
	}
}

func cleanSpec(in TurnInput) workerSpec {
	return workerSpec{agyBin: in.AgyBin, proxyURL: strings.TrimSpace(in.ProxyURL), timezone: strings.TrimSpace(in.Timezone)}
}
