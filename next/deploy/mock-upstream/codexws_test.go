package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type codexWSClient struct {
	t    *testing.T
	ctx  context.Context
	conn *websocket.Conn
	resp *http.Response
}

func dialCodexWS(t *testing.T, ctx context.Context, srv *httptest.Server, key string) (*codexWSClient, error) {
	t.Helper()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + codexWSPath
	conn, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{
		"Authorization": {"Bearer " + key}, "chatgpt-account-id": {"acc-1"}}})
	if err != nil {
		return &codexWSClient{t: t, ctx: ctx, resp: resp}, err
	}
	t.Cleanup(func() { conn.CloseNow() })
	return &codexWSClient{t: t, ctx: ctx, conn: conn, resp: resp}, nil
}

func (c *codexWSClient) send(msg map[string]any) {
	c.t.Helper()
	raw, _ := json.Marshal(msg)
	if err := c.conn.Write(c.ctx, websocket.MessageText, raw); err != nil {
		c.t.Fatal(err)
	}
}

// read returns the events up to a terminal one (completed, error,
// interrupt.failed) and the read error that ended the stream, if any.
func (c *codexWSClient) read() ([]map[string]any, error) {
	var events []map[string]any
	for {
		_, data, err := c.conn.Read(c.ctx)
		if err != nil {
			return events, err
		}
		var ev map[string]any
		_ = json.Unmarshal(data, &ev)
		events = append(events, ev)
		switch ev["type"] {
		case "response.completed", "error", "response.interrupt.failed":
			return events, nil
		}
	}
}

func eventTypes(events []map[string]any) string {
	var out []string
	for _, e := range events {
		out = append(out, e["type"].(string))
	}
	return strings.Join(out, ",")
}

func create(model string, extra map[string]any) map[string]any {
	m := map[string]any{"type": "response.create", "model": model, "stream": true, "store": false, "input": []any{}}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestCodexWebSocketTurns(t *testing.T) {
	s := newServer()
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.rules["k"] = &controlRule{APIKey: "k", CodexWS: &codexWSRule{MaxMessageBytes: 4096}}
	c, err := dialCodexWS(t, ctx, srv, "k")
	if err != nil {
		t.Fatal(err)
	}
	h := c.resp.Header
	if h.Get("x-codex-websocket-max-message-bytes") != "4096" || !strings.HasPrefix(h.Get("x-codex-turn-state"), "ts_mock_conn_") ||
		h.Get("x-models-etag") == "" || h.Get("x-reasoning-included") != "true" {
		t.Fatalf("101 headers %v", h)
	}
	c.send(create("gpt-c", nil))
	events, err := c.read()
	if err != nil {
		t.Fatal(err)
	}
	want := "response.created,response.metadata,codex.rate_limits,response.output_item.added," +
		"response.output_text.delta,response.output_text.delta,response.output_text.delta,response.output_item.done,response.completed"
	if got := eventTypes(events); got != want {
		t.Fatalf("events %s", got)
	}
	if !strings.HasPrefix(get(events[1], "headers", "x-codex-turn-state").(string), "ts_mock_") ||
		get(events[2], "rate_limits", "primary", "window_minutes") != float64(300) ||
		get(events[8], "response", "usage", "input_tokens") != float64(DefaultUsage.InputTokens) {
		t.Fatalf("event contents %v", events)
	}
	first := get(events[8], "response", "id").(string)

	// Incremental: only the latest response may be continued.
	c.send(create("gpt-c", map[string]any{"previous_response_id": first}))
	events, _ = c.read()
	second := get(events[len(events)-1], "response", "id")
	if events[len(events)-1]["type"] != "response.completed" || second == first {
		t.Fatalf("continuation %v", events)
	}
	c.send(create("gpt-c", map[string]any{"previous_response_id": first}))
	events, _ = c.read()
	if e := events[0]; e["type"] != "error" || e["status"] != float64(400) ||
		get(e, "error", "code") != "previous_response_not_found" || get(e, "error", "param") != "previous_response_id" {
		t.Fatalf("stale continuation %v", events)
	}

	// Over the advertised size, and an unknown type.
	c.send(create("gpt-c", map[string]any{"input": strings.Repeat("x", 5000)}))
	if events, _ = c.read(); get(events[0], "error", "code") != "websocket_message_too_large" {
		t.Fatalf("too large %v", events)
	}
	c.send(map[string]any{"type": "response.cancel"})
	if events, _ = c.read(); events[0]["type"] != "error" {
		t.Fatalf("unknown type %v", events)
	}
	// An interrupt outside a turn fails.
	c.send(map[string]any{"type": "response.interrupt", "response_id": "resp_x", "mode": "discard_partial_items"})
	if events, _ = c.read(); events[0]["type"] != "response.interrupt.failed" || events[0]["response_id"] != "resp_x" {
		t.Fatalf("idle interrupt %v", events)
	}
}

func TestCodexWebSocketInterrupt(t *testing.T) {
	s := newServer()
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.rules["k"] = &controlRule{APIKey: "k", ChunkDelayMS: 200, Text: "one two three four five six seven eight"}
	c, err := dialCodexWS(t, ctx, srv, "k")
	if err != nil {
		t.Fatal(err)
	}
	c.send(create("gpt-c", nil))
	var respID string
	var events []map[string]any
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ev map[string]any
		_ = json.Unmarshal(data, &ev)
		events = append(events, ev)
		if ev["type"] == "response.created" {
			respID = get(ev, "response", "id").(string)
		}
		if ev["type"] == "response.output_text.delta" && len(events) == 5 {
			c.send(map[string]any{"type": "response.interrupt", "response_id": respID, "mode": "discard_partial_items"})
		}
		if ev["type"] == "response.completed" {
			break
		}
	}
	got := eventTypes(events)
	if !strings.Contains(got, "response.interrupt.accepted,response.output_item.done,response.completed") ||
		strings.Count(got, "response.output_text.delta") >= len(chunks("one two three four five six seven eight")) {
		t.Fatalf("interrupted turn %s", got)
	}
}

