package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// The Codex backend's Responses WebSocket mode (GET /backend-api/codex/
// responses, upgraded), as the official Codex CLI uses it (openai/codex
// codex-api/src/endpoint/responses_websocket.rs):
//
//   - the 101 carries x-codex-turn-state, x-models-etag, x-reasoning-included
//     and, when configured, x-codex-websocket-max-message-bytes;
//   - every response.create is answered with response.created, a
//     response.metadata whose headers carry the turn's x-codex-turn-state,
//     codex.rate_limits, the text deltas, output_item.done and
//     response.completed (with usage);
//   - a previous_response_id must name the connection's latest response
//     (store=false keeps only that one, in memory); anything else is the
//     error previous_response_not_found;
//   - response.interrupt during a turn stops it: response.interrupt.accepted,
//     then the terminal event; outside a turn, or for another response id,
//     response.interrupt.failed;
//   - the connection lives at most MOCK_CODEX_WS_CONN_LIMIT_MS (default 60
//     minutes; or conn_limit_turns requests): then, idle or at the next
//     request, websocket_connection_limit_reached and a close;
//   - a body marker MOCK-TOOL-CALL makes the first turn call a tool (the
//     follow-up, with the function_call_output, is the incremental request).
//
// Behaviour per API key (the account's access token), in /__control rules
// under "codex_ws" (codexWSRule), or the usual status/delay rules: a status
// rejects the handshake (401, 429 with rate-limit headers, 426 makes the
// official client fall back to HTTP).

