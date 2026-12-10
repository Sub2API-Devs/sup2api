package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// The codex account types serve the Responses WebSocket natively: the core
// hands each turn to the codex helper (sub2api-codex-cli) over the
// transport bridge's /ws, and the helper opens the upstream WebSocket to the
// Codex backend itself, with the official client's handshake and frames
// (thread #27, codex-ws-design.md §2, §3, §6). In the E2E stack the Codex
// backend is mock-upstream's GET /backend-api/codex/responses (codexws.go).
//
// Byte-level fingerprints (header order, TLS, frames) are not checked here:
// the mock records headers as a map. They are compared with fpcapture
// against the official client's golden samples (tools/fpcapture/golden).

// codexWSRule installs a mock rule with a codex_ws part for an access token
// (mock-upstream codexWSRule).
func codexWSRule(t testing.TB, m *Mock, key string, rule map[string]any, extra map[string]any) {
	t.Helper()
	body := map[string]any{"api_key": key, "codex_ws": rule}
	for k, v := range extra {
		body[k] = v
	}
	if resp := m.c.Do(t, http.MethodPost, "/__control", body); resp.Status != 200 {
		t.Fatalf("mock rule: %s", resp)
	}
}

// codexWSTenant is a group with one codex_oauth account (access token k),
// optionally behind the mock as its HTTP proxy.
func (e *Env) codexWSTenant(admin *Session, name, k string, proxied bool) *Tenant {
	e.T.Helper()
	spec := AccountSpec{PluginKey: "codex", Type: "codex_oauth", Credentials: codexCreds(k)}
	if proxied {
		spec.Extra = map[string]any{"proxy_url": e.MockInternalURL}
	}
	return e.singleAccount(admin, name, spec, k, "gpt", name)
}

// wsSend writes one client message.
func wsSend(ctx context.Context, t testing.TB, conn *websocket.Conn, msg map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(msg)
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("websocket write: %v", err)
	}
}

func eventOf(events []gjson.Result, typ string) (gjson.Result, bool) {
	for _, ev := range events {
		if ev.Get("type").String() == typ {
			return ev, true
		}
	}
	return gjson.Result{}, false
}

// codexHandshakeHeaders are the handshake values the codex plugin and helper
// must send as the official client does (design §2.2, §2.3; golden sample
// ws-direct of 0.176.0-alpha.25).
func checkCodexHandshake(t testing.TB, r MockRequest, k string, proxied bool) {
	t.Helper()
	if r.Method != http.MethodGet || r.Path != "/backend-api/codex/responses" || r.Host != "chatgpt.com" || !r.TLS || r.Proxied != proxied {
		t.Fatalf("handshake %s %s host %s tls=%v proxied=%v", r.Method, r.Path, r.Host, r.TLS, r.Proxied)
	}
	want := map[string]string{
		"authorization":            "Bearer " + k,
		"chatgpt-account-id":       "acct-e2e",
		"openai-beta":              "responses_websockets=2026-02-06",
		"x-codex-exclude":          "tools,usage.attribution",
		"x-codex-beta-features":    "remote_compaction_v2",
		"sec-websocket-extensions": "permessage-deflate; client_max_window_bits",
		"sec-websocket-version":    "13",
	}
	for h, v := range want {
		if got := r.Header(h); got != v {
			t.Errorf("handshake %s = %q, want %q", h, got, v)
		}
	}
	for _, h := range []string{"version", "originator", "user-agent", "x-codex-exclude-stream-fields",
		"x-client-request-id", "x-codex-installation-id", "session-id", "thread-id", "x-codex-window-id", "x-codex-routing-hint"} {
		if r.Header(h) == "" {
			t.Errorf("handshake without %s: %s", h, r.Headers.Raw)
		}
	}
	// Never sent by the official CLI at the handshake (0.175.0 carries
	// x-codex-installation-id via add_responses_installation_id, while turn
	// state rides per message in client_metadata).
	for _, h := range []string{"x-codex-turn-state", "x-oai-attestation", "traceparent", "x-responsesapi-include-timing-metrics", "origin"} {
		if r.Header(h) != "" {
			t.Errorf("handshake sends %s: %s", h, r.Headers.Raw)
		}
	}
	if !strings.HasPrefix(r.Header("x-codex-routing-hint"), "model=") {
		t.Errorf("routing hint %q", r.Header("x-codex-routing-hint"))
	}
}

