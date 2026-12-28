package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// The codex 0.9.0 thin adapter forwards Responses WebSocket sessions natively
// to codex-hub (GET <hub_base_url>/v1/responses) with Bearer account_api_key,
// X-Codex-Hub-Ws-Init (base64url JSON seed carrying model, prompt_cache_key,
// previous_response_id, client_metadata), and X-Codex-Hub-* context headers.

// codexWSRule installs a mock rule with a codex_ws part for an account API key.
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

// codexWSTenant is a group with one codex_oauth account (account_api_key k),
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

// checkCodexHandshake verifies the WebSocket upgrade headers the codex 0.9.0
// thin plugin sends to codex-hub GET /v1/responses.
func checkCodexHandshake(t testing.TB, r MockRequest, k, model string, proxied bool) {
	t.Helper()
	if r.Method != http.MethodGet || r.Path != "/v1/responses" || r.Proxied != proxied {
		t.Fatalf("handshake %s %s proxied=%v (want %v)", r.Method, r.Path, r.Proxied, proxied)
	}
	if got := r.Header("authorization"); got != "Bearer "+k {
		t.Errorf("handshake authorization = %q, want Bearer %s", got, k)
	}
	if got := r.Header("x-codex-hub-client-protocol"); got != "openai.responses_ws" {
		t.Errorf("handshake x-codex-hub-client-protocol = %q", got)
	}
	if got := r.Header("x-codex-hub-upstream-model"); got != model {
		t.Errorf("handshake x-codex-hub-upstream-model = %q, want %q", got, model)
	}
	if r.Header("x-codex-hub-request-id") == "" {
		t.Errorf("handshake missing x-codex-hub-request-id: %s", r.Headers.Raw)
	}
	rawSeed, err := base64.RawURLEncoding.DecodeString(r.Header("x-codex-hub-ws-init"))
	if err != nil || gjson.GetBytes(rawSeed, "model").String() != model {
		t.Errorf("handshake x-codex-hub-ws-init = %q (decoded %q, err=%v)", r.Header("x-codex-hub-ws-init"), string(rawSeed), err)
	}
}

// AC 45: codex 0.9.0 native Responses WebSocket forwarding to codex-hub.
func TestAC45_CodexNativeWebSocket(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	m := e.Mock()
	e.EnsurePlugin(admin, "codex", "")
	e.ensureCodexHubSettings(admin)

	for _, proxied := range []bool{false, true} {
		name := map[bool]string{false: "direct", true: "proxied"}[proxied]
		t.Run("turns/"+name, func(t *testing.T) {
			e := e.With(t)
			k := fmt.Sprintf("cxh_ak_ws_%s_%d", e.RunID, nextSeq())
			tn := e.codexWSTenant(admin, "codex-ws-"+name, k, proxied)
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			mark := m.Mark(t)
			conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
			defer conn.CloseNow()

			prompt := "MOCK-TOOL-CALL codex ws " + e.Name("p")
			first := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "stream": true, "store": false,
				"input": []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": prompt}}}},
				"tools": []any{map[string]any{"type": "function", "name": "update_plan", "parameters": map[string]any{"type": "object"}}}})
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
			checkCodexHandshake(t, handshakes[0], k, tn.Model, proxied)
			for i, r := range turns {
				b := gjson.Parse(r.Body)
				if b.Get("type").String() != "response.create" || b.Get("model").String() != tn.Model {
					t.Fatalf("turn %d message: %s", i, r.Body)
				}
			}
			if !strings.Contains(turns[0].Body, prompt) {
				t.Errorf("first turn lost the prompt: %s", turns[0].Body)
			}
			if got := gjson.Get(turns[1].Body, "previous_response_id").String(); got != respID {
				t.Errorf("follow-up previous_response_id = %q, want %q", got, respID)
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
		k := fmt.Sprintf("cxh_ak_ws_stale_%s_%d", e.RunID, nextSeq())
		tn := e.codexWSTenant(admin, "codex-ws-stale", k, false)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
		defer conn.CloseNow()
		events := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model,
			"previous_response_id": "resp_of_another_connection", "input": "continue " + e.Name("p")})
		last := events[len(events)-1]
		if last.Get("type").String() != "error" || last.Get("error.code").String() != "previous_response_not_found" || last.Get("status").Int() != 400 {
			t.Fatalf("stale continuation: %v", events)
		}
		events = wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": "full " + e.Name("p")})
		if events[len(events)-1].Get("type").String() != "response.completed" {
			t.Fatalf("full resend: %v", events)
		}
	})

	t.Run("interrupt", func(t *testing.T) {
		e := e.With(t)
		k := fmt.Sprintf("cxh_ak_ws_int_%s_%d", e.RunID, nextSeq())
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
		k := fmt.Sprintf("cxh_ak_ws_limit_%s_%d", e.RunID, nextSeq())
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
			k := fmt.Sprintf("cxh_ak_ws_%d_%s_%d", status, e.RunID, nextSeq())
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
