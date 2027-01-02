package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// The Responses WebSocket mode of the hub (hub.go), a stateful one: GET
// /v1/responses of a hub request, or of a key with a "hub_ws" rule:
//
//   - the 101 carries x-codex-turn-state;
//   - every response.create is answered with response.created, a
//     response.metadata whose headers carry the turn's x-codex-turn-state,
//     hub.rate_limits, the text deltas, output_item.done and
//     response.completed (with usage);
//   - a previous_response_id must name the connection's latest response;
//     anything else is the error previous_response_not_found;
//   - response.interrupt during a turn stops it: response.interrupt.accepted,
//     then the terminal event; outside a turn, or for another response id,
//     response.interrupt.failed;
//   - the connection lives at most conn_limit_ms (60 minutes), or
//     conn_limit_turns requests: then, idle or at the next request,
//     websocket_connection_limit_reached and a close;
//   - a body marker MOCK-TOOL-CALL makes the first turn call a tool (the
//     follow-up, with the function_call_output, is the incremental request).
//
// Behaviour per API key in /__control rules under "hub_ws" (hubWSRule), or
// the usual status/delay rules: a status rejects the handshake (401, 429
// with quota headers, 426 when the hub has no WebSocket to spare).

// hubWSRule is the hub_ws part of a control rule.
type hubWSRule struct {
	// HandshakeStatus rejects the upgrade with this status.
	HandshakeStatus int `json:"handshake_status,omitempty"`
	// ConnLimitMS overrides the connection age limit.
	ConnLimitMS int `json:"conn_limit_ms,omitempty"`
	// ConnLimitTurns ends a connection at its next request once it has
	// served this many (the age limit, made deterministic for tests).
	ConnLimitTurns int `json:"conn_limit_turns,omitempty"`
	// Ping makes the mock ping the client before each turn's events (and
	// wait for the pong).
	Ping bool `json:"ping,omitempty"`
	// PreviousResponseNotFound answers every request carrying a
	// previous_response_id with previous_response_not_found.
	PreviousResponseNotFound bool `json:"previous_response_not_found,omitempty"`
	// TurnStateOff leaves x-codex-turn-state out of the 101 and the
	// response.metadata event.
	TurnStateOff bool `json:"turn_state_off,omitempty"`
}

// hubWSConnLimit is how long a connection lives.
const hubWSConnLimit = 60 * time.Minute

var hubWSConnSeq atomic.Int64

func (s *server) hasHubWSRule(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rules[key]
	return r != nil && r.HubWS != nil
}

func (s *server) hubWSRule(key string) hubWSRule {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.rules[key]; r != nil && r.HubWS != nil {
		return *r.HubWS
	}
	return hubWSRule{}
}