// AC 45: codex native Responses WebSocket.
//
//   - Direct and through the account's proxy, the first turn opens one
//     upstream WebSocket with the official client's handshake values; every
//     turn is a response.create in the official shape (client_metadata with
//     the installation id and a fresh x-codex-ws-stream-request-start-ms);
//     the upstream's events reach the client as they are (response.metadata,
//     codex.rate_limits included) and each turn is billed once.
//   - The turn state is the upstream connection's: a value the client puts
//     in client_metadata never reaches the upstream; the tool call's
//     follow-up carries the state the upstream sent in the turn.
//   - An incremental request naming the connection's latest response keeps
//     previous_response_id; one naming a response of no upstream connection
//     is answered previous_response_not_found by the helper, without an
//     upstream turn.
//   - response.interrupt during a turn reaches the upstream: the client gets
//     response.interrupt.accepted, then the terminal event.
//   - websocket_connection_limit_reached reaches the client; the next turn
//     opens a new upstream connection.
//   - A refused handshake (401, 429) is an error for the turn and opens no
//     upstream turn.
func TestAC45_CodexNativeWebSocket(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	m := e.Mock()
	e.EnsurePlugin(admin, "codex", "")

	for _, proxied := range []bool{false, true} {
		name := map[bool]string{false: "direct", true: "proxied"}[proxied]
		t.Run("turns/"+name, func(t *testing.T) {
			e := e.With(t)
			k := fmt.Sprintf("at-ws-codex-%s-%d", e.RunID, nextSeq())
			tn := e.codexWSTenant(admin, "codex-ws-"+name, k, proxied)
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			mark := m.Mark(t)
			conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
			defer conn.CloseNow()

			prompt := "MOCK-TOOL-CALL codex ws " + e.Name("p")
			first := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "stream": true, "store": false,
				"input":           []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": prompt}}}},
				"tools":           []any{map[string]any{"type": "function", "name": "update_plan", "parameters": map[string]any{"type": "object"}}},
				"client_metadata": map[string]any{"x-codex-turn-state": "ts-from-the-client"}})
			done := first[len(first)-1]
			if done.Get("type").String() != "response.completed" {
				t.Fatalf("first turn: %v", first)
			}
			call, ok := eventOf(first, "response.output_item.done")
			if !ok || call.Get("item.type").String() != "function_call" || call.Get("item.name").String() != "update_plan" {
				t.Fatalf("no tool call: %v", first)
			}
			if _, ok := eventOf(first, "codex.rate_limits"); !ok {
				t.Errorf("codex.rate_limits not passed to the client: %v", first)
			}
			if _, ok := eventOf(first, "response.metadata"); !ok {
				t.Errorf("response.metadata not passed to the client: %v", first)
			}
			respID := done.Get("response.id").String()
			// The tool's follow-up: incremental on the same connection.
			second := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "stream": true, "store": false,
				"previous_response_id": respID,
				"input":                []any{map[string]any{"type": "function_call_output", "call_id": call.Get("item.call_id").String(), "output": "plan updated"}},
				"tools":                []any{map[string]any{"type": "function", "name": "update_plan", "parameters": map[string]any{"type": "object"}}}})
			if last := second[len(second)-1]; last.Get("type").String() != "response.completed" || last.Get("response.usage.output_tokens").Int() != MockOutputTokens {
				t.Fatalf("follow-up turn: %v", second)
			}
			conn.Close(websocket.StatusNormalClosure, "")

			handshakes, turns := wsCalls(mockCallsOf(t, m, mark, k))
			if len(handshakes) != 1 || len(turns) != 2 {
				t.Fatalf("upstream: %d handshakes, %d turns, want 1 and 2", len(handshakes), len(turns))
			}
			checkCodexHandshake(t, handshakes[0], k, proxied)
			for i, r := range turns {
				b := gjson.Parse(r.Body)
				if b.Get("type").String() != "response.create" || b.Get("model").String() != tn.Model || !b.Get("stream").Bool() || b.Get("store").Bool() {
					t.Fatalf("turn %d message: %s", i, r.Body)
				}
				cm := b.Get("client_metadata")
				if cm.Get("x-codex-installation-id").String() == "" || cm.Get("x-codex-ws-stream-request-start-ms").Int() == 0 {
					t.Errorf("turn %d client_metadata: %s", i, cm.Raw)
				}
				if strings.Contains(r.Body, "ts-from-the-client") {
					t.Errorf("turn %d forwards the client's turn state: %s", i, cm.Raw)
				}
				if b.Get("instructions").Exists() {
					t.Errorf("turn %d has instructions (not in the WebSocket request shape)", i)
				}
			}
			if !strings.Contains(turns[0].Body, prompt) {
				t.Errorf("first turn lost the prompt: %s", turns[0].Body)
			}
			follow := gjson.Parse(turns[1].Body)
			if follow.Get("previous_response_id").String() != respID {
				t.Errorf("follow-up previous_response_id = %q, want %q", follow.Get("previous_response_id").String(), respID)
			}
			if ts := follow.Get(`client_metadata.x-codex-turn-state`).String(); !strings.HasPrefix(ts, "ts_mock_") {
				t.Errorf("follow-up turn state %q, want the upstream's", ts)
			}

			var billed int
			Eventually(t, 30*time.Second, time.Second, "two billed codex websocket turns", func() bool {
				billed = 0
				for _, u := range admin.ListAll(t, "/usage", "user_id", fmt.Sprint(tn.User.UserID)) {
					if u.Get("account_id").Int() == tn.Accounts[0].ID && u.Get("billing_status").String() == "billed" {
						billed++
					}
				}
				return billed == 2
			})
		})
	}

	t.Run("stale previous_response_id", func(t *testing.T) {
		e := e.With(t)
		k := fmt.Sprintf("at-ws-codex-stale-%s-%d", e.RunID, nextSeq())
		tn := e.codexWSTenant(admin, "codex-ws-stale", k, false)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		mark := m.Mark(t)
		conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
		defer conn.CloseNow()
		events := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model,
			"previous_response_id": "resp_of_another_connection", "input": "continue " + e.Name("p")})
		last := events[len(events)-1]
		if last.Get("type").String() != "error" || last.Get("error.code").String() != "previous_response_not_found" || last.Get("status").Int() != 400 {
			t.Fatalf("stale continuation: %v", events)
		}
		// The client sends the request again in full: answered normally.
		events = wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": "full " + e.Name("p")})
		if events[len(events)-1].Get("type").String() != "response.completed" {
			t.Fatalf("full resend: %v", events)
		}
		_, turns := wsCalls(mockCallsOf(t, m, mark, k))
		for _, r := range turns {
			if strings.Contains(r.Body, "resp_of_another_connection") {
				t.Fatalf("a foreign previous_response_id reached the upstream: %s", r.Body)
			}
		}
	})

	t.Run("interrupt", func(t *testing.T) {
		e := e.With(t)
		k := fmt.Sprintf("at-ws-codex-int-%s-%d", e.RunID, nextSeq())
		tn := e.codexWSTenant(admin, "codex-ws-int", k, false)
		codexWSRule(t, m, k, map[string]any{}, map[string]any{"chunk_delay_ms": 300, "text": "one two three four five six seven eight nine ten"})
		defer m.ClearRule(t, k)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		mark := m.Mark(t)
		conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
		defer conn.CloseNow()
		wsSend(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": "long " + e.Name("p")})
		var types []string
		respID, sent := "", false
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("read after %v: %v", types, err)
			}
			ev := gjson.ParseBytes(data)
			typ := ev.Get("type").String()
			types = append(types, typ)
			if typ == "response.created" {
				respID = ev.Get("response.id").String()
			}
			if typ == "response.output_text.delta" && !sent {
				wsSend(ctx, t, conn, map[string]any{"type": "response.interrupt", "response_id": respID, "mode": "discard_partial_items"})
				sent = true
			}
			if typ == "response.completed" || typ == "error" || typ == "response.interrupt.failed" {
				break
			}
		}
		got := strings.Join(types, ",")
		_, turns := wsCalls(mockCallsOf(t, m, mark, k))
		var interrupts int
		for _, r := range turns {
			if gjson.Get(r.Body, "type").String() == "response.interrupt" {
				interrupts++
			}
		}
		if interrupts != 1 {
			t.Fatalf("response.interrupt reached the upstream %d times (events %s)", interrupts, got)
		}
		if !strings.Contains(got, "response.interrupt.accepted") || !strings.HasSuffix(got, "response.completed") {
			t.Fatalf("interrupted turn: %s", got)
		}
	})

	t.Run("connection limit", func(t *testing.T) {
		e := e.With(t)
		k := fmt.Sprintf("at-ws-codex-limit-%s-%d", e.RunID, nextSeq())
		tn := e.codexWSTenant(admin, "codex-ws-limit", k, false)
		codexWSRule(t, m, k, map[string]any{"conn_limit_turns": 1}, nil)
		defer m.ClearRule(t, k)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		mark := m.Mark(t)
		conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
		defer conn.CloseNow()
		turn := func(p string) []gjson.Result {
			return wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": p + " " + e.Name("p")})
		}
		if ev := turn("one"); ev[len(ev)-1].Get("type").String() != "response.completed" {
			t.Fatalf("first turn: %v", ev)
		}
		if ev := turn("two"); ev[len(ev)-1].Get("error.code").String() != "websocket_connection_limit_reached" {
			t.Fatalf("limit not passed on: %v", ev)
		}
		if ev := turn("three"); ev[len(ev)-1].Get("type").String() != "response.completed" {
			t.Fatalf("turn after the limit: %v", ev)
		}
		handshakes, _ := wsCalls(mockCallsOf(t, m, mark, k))
		if len(handshakes) != 2 {
			t.Fatalf("handshakes = %d, want 2 (a new connection after the limit)", len(handshakes))
		}
	})

	for _, status := range []int{401, 429} {
		t.Run(fmt.Sprintf("handshake %d", status), func(t *testing.T) {
			e := e.With(t)
			k := fmt.Sprintf("at-ws-codex-%d-%s-%d", status, e.RunID, nextSeq())
			tn := e.codexWSTenant(admin, fmt.Sprintf("codex-ws-%d", status), k, false)
			codexWSRule(t, m, k, map[string]any{"handshake_status": status}, nil)
			defer m.ClearRule(t, k)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			mark := m.Mark(t)
			conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
			defer conn.CloseNow()
			events := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": "refused " + e.Name("p")})
			if last := events[len(events)-1]; last.Get("type").String() != "error" {
				t.Fatalf("refused handshake: %v", events)
			}
			handshakes, turns := wsCalls(mockCallsOf(t, m, mark, k))
			if len(handshakes) == 0 || len(turns) != 0 {
				t.Fatalf("upstream: %d handshakes, %d turns", len(handshakes), len(turns))
			}
			for _, h := range handshakes {
				if h.Status != status {
					t.Fatalf("handshake status %d, want %d", h.Status, status)
				}
			}
		})
	}
}