// codexWSRule is the codex_ws part of a control rule.
type codexWSRule struct {
	// HandshakeStatus rejects the upgrade with this status.
	HandshakeStatus int `json:"handshake_status,omitempty"`
	// MaxMessageBytes is sent as x-codex-websocket-max-message-bytes; a
	// larger client message is answered with an error event.
	MaxMessageBytes int `json:"max_message_bytes,omitempty"`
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

const codexWSPath = "/backend-api/codex/responses"

var codexWSConnSeq atomic.Int64

// codexWSDefaults reads the environment defaults of the connection limit
// and the message size limit.
func codexWSDefaults() (limit time.Duration, maxBytes int) {
	limit = 60 * time.Minute
	if v, err := strconv.Atoi(os.Getenv("MOCK_CODEX_WS_CONN_LIMIT_MS")); err == nil && v > 0 {
		limit = time.Duration(v) * time.Millisecond
	}
	maxBytes, _ = strconv.Atoi(os.Getenv("MOCK_CODEX_WS_MAX_MESSAGE_BYTES"))
	return limit, maxBytes
}

func (s *server) hasCodexWSRule(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rules[key]
	return r != nil && r.CodexWS != nil
}

func (s *server) codexWSRule(key string) codexWSRule {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.rules[key]; r != nil && r.CodexWS != nil {
		return *r.CodexWS
	}
	return codexWSRule{}
}

// codexHandshakeError answers a refused upgrade the way the Codex backend
// answers HTTP errors.
func codexHandshakeError(w http.ResponseWriter, status int) {
	if status == http.StatusTooManyRequests {
		h := w.Header()
		h.Set("x-codex-primary-used-percent", "100")
		h.Set("x-codex-primary-window-minutes", "300")
		h.Set("x-codex-primary-reset-at", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		h.Set("retry-after", "3600")
		writeJSON(w, status, map[string]any{"error": map[string]any{"type": "usage_limit_reached",
			"message": "mock: The usage limit has been reached", "plan_type": "plus",
			"resets_at": time.Now().Add(time.Hour).Unix()}})
		return
	}
	if status == http.StatusUpgradeRequired {
		writeJSON(w, status, map[string]any{
			"detail": "mock: websockets are not available",
			"error":  map[string]any{"code": "local_ws_capacity", "message": "mock: websockets are not available"},
		})
		return
	}
	writeOpenAIMockError(w, status)
}

type codexWSConn struct {
	s        *server
	conn     *websocket.Conn
	r        *http.Request
	id       int64
	rule     codexWSRule
	maxBytes int
	// lastResponse is the latest completed response of the connection (the
	// only one a previous_response_id may name).
	lastResponse string
	turns        int
	deadline     time.Time
	msgs         chan []byte
	readErr      chan error
}

func (s *server) codexResponsesWebSocket(w http.ResponseWriter, r *http.Request) {
	id := s.record(r, nil, "", true, "")
	rule := s.codexWSRule(requestKey(r))
	b := s.resolve(r, nil)
	status := rule.HandshakeStatus
	if status == 0 && b.status >= 400 {
		status = b.status
	}
	if status >= 400 {
		s.setStatus(id, status)
		codexHandshakeError(w, status)
		return
	}
	limit, maxBytes := codexWSDefaults()
	if rule.ConnLimitMS > 0 {
		limit = time.Duration(rule.ConnLimitMS) * time.Millisecond
	}
	if rule.MaxMessageBytes > 0 {
		maxBytes = rule.MaxMessageBytes
	}
	seq := codexWSConnSeq.Add(1)
	if maxBytes > 0 {
		w.Header().Set("x-codex-websocket-max-message-bytes", strconv.Itoa(maxBytes))
	}
	if !rule.TurnStateOff {
		w.Header().Set("x-codex-turn-state", fmt.Sprintf("ts_mock_conn_%d", seq))
	}
	w.Header().Set("x-models-etag", "mock-models-etag")
	w.Header().Set("x-reasoning-included", "true")
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		s.setStatus(id, 400)
		return
	}
	s.setStatus(id, 101)
	conn.SetReadLimit(256 << 20)
	defer conn.CloseNow()
	c := &codexWSConn{s: s, conn: conn, r: r, id: seq, rule: rule, maxBytes: maxBytes, deadline: time.Now().Add(limit),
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

func (c *codexWSConn) readLoop(ctx context.Context) {
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			c.readErr <- err
			return
		}
		c.msgs <- data
	}
}

func (c *codexWSConn) emit(ctx context.Context, fields map[string]any) bool {
	raw, _ := json.Marshal(fields)
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.conn.Write(wctx, websocket.MessageText, raw) == nil
}

func codexWSError(status int, code, param, msg string) map[string]any {
	e := map[string]any{"type": openaiErrorType(status), "code": code, "message": msg}
	if param != "" {
		e["param"] = param
	}
	return map[string]any{"type": "error", "status": status, "error": e}
}

// limitReached ends a connection that reached its age limit.
func (c *codexWSConn) limitReached(ctx context.Context) {
	c.emit(ctx, codexWSError(400, "websocket_connection_limit_reached", "",
		"Responses websocket connection limit reached (60 minutes). Create a new websocket connection to continue."))
	c.conn.Close(websocket.StatusNormalClosure, "connection limit reached")
}

type codexCreate struct {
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
func (c *codexWSConn) handle(ctx context.Context, data []byte) bool {
	var req codexCreate
	_ = json.Unmarshal(data, &req)
	turn := c.r.Clone(ctx)
	turn.Method = "WS"
	id := c.s.record(turn, data, req.Model, true, "")
	if c.maxBytes > 0 && len(data) > c.maxBytes {
		c.s.setStatus(id, 400)
		return c.emit(ctx, codexWSError(400, "websocket_message_too_large", "",
			fmt.Sprintf("mock: message of %d bytes is over the limit of %d", len(data), c.maxBytes)))
	}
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
		return c.emit(ctx, codexWSError(400, "invalid_request_error", "type",
			fmt.Sprintf("mock: unsupported message type %q", req.Type)))
	}
	b := c.s.resolve(c.r, req.Metadata)
	time.Sleep(b.delay)
	if b.status >= 400 {
		c.s.setStatus(id, b.status)
		return c.emit(ctx, codexWSError(b.status, "", "", fmt.Sprintf("mock: status %d", b.status)))
	}
	if req.PreviousResponseID != "" && (c.rule.PreviousResponseNotFound || req.PreviousResponseID != c.lastResponse) {
		c.s.setStatus(id, 400)
		c.lastResponse = ""
		return c.emit(ctx, codexWSError(400, "previous_response_not_found", "previous_response_id",
			fmt.Sprintf("Previous response with id '%s' not found.", req.PreviousResponseID)))
	}
	if req.Model == "" {
		c.s.setStatus(id, 400)
		return c.emit(ctx, codexWSError(400, "invalid_request_error", "model", "mock: missing required parameter: 'model'"))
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
func (c *codexWSConn) turn(ctx context.Context, id int64, req codexCreate, data []byte, b behaviour) bool {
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
	// other message waits for the turn to end (the Codex backend serves one
	// request per connection at a time).
	var pending [][]byte
	poll := func() bool {
		for {
			select {
			case m := <-c.msgs:
				var in codexCreate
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
	if !c.emit(ctx, map[string]any{"type": "codex.rate_limits", "plan_type": "plus", "rate_limits": map[string]any{
		"primary":   map[string]any{"used_percent": 12.5, "window_minutes": 300, "reset_at": time.Now().Add(3 * time.Hour).Unix()},
		"secondary": map[string]any{"used_percent": 3.0, "window_minutes": 10080, "reset_at": time.Now().Add(72 * time.Hour).Unix()},
	}, "credits": nil}) {
		return false
	}
	var output []any
	if call := codexToolCall(req, data, msgID); call != nil {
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
	// output_item.done events), like the Codex backend's SSE.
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

// codexToolCall is the function call a MOCK-TOOL-CALL request gets until
// its input carries a function_call_output: update_plan when offered (it
// runs nothing), else the first function tool.
func codexToolCall(req codexCreate, data []byte, msgID string) map[string]any {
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

// codexWhamRoutes are the ChatGPT backend calls the official client makes
// before it opens the Responses connection: workspace routing discovery
// (without an answer it refuses to use the WebSocket).
func (s *server) codexWhamRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /backend-api/wham/accounts/check", func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, nil, "", false, "")
		s.setStatus(id, http.StatusOK)
		account := strings.TrimSpace(r.Header.Get("chatgpt-account-id"))
		writeJSON(w, http.StatusOK, map[string]any{
			"accounts": []any{map[string]any{"id": account, "name": "mock workspace",
				"workspace_backend_origin": "https://chatgpt.com/", "account_routing_override": "NO_CONSTRAINT"}},
			"default_account_id": account,
		})
	})
}
