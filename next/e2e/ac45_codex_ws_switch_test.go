package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// AC 45 (plugin settings): the codex plugin's native WebSocket switch
// (native_websocket) and per-account upstream connection cap
// (ws_max_connections).
//
//   - Switched off, a codex WebSocket session goes over the core's HTTP
//     bridge: every turn is a POST to the Codex backend, an incremental
//     turn carries the session's history, each turn is billed.
//   - Switched off while a native session is open: once its upstream
//     connection has ended (the upstream's 60-minute age limit; or ended
//     with a reconnect that would meet a 401), the next turn closes the
//     session with 1012 (service restart) instead of connecting again, and
//     no account is cooled down.
//   - With the cap at 2, a third concurrent session on the preferred
//     account is refused by the helper locally and fails over to the next
//     account, which is not cooled down either.
func TestAC45_CodexWebSocketSwitch(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	m := e.Mock()
	e.EnsurePlugin(admin, "codex", "")
	restore := e.codexSettings(t, admin, nil)
	defer restore()

	t.Run("switched off: HTTP bridge", func(t *testing.T) {
		e := e.With(t)
		e.codexSettings(t, admin, map[string]any{"native_websocket": false})
		e.waitCodexNative(t, admin, false)
		k := fmt.Sprintf("at-ws-codex-bridge-%s-%d", e.RunID, nextSeq())
		tn := e.codexWSBridgeTenant(admin, "codex-ws-bridge", k)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		mark := m.Mark(t)
		conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
		defer conn.CloseNow()
		one, two := "bridge-one-"+e.RunID, "bridge-two-"+e.RunID
		first := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": one})
		done := first[len(first)-1]
		if done.Get("type").String() != "response.completed" {
			t.Fatalf("first bridged turn: %v", first)
		}
		second := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model,
			"previous_response_id": done.Get("response.id").String(), "input": two})
		if last := second[len(second)-1]; last.Get("type").String() != "response.completed" || last.Get("response.usage.output_tokens").Int() != MockOutputTokens {
			t.Fatalf("incremental bridged turn: %v", second)
		}
		conn.Close(websocket.StatusNormalClosure, "")

		calls := mockCallsOf(t, m, mark, k)
		handshakes, wsTurns := wsCalls(calls)
		var posts []MockRequest
		for _, r := range calls {
			if r.Method == http.MethodPost && r.Path == "/backend-api/codex/responses" {
				posts = append(posts, r)
			}
		}
		if len(handshakes) != 0 || len(wsTurns) != 0 || len(posts) != 2 {
			t.Fatalf("upstream: %d handshakes, %d websocket turns, %d POSTs, want 0, 0, 2: %+v", len(handshakes), len(wsTurns), len(posts), calls)
		}
		if !strings.Contains(posts[0].Body, one) {
			t.Errorf("first POST lost the prompt: %s", posts[0].Body)
		}
		// The bridge spells the history out (store=false upstream).
		if !strings.Contains(posts[1].Body, one) || !strings.Contains(posts[1].Body, two) || gjson.Get(posts[1].Body, "previous_response_id").Exists() {
			t.Errorf("incremental POST without the session's history: %s", posts[1].Body)
		}
		Eventually(t, 30*time.Second, time.Second, "two billed bridged turns", func() bool {
			n := 0
			for _, u := range admin.ListAll(t, "/usage", "user_id", fmt.Sprint(tn.User.UserID)) {
				if u.Get("account_id").Int() == tn.Accounts[0].ID && u.Get("billing_status").String() == "billed" {
					n++
				}
			}
			return n == 2
		})
	})

	t.Run("switched off: explicit protocols without WS refused", func(t *testing.T) {
		e := e.With(t)
		e.codexSettings(t, admin, map[string]any{"native_websocket": false})
		e.waitCodexNative(t, admin, false)
		k := fmt.Sprintf("at-ws-codex-closed-%s-%d", e.RunID, nextSeq())
		spec := AccountSpec{PluginKey: "codex", Type: "codex_oauth", Credentials: codexCreds(k),
			Extra: map[string]any{"protocols": []string{"openai.responses"}}}
		tn := e.singleAccount(admin, "codex-ws-closed", spec, k, "gpt", "codex-ws-closed")
		if got := admin.OK(t, http.MethodGet, fmt.Sprintf("/accounts/%d", tn.Accounts[0].ID), nil).Get("protocols").Raw; got != `["openai.responses"]` {
			t.Fatalf("account protocols = %s, want the explicit list", got)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		mark := m.Mark(t)
		conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.BaseURL, "http")+"/v1/responses",
			&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + tn.APIKey}}})
		if err == nil {
			defer conn.CloseNow()
			ev := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": "closed " + e.Name("p")})
			if last := ev[len(ev)-1]; last.Get("type").String() != "error" {
				t.Fatalf("an account closed to the WebSocket served the turn: %v", ev)
			}
		} else if resp == nil || resp.StatusCode < 400 {
			t.Fatalf("websocket handshake: %v", err)
		}
		// The same account still serves HTTP Responses.
		if calls := mockCallsOf(t, m, mark, k); len(calls) != 0 {
			t.Fatalf("an account closed to the WebSocket reached the upstream: %+v", calls)
		}
		g := e.Gateway(t, e.BaseURL, "/v1/responses", "", map[string]any{"model": tn.Model, "input": "http " + e.Name("p")},
			map[string]string{"Authorization": "Bearer " + tn.APIKey})
		if g.Status != http.StatusOK {
			t.Fatalf("HTTP Responses on the explicit list: HTTP %d %s", g.Status, g.Body)
		}
	})

	for _, c := range []struct {
		name string
		rule map[string]any
		// limitTurn: the upstream ends the connection at the second turn
		// (websocket_connection_limit_reached), else while idle.
		limitTurn bool
	}{
		{name: "age limit", rule: map[string]any{"conn_limit_ms": 1500}},
		{name: "reconnect 401", rule: map[string]any{"conn_limit_turns": 1}, limitTurn: true},
	} {
		t.Run("switched off mid-session: "+c.name, func(t *testing.T) {
			e := e.With(t)
			e.codexSettings(t, admin, map[string]any{"native_websocket": true})
			e.waitCodexNative(t, admin, true)
			k := fmt.Sprintf("at-ws-codex-off-%s-%d", e.RunID, nextSeq())
			tn := e.codexWSTenant(admin, "codex-ws-off", k, false)
			codexWSRule(t, m, k, c.rule, nil)
			defer m.ClearRule(t, k)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			mark := m.Mark(t)
			conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
			defer conn.CloseNow()
			if ev := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": "native " + e.Name("p")}); ev[len(ev)-1].Get("type").String() != "response.completed" {
				t.Fatalf("native turn: %v", ev)
			}

			e.codexSettings(t, admin, map[string]any{"native_websocket": false})
			e.waitCodexNative(t, admin, false)
			if c.limitTurn {
				// A reconnect would now be refused with 401.
				codexWSRule(t, m, k, map[string]any{"handshake_status": 401}, nil)
				if ev := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": "limit " + e.Name("p")}); ev[len(ev)-1].Get("error.code").String() != "websocket_connection_limit_reached" {
					t.Fatalf("limit turn: %v", ev)
				}
			} else {
				time.Sleep(2500 * time.Millisecond) // past conn_limit_ms: the upstream closed
			}
			after := "after-switch-" + e.Name("p")
			wsSend(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": after})
			var seen []string
			for {
				_, data, err := conn.Read(ctx)
				if err != nil {
					if got := websocket.CloseStatus(err); got != websocket.StatusServiceRestart {
						t.Fatalf("session end %v (status %d) after %v, want 1012", err, got, seen)
					}
					break
				}
				typ := gjson.GetBytes(data, "type").String()
				seen = append(seen, typ)
				if typ == "response.completed" || typ == "response.created" {
					t.Fatalf("turn served after the switch: %v", seen)
				}
			}
			handshakes, turns := wsCalls(mockCallsOf(t, m, mark, k))
			if len(handshakes) != 1 {
				t.Fatalf("upstream handshakes = %d, want 1 (no reconnect)", len(handshakes))
			}
			for _, r := range turns {
				if strings.Contains(r.Body, after) {
					t.Fatalf("the turn after the switch reached the upstream: %s", r.Body)
				}
			}
			e.requireNotCooled(t, admin, tn.Accounts[0].ID)
		})
	}

	t.Run("connection cap fails over", func(t *testing.T) {
		e := e.With(t)
		e.codexSettings(t, admin, map[string]any{"native_websocket": true, "ws_max_connections": 2})
		e.waitCodexNative(t, admin, true)
		kA := fmt.Sprintf("at-ws-codex-capa-%s-%d", e.RunID, nextSeq())
		kB := fmt.Sprintf("at-ws-codex-capb-%s-%d", e.RunID, nextSeq())
		e.EnsurePlugin(admin, "codex", "")
		tn := e.newTenantShell(admin, e.Name("codex-ws-cap"), 1, "20")
		a := tn.addAccount(e, admin, AccountSpec{PluginKey: "codex", Type: "codex_oauth", Credentials: codexCreds(kA), Priority: 50, MaxConcurrency: 10}, kA)
		b := tn.addAccount(e, admin, AccountSpec{PluginKey: "codex", Type: "codex_oauth", Credentials: codexCreds(kB), Priority: 1, MaxConcurrency: 10}, kB)
		tn.Model = e.RunModelOf(admin, "gpt", "codex-ws-cap")
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		mark := m.Mark(t)
		var third string
		for i := 0; i < 3; i++ {
			conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
			defer conn.CloseNow()
			p := fmt.Sprintf("cap-%d-%s", i, e.Name("p"))
			if i == 2 {
				third = p
			}
			if ev := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": p}); ev[len(ev)-1].Get("type").String() != "response.completed" {
				t.Fatalf("session %d: %v", i, ev)
			}
		}
		hsA, turnsA := wsCalls(mockCallsOf(t, m, mark, kA))
		hsB, turnsB := wsCalls(mockCallsOf(t, m, mark, kB))
		if len(hsA) != 2 || len(turnsA) != 2 || len(hsB) != 1 || len(turnsB) != 1 || !strings.Contains(turnsB[0].Body, third) {
			t.Fatalf("upstream: account A %d handshakes %d turns, account B %d handshakes %d turns; want 2/2 and 1/1 (the third session)", len(hsA), len(turnsA), len(hsB), len(turnsB))
		}
		e.requireNotCooled(t, admin, a.ID)
		e.requireNotCooled(t, admin, b.ID)
		// The third turn's record: tried on A (refused locally), served by B.
		Eventually(t, 30*time.Second, time.Second, "the failed-over turn's attempt trail", func() bool {
			for _, u := range admin.ListAll(t, "/usage", "user_id", fmt.Sprint(tn.User.UserID)) {
				steps := u.Get("attempt_trail.steps").Array()
				if u.Get("account_id").Int() == b.ID && len(steps) >= 2 && steps[0].Get("account_id").Int() == a.ID {
					return true
				}
			}
			return false
		})
	})
}