// hubHandshakeError answers a refused upgrade with the hub's error.
func hubHandshakeError(w http.ResponseWriter, status int) {
	if status == http.StatusTooManyRequests {
		h := w.Header()
		h.Set("x-hub-primary-used-percent", "100")
		h.Set("x-hub-primary-window-minutes", "300")
		h.Set("x-hub-primary-reset-at", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		h.Set("retry-after", "3600")
		writeJSON(w, status, map[string]any{"error": map[string]any{"code": "account_quota_exhausted", "message": "mock: The usage limit has been reached"}})
		return
	}
	if status == http.StatusUpgradeRequired {
		writeJSON(w, status, map[string]any{
			"error": map[string]any{"code": "local_ws_capacity", "message": "mock: websockets are not available"},
		})
		return
	}
	writeOpenAIMockError(w, status)
}

type hubWSConn struct {
	s    *server
	conn *websocket.Conn
	r    *http.Request
	id   int64
	rule hubWSRule
	// lastResponse is the latest completed response of the connection (the
	// only one a previous_response_id may name).
	lastResponse string
	turns        int
	deadline     time.Time
	msgs         chan []byte
	readErr      chan error
}

func (s *server) hubResponsesWebSocket(w http.ResponseWriter, r *http.Request) {
	id := s.record(r, nil, "", true, "")
	rule := s.hubWSRule(requestKey(r))
	b := s.resolve(r, nil)
	status := rule.HandshakeStatus
	if status == 0 && b.status >= 400 {
		status = b.status
	}
	if status >= 400 {
		s.setStatus(id, status)
		hubHandshakeError(w, status)
		return
	}
	limit := hubWSConnLimit
	if rule.ConnLimitMS > 0 {
		limit = time.Duration(rule.ConnLimitMS) * time.Millisecond
	}
	seq := hubWSConnSeq.Add(1)
	if !rule.TurnStateOff {
		w.Header().Set("x-codex-turn-state", fmt.Sprintf("ts_mock_conn_%d", seq))
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		s.setStatus(id, 400)
		return
	}
	s.setStatus(id, 101)
	conn.SetReadLimit(256 << 20)
	defer conn.CloseNow()
	c := &hubWSConn{s: s, conn: conn, r: r, id: seq, rule: rule, deadline: time.Now().Add(limit),
		msgs: make(chan []byte, 16), readErr: make(chan error, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.readLoop(ctx)
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	for {
		select {
		case data := <-c.msgs:
			if !c.handle(ctx, data) {
				return
			}
		case <-deadline.C:
			c.limitReached(ctx)
			return
		case <-c.readErr:
			return
		}
	}
}

func (c *hubWSConn) readLoop(ctx context.Context) {
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			c.readErr <- err
			return
		}
		c.msgs <- data
	}
}

func (c *hubWSConn) emit(ctx context.Context, fields map[string]any) bool {
	raw, _ := json.Marshal(fields)
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.conn.Write(wctx, websocket.MessageText, raw) == nil
}

func hubWSError(status int, code, param, msg string) map[string]any {
	e := map[string]any{"type": openaiErrorType(status), "code": code, "message": msg}
	if param != "" {
		e["param"] = param
	}
	return map[string]any{"type": "error", "status": status, "error": e}
}

// limitReached ends a connection that reached its age limit.
func (c *hubWSConn) limitReached(ctx context.Context) {
	c.emit(ctx, hubWSError(400, "websocket_connection_limit_reached", "",
		"Responses websocket connection limit reached (60 minutes). Create a new websocket connection to continue."))
	c.conn.Close(websocket.StatusNormalClosure, "connection limit reached")
}

type hubCreate struct {
	Type               string          `json:"type"`
	Model              string          `json:"model"`
	PreviousResponseID string          `json:"previous_response_id"`
	Input              json.RawMessage `json:"input"`
	Tools              []struct {
		Type string `json:"type"`
		Name string `json:"name"`
	} `json:"tools"`
	ResponseID     string         `json:"response_id"`
	ClientMetadata map[string]any `json:"client_metadata"`
	Metadata       map[string]any `json:"metadata"`
}

// handle answers one client message; false ends the connection.
func (c *hubWSConn) handle(ctx context.Context, data []byte) bool {
	var req hubCreate
	_ = json.Unmarshal(data, &req)
	turn := c.r.Clone(ctx)
	turn.Method = "WS"
	id := c.s.record(turn, data, req.Model, true, "")
	switch req.Type {
	case "response.create":
		if time.Now().After(c.deadline) || c.rule.ConnLimitTurns > 0 && c.turns >= c.rule.ConnLimitTurns {
			c.s.setStatus(id, 400)
			c.limitReached(ctx)
			return false
		}
	case "response.interrupt":
		c.s.setStatus(id, 400)
		return c.emit(ctx, map[string]any{"type": "response.interrupt.failed", "response_id": req.ResponseID})
	default:
		c.s.setStatus(id, 400)
		return c.emit(ctx, hubWSError(400, "invalid_request_error", "type",
			fmt.Sprintf("mock: unsupported message type %q", req.Type)))
	}
	b := c.s.resolve(c.r, req.Metadata)
	time.Sleep(b.delay)
	if b.status >= 400 {
		c.s.setStatus(id, b.status)
		return c.emit(ctx, hubWSError(b.status, "", "", fmt.Sprintf("mock: status %d", b.status)))
	}
	if req.PreviousResponseID != "" && (c.rule.PreviousResponseNotFound || req.PreviousResponseID != c.lastResponse) {
		c.s.setStatus(id, 400)
		c.lastResponse = ""
		return c.emit(ctx, hubWSError(400, "previous_response_not_found", "previous_response_id",
			fmt.Sprintf("Previous response with id '%s' not found.", req.PreviousResponseID)))
	}
	if req.Model == "" {
		c.s.setStatus(id, 400)
		return c.emit(ctx, hubWSError(400, "invalid_request_error", "model", "mock: missing required parameter: 'model'"))
	}
	c.s.setStatus(id, 200)
	if c.rule.Ping {
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := c.conn.Ping(pctx)
		cancel()
		if err != nil {
			return false
		}
	}
	return c.turn(ctx, id, req, data, b)
}

// turn streams one response; a response.interrupt for it stops the deltas.
func (c *hubWSConn) turn(ctx context.Context, id int64, req hubCreate, data []byte, b behaviour) bool {
	c.turns++
	respID := fmt.Sprintf("resp_mock_ws_%d_%d_%06d", c.id, c.turns, rand.IntN(1000000))
	msgID := fmt.Sprintf("msg_mock_ws_%d_%d", c.id, c.turns)
	created := time.Now().Unix()
	seq := 0
	ev := func(typ string, fields map[string]any) bool {
		fields["type"] = typ
		fields["sequence_number"] = seq
		seq++
		return c.emit(ctx, fields)
	}
	interrupted := false
	// poll takes a response.interrupt that arrived during the turn; any
	// other message waits for the turn to end (one request per connection
	// at a time).
	var pending [][]byte
	poll := func() bool {
		for {
			select {
			case m := <-c.msgs:
				var in hubCreate
				_ = json.Unmarshal(m, &in)
				if in.Type != "response.interrupt" {
					pending = append(pending, m)
					continue
				}
				r := c.r.Clone(ctx)
				r.Method = "WS"
				iid := c.s.record(r, m, "", true, "")
				if in.ResponseID != respID {
					c.s.setStatus(iid, 400)
					if !c.emit(ctx, map[string]any{"type": "response.interrupt.failed", "response_id": in.ResponseID}) {
						return false
					}
					continue
				}
				c.s.setStatus(iid, 200)
				interrupted = true
				if !c.emit(ctx, map[string]any{"type": "response.interrupt.accepted", "response_id": respID}) {
					return false
				}
			default:
				return true
			}
		}
	}
	envelope := func(status string, output []any, usage any) map[string]any {
		return responsesEnvelope(respID, created, req.Model, status, output, usage)
	}
	if !ev("response.created", map[string]any{"response": envelope("in_progress", []any{}, nil)}) {
		return false
	}
	if !c.rule.TurnStateOff {
		if !ev("response.metadata", map[string]any{"response_id": respID,
			"headers": map[string]any{"x-codex-turn-state": fmt.Sprintf("ts_mock_%d_%d", c.id, c.turns)}}) {
			return false
		}
	}
	if !c.emit(ctx, map[string]any{"type": "hub.rate_limits",
		"primary":   map[string]any{"used_percent": 12.5, "window_minutes": 300, "reset_at": time.Now().Add(3 * time.Hour).Unix()},
		"secondary": map[string]any{"used_percent": 3.0, "window_minutes": 10080, "reset_at": time.Now().Add(72 * time.Hour).Unix()},
	}) {
		return false
	}
	var output []any
	if call := hubToolCall(req, data, msgID); call != nil {
		output = append(output, call)
		if !ev("response.output_item.done", map[string]any{"output_index": 0, "item": call}) {
			return false
		}
	} else {
		if !ev("response.output_item.added", map[string]any{"output_index": 0,
			"item": responsesMessageItem(msgID, "in_progress", []any{})}) {
			return false
		}
		text := ""
		for _, part := range chunks(b.text) {
			if !poll() {
				return false
			}
			if interrupted {
				break
			}
			text += part
			if !ev("response.output_text.delta", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0, "delta": part}) {
				return false
			}
			time.Sleep(b.chunkDelay)
		}
		item := responsesMessageItem(msgID, "completed", []any{responsesTextPart(text)})
		output = append(output, item)
		if !ev("response.output_item.done", map[string]any{"output_index": 0, "item": item}) {
			return false
		}
	}
	if !poll() {
		return false
	}
	// The completed response lists no output (the items are only in the
	// output_item.done events), like the hub's SSE.
	if !ev("response.completed", map[string]any{"response": envelope("completed", []any{}, openaiResponsesUsage(b.usage))}) {
		return false
	}
	c.lastResponse = respID
	for _, m := range pending {
		if !c.handle(ctx, m) {
			return false
		}
	}
	return true
}

// hubToolCall is the function call a MOCK-TOOL-CALL request gets until
// its input carries a function_call_output: update_plan when offered (it
// runs nothing), else the first function tool.
func hubToolCall(req hubCreate, data []byte, msgID string) map[string]any {
	if !bytes.Contains(data, []byte(toolCallMarker)) || bytes.Contains(req.Input, []byte(`"function_call_output"`)) {
		return nil
	}
	name, args := "", "{}"
	for _, t := range req.Tools {
		if t.Type != "function" || t.Name == "" {
			continue
		}
		if t.Name == "update_plan" {
			name, args = t.Name, `{"plan":[{"step":"mock step","status":"completed"}]}`
			break
		}
		if name == "" {
			name = t.Name
		}
	}
	if name == "" {
		return nil
	}
	return map[string]any{"type": "function_call", "id": "fc_" + msgID, "call_id": "call_" + msgID,
		"name": name, "arguments": args, "status": "completed"}
}
