package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"time"
)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"` // a number or a string, echoed back verbatim to reverse requests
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

// text returns the message with the data. Data that is a plain string is no quotation and loses its marks.
func (e *rpcErrorObj) text() string {
	if len(e.Data) == 0 {
		return e.Message
	}
	var plain string
	if json.Unmarshal(e.Data, &plain) != nil {
		plain = string(e.Data)
	}
	return e.Message + " " + plain
}

type rpcWaiter struct {
	resCh chan rpcEnvelope
}

func (w *worker) handleLine(line []byte) {
	var msg rpcEnvelope
	if err := json.Unmarshal(line, &msg); err != nil {
		return
	}
	hasID := len(msg.ID) > 0 && !bytes.Equal(msg.ID, []byte("null"))
	switch {
	case msg.Method == "" && hasID:
		w.deliverResponse(msg)
	case msg.Method == "session/update":
		w.handleSessionUpdate(msg.Params)
	case msg.Method != "" && hasID:
		w.handleReverseRPC(msg.ID, msg.Method)
	}
}

func (w *worker) deliverResponse(msg rpcEnvelope) {
	id, err := strconv.ParseInt(string(bytes.Trim(msg.ID, `"`)), 10, 64)
	if err != nil {
		return
	}
	w.mu.Lock()
	wt, ok := w.pending[id]
	delete(w.pending, id)
	w.mu.Unlock()
	if ok {
		wt.resCh <- msg
	}
}

func (w *worker) handleReverseRPC(id json.RawMessage, method string) {
	reply := map[string]any{"jsonrpc": "2.0", "id": id}
	if method == "session/request_permission" {
		reply["result"] = map[string]any{"outcome": map[string]string{"outcome": "cancelled"}}
	} else {
		reply["error"] = map[string]any{"code": -32601, "message": "not supported"}
	}
	w.post(reply)
}

func (w *worker) handleSessionUpdate(raw json.RawMessage) {
	var payload struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string          `json:"sessionUpdate"`
			Content       json.RawMessage `json:"content"` // an object for chunks, an array for tool calls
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
	tc.markActivity()
	switch payload.Update.SessionUpdate {
	case "tool_call":
		tc.push(streamItem{kind: streamRunaway})
	case "agent_message_chunk":
		pushTextContent(tc, streamText, payload.Update.Content)
	case "agent_thought_chunk":
		pushTextContent(tc, streamThought, payload.Update.Content)
	}
}

func pushTextContent(tc *turnChannel, kind streamKind, raw json.RawMessage) {
	var content struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &content) == nil && content.Type == "text" && content.Text != "" {
		tc.push(streamItem{kind: kind, text: content.Text})
	}
}

// send queues one message for the write loop and waits for room until ctx ends.
func (w *worker) send(ctx context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if !w.alive.Load() {
		return errWorkerNotRunning
	}
	select {
	case w.writeCh <- append(raw, '\n'):
		return nil
	case <-w.doneCh:
		return errWorkerNotRunning
	case <-ctx.Done():
		return ctx.Err()
	}
}

// post queues a reply or notification without blocking: it also runs on the read loop. A full queue means the
// subprocess has stopped reading, so it cannot recover.
func (w *worker) post(v any) {
	raw, err := json.Marshal(v)
	if err != nil || !w.alive.Load() {
		return
	}
	select {
	case w.writeCh <- append(raw, '\n'):
	default:
		w.abandon()
	}
}

func (w *worker) notifyCancel(sessionID string) {
	w.post(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sessionID}})
}

// call runs one JSON-RPC request. sessionID is the session the request belongs to, empty before it exists.
func (w *worker) call(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	w.touch()
	scope := w.logScope(sessionID)
	w.mu.Lock()
	w.nextID++
	id := w.nextID
	wt := rpcWaiter{resCh: make(chan rpcEnvelope, 1)}
	w.pending[id] = wt
	w.mu.Unlock()
	defer w.removePending(id)

	if err := w.send(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, classifyFailure(err.Error(), scope)
	}
	select {
	case resp := <-wt.resCh:
		if resp.Error == nil {
			return resp.Result, nil
		}
		return nil, classifyFailure(resp.Error.text(), scope)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (w *worker) removePending(id int64) {
	w.mu.Lock()
	delete(w.pending, id)
	w.mu.Unlock()
}

// logScope covers what the subprocess logs from now on.
func (w *worker) logScope(sessionID string) logScope {
	return logScope{
		dir:       w.home.HomeDir,
		since:     CurrentLogSize(w.home.HomeDir),
		sessionID: sessionID,
		slot:      w.slot,
		shared:    w.slot.active.Load() > 1,
		overlaps:  w.slot.overlaps.Load(),
	}
}

// closeSession ends a session and deletes its conversation files.
func (w *worker) closeSession(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = w.call(ctx, sessionID, "session/close", map[string]any{"sessionId": sessionID})
	RemoveSessionConversationFiles(w.home.HomeDir, sessionID)
}