// codexSettings merges change into the codex plugin's stored settings (nil:
// none) and returns a function storing the settings found before.
func (e *Env) codexSettings(t testing.TB, admin *Session, change map[string]any) (restore func()) {
	t.Helper()
	values := map[string]any{}
	if raw := admin.OK(t, http.MethodGet, "/plugins/codex/settings", nil).Get("values").Raw; raw != "" {
		if err := json.Unmarshal([]byte(raw), &values); err != nil {
			t.Fatalf("codex settings: %v", err)
		}
	}
	before := maps.Clone(values)
	if change != nil {
		maps.Copy(values, change)
		admin.OK(t, http.MethodPut, "/plugins/codex/settings", map[string]any{"values": values})
	}
	return func() {
		admin.OK(t, http.MethodPut, "/plugins/codex/settings", map[string]any{"values": before})
	}
}

// waitCodexNative waits until the codex plugin runs a native_websocket
// setting of native (settings reach the plugin process through the event
// bus): a probe session's turn on its own account (no conversion opened)
// goes out over an upstream WebSocket, or (off) opens none. Settings stored before reach the
// process before the switch does, so the wait covers them too.
func (e *Env) waitCodexNative(t testing.TB, admin *Session, native bool) {
	t.Helper()
	k := fmt.Sprintf("at-ws-codex-probe-%s-%d", e.RunID, nextSeq())
	tn := e.codexWSTenant(admin, "codex-ws-probe", k, false)
	m := e.Mock()
	Eventually(t, 30*time.Second, 500*time.Millisecond, fmt.Sprintf("codex native_websocket=%v applied", native), func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		mark := m.Mark(t)
		conn := gatewayWS(ctx, t, e.BaseURL, tn.APIKey)
		defer conn.CloseNow()
		ev := wsTurn(ctx, t, conn, map[string]any{"type": "response.create", "model": tn.Model, "input": "probe " + e.Name("p")})
		conn.Close(websocket.StatusNormalClosure, "")
		handshakes, _ := wsCalls(mockCallsOf(t, m, mark, k))
		if native {
			return len(handshakes) > 0 && ev[len(ev)-1].Get("type").String() == "response.completed"
		}
		return len(handshakes) == 0
	})
}

// codexWSBridgeTenant is codexWSTenant with a default account (protocols
// nil: every protocol its type declares, the Responses WebSocket included,
// nothing in extra_protocols). With native_websocket off the type cannot
// dial the WebSocket now, but it still declares it (the declaration is
// static), so the account takes WebSocket clients over the HTTP bridge
// without opening a conversion (CONTRACTS §157.5).
func (e *Env) codexWSBridgeTenant(admin *Session, name, k string) *Tenant {
	e.T.Helper()
	spec := AccountSpec{PluginKey: "codex", Type: "codex_oauth", Credentials: codexCreds(k)}
	return e.singleAccount(admin, name, spec, k, "gpt", name)
}

// requireNotCooled fails unless account id is active and not cooling down.
func (e *Env) requireNotCooled(t testing.TB, admin *Session, id int64) {
	t.Helper()
	a := admin.OK(t, http.MethodGet, fmt.Sprintf("/accounts/%d", id), nil)
	if a.Get("cooldown_until").String() != "" || a.Get("status").String() != "active" {
		t.Fatalf("account %d cooled down or disabled: %s", id, a.Raw)
	}
}
