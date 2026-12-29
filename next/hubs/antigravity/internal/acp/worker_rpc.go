package acp

import (
	"context"
	"encoding/json"
	"sync/atomic"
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
		return errWorkerNotRunning
	}
	_, err = w.stdin.Write(raw)
	return err
}

func (w *worker) classifyCallFailure(msg string, startOffset int64) error {
	if logErr := InspectLogDelta(w.home.HomeDir, startOffset); logErr != nil {
		return logErr
	}
	return ClassifyACPTextError(msg, w.home.HomeDir, startOffset)
}

func (w *worker) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	w.touch()
	startOffset := CurrentLogSize(w.home.HomeDir)
	w.mu.Lock()
	w.nextID++
	id := w.nextID
	wt := rpcWaiter{resCh: make(chan rpcEnvelope, 1)}
	w.pending[id] = wt
	w.mu.Unlock()

	if err := w.sendJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		w.removePending(id)
		return nil, w.classifyCallFailure(err.Error(), startOffset)
	}
	select {
	case resp := <-wt.resCh:
		if resp.Error != nil {
			msg := resp.Error.Message
			if len(resp.Error.Data) > 0 {
				msg += " " + string(resp.Error.Data)
			}
			return nil, w.classifyCallFailure(msg, startOffset)
		}
		return resp.Result, nil
	case <-w.doneCh:
		w.removePending(id)
		return nil, w.classifyCallFailure("ACP subprocess exited unexpectedly", startOffset)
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