func TestCodexWebSocketConnectionLimit(t *testing.T) {
	s := newServer()
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// By turns: the third request ends the connection.
	s.rules["turns"] = &controlRule{APIKey: "turns", CodexWS: &codexWSRule{ConnLimitTurns: 2}}
	c, err := dialCodexWS(t, ctx, srv, "turns")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		c.send(create("gpt-c", nil))
		if events, err := c.read(); err != nil || events[len(events)-1]["type"] != "response.completed" {
			t.Fatalf("turn %d: %v %v", i, events, err)
		}
	}
	c.send(create("gpt-c", nil))
	events, _ := c.read()
	if get(events[0], "error", "code") != "websocket_connection_limit_reached" {
		t.Fatalf("limit %v", events)
	}
	if _, _, err := c.conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("close after limit: %v", err)
	}
	// By age, while idle.
	s.rules["age"] = &controlRule{APIKey: "age", CodexWS: &codexWSRule{ConnLimitMS: 100}}
	c, err = dialCodexWS(t, ctx, srv, "age")
	if err != nil {
		t.Fatal(err)
	}
	events, _ = c.read()
	if get(events[0], "error", "code") != "websocket_connection_limit_reached" {
		t.Fatalf("age limit %v", events)
	}
}

func TestCodexWebSocketHandshakeAndPing(t *testing.T) {
	s := newServer()
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.rules["unauth"] = &controlRule{APIKey: "unauth", Status: 401}
	s.rules["limited"] = &controlRule{APIKey: "limited", CodexWS: &codexWSRule{HandshakeStatus: 429}}
	s.rules["http"] = &controlRule{APIKey: "http", CodexWS: &codexWSRule{HandshakeStatus: 426}}
	for key, status := range map[string]int{"unauth": 401, "limited": 429, "http": 426} {
		c, err := dialCodexWS(t, ctx, srv, key)
		if err == nil || c.resp == nil || c.resp.StatusCode != status {
			t.Fatalf("%s: %v %v", key, c.resp, err)
		}
		body, _ := io.ReadAll(c.resp.Body)
		if status == 429 && (c.resp.Header.Get("x-codex-primary-used-percent") != "100" || !strings.Contains(string(body), "usage_limit_reached")) {
			t.Fatalf("429 %v %s", c.resp.Header, body)
		}
	}
	// Ping before the turn: the client library answers it while reading.
	s.rules["ping"] = &controlRule{APIKey: "ping", CodexWS: &codexWSRule{Ping: true, TurnStateOff: true}}
	c, err := dialCodexWS(t, ctx, srv, "ping")
	if err != nil {
		t.Fatal(err)
	}
	if c.resp.Header.Get("x-codex-turn-state") != "" || c.resp.Header.Get("x-codex-websocket-max-message-bytes") != "" {
		t.Fatalf("101 headers %v", c.resp.Header)
	}
	c.send(create("gpt-c", nil))
	events, err := c.read()
	if err != nil || events[len(events)-1]["type"] != "response.completed" || strings.Contains(eventTypes(events), "response.metadata") {
		t.Fatalf("ping turn %v %v", events, err)
	}

	resp, err := http.Get(srv.URL + "/backend-api/wham/accounts/check")
	if err != nil {
		t.Fatal(err)
	}
	var check map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&check)
	resp.Body.Close()
	accounts, _ := check["accounts"].([]any)
	if len(accounts) != 1 || get(accounts[0].(map[string]any), "account_routing_override") != "NO_CONSTRAINT" {
		t.Fatalf("accounts/check %v", check)
	}
}

func TestCodexToolCall(t *testing.T) {
	req := codexCreate{Input: json.RawMessage(`[{"type":"message","content":"MOCK-TOOL-CALL"}]`)}
	req.Tools = append(req.Tools, struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}{"function", "exec_command"}, struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}{"function", "update_plan"})
	data, _ := json.Marshal(req)
	call := codexToolCall(req, data, "m1")
	if call == nil || call["name"] != "update_plan" || call["call_id"] != "call_m1" {
		t.Fatalf("call %v", call)
	}
	req.Input = json.RawMessage(`[{"type":"function_call_output","call_id":"call_m1","output":"ok"},"MOCK-TOOL-CALL"]`)
	data, _ = json.Marshal(req)
	if codexToolCall(req, data, "m2") != nil {
		t.Fatal("tool called again after its output")
	}
}
