package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	maxScannerLineBytes = 16 * 1024 * 1024
	rpcInitTimeout      = 45 * time.Second
	workerStopGrace     = 3 * time.Second
)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcErrorObj    `json:"error,omitempty"`
}

type rpcErrorObj struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type rpcWaiter struct {
	resCh chan rpcEnvelope
}

type streamItem struct {
	kind string // "text" | "thought" | "runaway"
	text string
}

type turnChannel struct {
	ch                chan streamItem
	internalToolCalls atomic.Int32
}

func newTurnChannel() *turnChannel {
	return &turnChannel{ch: make(chan streamItem, 256)}
}

func (t *turnChannel) push(item streamItem) {
	select {
	case t.ch <- item:
	default:
	}
}

type worker struct {
	accountID   int64
	agyBin      string
	proxyURL    string
	timezone    string
	stateDir    string
	home        *AccountHome
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	writeMu     sync.Mutex
	mu          sync.Mutex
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
		accountID: accountID,
		agyBin:    agyBin,
		proxyURL:  proxyURL,
		timezone:  timezone,
		stateDir:  stateDir,
		home:      home,
		cmd:       cmd,
		stdin:     stdin,
		pending:   make(map[int64]rpcWaiter),
		turns:     make(map[string]*turnChannel),
		doneCh:    make(chan struct{}),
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

func (w *worker) handleLine(line []byte) {
	var msg rpcEnvelope
	if err := json.Unmarshal(line, &msg); err != nil {
		return
	}
	if msg.ID != nil && msg.Method == "" {
		w.deliverResponse(*msg.ID, msg)
		return
	}
	if msg.Method == "session/update" {
		w.handleSessionUpdate(msg.Params)
		return
	}
	if msg.Method != "" && msg.ID != nil {
		w.handleReverseRPC(*msg.ID, msg.Method)
	}
}

func (w *worker) deliverResponse(id int64, msg rpcEnvelope) {
	w.mu.Lock()
	wt, ok := w.pending[id]
	if ok {
		delete(w.pending, id)
	}
	w.mu.Unlock()
	if ok {
		wt.resCh <- msg
	}
}

func (w *worker) handleReverseRPC(id int64, method string) {
	if method == "session/request_permission" {
		_ = w.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  map[string]any{"outcome": map[string]string{"outcome": "cancelled"}},
		})
		return
	}
	_ = w.sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": -32601, "message": "not supported"},
	})
}

func (w *worker) handleSessionUpdate(raw json.RawMessage) {
	var payload struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.SessionID == "" {
		return
	}
	w.mu.Lock()
	tc := w.turns[payload.SessionID]
	w.mu.Unlock()
	if tc == nil {
		return
	}
	switch payload.Update.SessionUpdate {
	case "tool_call":
		if tc.internalToolCalls.Add(1) >= 4 {
			tc.push(streamItem{kind: "runaway"})
		}
	case "agent_message_chunk":
		if payload.Update.Content.Type == "text" && payload.Update.Content.Text != "" {
			tc.push(streamItem{kind: "text", text: payload.Update.Content.Text})
		}
	case "agent_thought_chunk":
		if payload.Update.Content.Type == "text" && payload.Update.Content.Text != "" {
			tc.push(streamItem{kind: "thought", text: payload.Update.Content.Text})
		}
	}
}

func (w *worker) sendJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if !w.alive.Load() {
		return ClassifyACPTextError("ACP worker is not running", w.home.HomeDir)
	}
	_, err = w.stdin.Write(raw)
	return err
}

func (w *worker) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	w.touch()
	w.mu.Lock()
	w.nextID++
	id := w.nextID
	wt := rpcWaiter{resCh: make(chan rpcEnvelope, 1)}
	w.pending[id] = wt
	w.mu.Unlock()

	if err := w.sendJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		w.removePending(id)
		return nil, err
	}
	select {
	case resp := <-wt.resCh:
		if resp.Error != nil {
			msg := resp.Error.Message
			if len(resp.Error.Data) > 0 {
				msg += " " + string(resp.Error.Data)
			}
			if logErr := InspectLogDelta(w.home.HomeDir, 0); logErr != nil {
				return nil, logErr
			}
			return nil, ClassifyACPTextError(msg, w.home.HomeDir)
		}
		return resp.Result, nil
	case <-w.doneCh:
		w.removePending(id)
		if logErr := InspectLogDelta(w.home.HomeDir, 0); logErr != nil {
			return nil, logErr
		}
		return nil, ClassifyACPTextError("ACP subprocess exited unexpectedly", w.home.HomeDir)
	case <-ctx.Done():
		w.removePending(id)
		return nil, ctx.Err()
	}
}

func (w *worker) notify(method string, params any) {
	_ = w.sendJSON(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (w *worker) removePending(id int64) {
	w.mu.Lock()
	delete(w.pending, id)
	w.mu.Unlock()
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
	_ = w.stdin.Close()
	if w.alive.Load() {
		_ = w.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-w.doneCh:
	case <-time.After(workerStopGrace):
		_ = w.cmd.Process.Kill()
		<-w.doneCh
	}
}
