package httpapi_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

const (
	ultrafastRefusal = "Model 'gpt-6-sol' does not support service_tier 'ultrafast'. Supported service tiers: priority (fast), flex."
	tierTypeRefusal  = "Invalid type for 'service_tier': expected a string."
)

func assertTierError(t *testing.T, raw []byte, code, message string) {
	t.Helper()
	e := gjson.GetBytes(raw, "error")
	if e.Get("type").Str != "invalid_request_error" || e.Get("param").Str != "service_tier" ||
		e.Get("code").Str != code || e.Get("message").Str != message {
		t.Fatalf("error body = %s, want code %q message %q", raw, code, message)
	}
}

// seedLastError makes the upstream fail once so that a later overwrite or reset
// of last_error is visible.
func seedLastError(t *testing.T, env *hubTestEnv, accID int64, ak string) *store.AccountView {
	t.Helper()
	bad := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	env.upstream.responsesOverride.Store(&bad)
	defer env.upstream.responsesOverride.Store(nil)
	if st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, `{"model":"gpt-6-sol","input":"seed"}`); st != http.StatusBadGateway {
		t.Fatalf("seed failure = %d %s", st, raw)
	}
	return waitForAccountLastError(t, env, accID, false)
}

func assertAccountUntouched(t *testing.T, env *hubTestEnv, before *store.AccountView) {
	t.Helper()
	time.Sleep(100 * time.Millisecond) // outcomes are recorded in the background
	after, err := env.st.GetAccountViewByID(context.Background(), before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LastError != before.LastError || after.Status != before.Status || after.TotalRequests != before.TotalRequests ||
		after.LastErrorAt == nil || !after.LastErrorAt.Equal(*before.LastErrorAt) {
		t.Fatalf("a refused tier changed the account: before %+v after %+v", before, after)
	}
}

func TestServiceTierHTTPRefusedBeforeUpstream(t *testing.T) {
	env := bootHubTestEnv(t)
	accID, ak := importTestAccount(t, env, loginTestAdmin(t, env), nil)
	before := seedLastError(t, env, accID, ak)
	seen, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	threads := threadStateKeys(env)

	for i := range 8 {
		for _, tc := range []struct{ tier, code, msg string }{
			{`"ultrafast"`, "unsupported_service_tier", ultrafastRefusal},
			{`["fast"]`, "invalid_type", tierTypeRefusal},
		} {
			body := fmt.Sprintf(`{"model":"gpt-6-sol","input":"refused %d","prompt_cache_key":"refused-%d","service_tier":%s}`, i, i, tc.tier)
			st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, body)
			if st != http.StatusBadRequest {
				t.Fatalf("status = %d %s", st, raw)
			}
			assertTierError(t, raw, tc.code, tc.msg)
		}
	}
	assertAccountUntouched(t, env, before)
	if last, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses"); string(last.Body) != string(seen.Body) {
		t.Fatalf("a refused request reached the upstream: %s", last.Body)
	}
	if got := threadStateKeys(env); got != threads {
		t.Fatalf("refused requests left session state: %s, want %s", got, threads)
	}

	// The inbound routing hint never selects a tier.
	st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, map[string]string{"x-codex-routing-hint": "model=gpt-6-sol;tier=ultrafast"},
		`{"model":"gpt-6-sol","input":"accepted","service_tier":"fast"}`)
	if st != http.StatusOK {
		t.Fatalf("accepted tier = %d %s", st, raw)
	}
	last, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if gjson.GetBytes(last.Body, "service_tier").Str != "priority" || last.Headers.Get("x-codex-routing-hint") != "model=gpt-6-sol;tier=priority" {
		t.Fatalf("upstream got %s / %v", last.Body, last.Headers)
	}
	if threadStateKeys(env) == threads {
		t.Fatal("the session state probe sees nothing of an accepted request")
	}
}

// threadStateKeys lists the per-conversation runtime state kept in Valkey.
func threadStateKeys(env *hubTestEnv) string {
	var out []string
	for _, k := range env.mr.DB(1).Keys() {
		if strings.Contains(k, "thr:") || strings.Contains(k, "pool") {
			out = append(out, k)
		}
	}
	return strings.Join(out, "\n")
}

type tierWSClient struct {
	t    *testing.T
	ctx  context.Context
	conn *websocket.Conn
}

// dialTierWS opens a hub WebSocket with one connection allowed per account; seed
// is the X-Codex-Hub-WS-Init payload, "" for a direct client.
func dialTierWS(t *testing.T, env *hubTestEnv, ak, seed string) *tierWSClient {
	t.Helper()
	return dialTierWSModel(t, env, ak, seed, "gpt-6-sol")
}

func dialTierWSModel(t *testing.T, env *hubTestEnv, ak, seed, model string) *tierWSClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	h := http.Header{"Authorization": []string{"Bearer " + ak}, "X-Codex-Hub-Upstream-Model": []string{model}}
	if seed != "" {
		h.Set("X-Codex-Hub-WS-Init", base64.RawURLEncoding.EncodeToString([]byte(seed)))
	}
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(env.httpSrv.URL, "http")+"/v1/responses", &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		t.Fatalf("dial: %v (%v)", err, resp)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return &tierWSClient{t: t, ctx: ctx, conn: conn}
}

func (c *tierWSClient) send(frame string) {
	c.t.Helper()
	if err := c.conn.Write(c.ctx, websocket.MessageText, []byte(frame)); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

func (c *tierWSClient) turn(model, tier, input string) {
	c.t.Helper()
	extra := ""
	if tier != "" {
		extra = `,"service_tier":` + tier
	}
	c.send(fmt.Sprintf(`{"type":"response.create","model":%q,"input":%s%s}`, model, input, extra))
}

func (c *tierWSClient) until(typ string) []byte {
	c.t.Helper()
	for {
		_, raw, err := c.conn.Read(c.ctx)
		if err != nil {
			c.t.Fatalf("waiting for %s: %v", typ, err)
		}
		switch got := gjson.GetBytes(raw, "type").Str; got {
		case typ:
			return raw
		case "error", "response.completed":
			c.t.Fatalf("got %s, want %s", raw, typ)
		}
	}
}

func (c *tierWSClient) refused(code, message string) {
	c.t.Helper()
	raw := c.until("error")
	if gjson.GetBytes(raw, "status").Int() != http.StatusBadRequest {
		c.t.Fatalf("error event without status 400: %s", raw)
	}
	assertTierError(c.t, raw, code, message)
}

func enableTierWS(t *testing.T, env *hubTestEnv) (int64, string) {
	t.Helper()
	admin := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, admin, nil)
	if st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", admin, nil, map[string]any{
		"native_websocket_enabled": true, "ws_max_connections": 1,
	}); st != http.StatusOK {
		t.Fatalf("settings: %d %s", st, raw)
	}
	return accID, ak
}

func upstreamTiers(env *hubTestEnv) (tiers []string, handshakes []string) {
	frames, headers := env.upstream.recordedWSFrames()
	for _, f := range frames {
		tiers = append(tiers, gjson.GetBytes(f, "model").Str+"/"+gjson.GetBytes(f, "service_tier").Str)
	}
	for _, h := range headers {
		handshakes = append(handshakes, h.Get("x-codex-routing-hint"))
	}
	return tiers, handshakes
}

func assertUpstreamTiers(t *testing.T, env *hubTestEnv, wantTurns, wantHandshakes string) {
	t.Helper()
	turns, handshakes := upstreamTiers(env)
	if got := strings.Join(turns, " "); got != wantTurns {
		t.Fatalf("upstream turns = %q, want %q", got, wantTurns)
	}
	if got := strings.Join(handshakes, " "); got != wantHandshakes {
		t.Fatalf("upstream handshakes = %q, want %q", got, wantHandshakes)
	}
}

func TestServiceTierWSFirstTurnRefusedKeepsConnection(t *testing.T) {
	for name, seed := range map[string]string{
		"direct":   "",
		"pre-init": `{"type":"response.create","model":"gpt-6-sol","service_tier":"ultrafast","has_turn_input":true,"first_user_sample":"hi"}`,
	} {
		t.Run(name, func(t *testing.T) {
			env := bootHubTestEnv(t)
			accID, ak := enableTierWS(t, env)
			before := seedLastError(t, env, accID, ak)
			c := dialTierWS(t, env, ak, seed)
			c.turn("gpt-6-sol", `"ultrafast"`, `"hi"`)
			c.refused("unsupported_service_tier", ultrafastRefusal)
			c.send(`{"type":"response.interrupt","response_id":"none"}`) // nothing to interrupt
			c.turn("gpt-6-sol", `5`, `"hi"`)
			c.refused("invalid_type", tierTypeRefusal)
			assertAccountUntouched(t, env, before)
			assertUpstreamTiers(t, env, "", "")

			// The same connection runs the next valid turn, under its own model.
			c.turn("gpt-6.3-astra", `"fast"`, `"hi"`)
			c.until("response.completed")
			assertUpstreamTiers(t, env, "gpt-6.3-astra/priority", "model=gpt-6.3-astra;tier=priority")
			waitForAccountLastError(t, env, accID, true)
		})
	}
}

func TestServiceTierWSRefusedConnectionsReleaseTheirSlot(t *testing.T) {
	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env) // one WebSocket per account
	seed := `{"model":"gpt-6-sol","service_tier":"ultrafast","has_turn_input":true,"first_user_sample":"hi"}`
	for _, s := range []string{"", seed, "", seed} {
		c := dialTierWS(t, env, ak, s)
		c.turn("gpt-6-sol", `"ultrafast"`, `"hi"`)
		c.refused("unsupported_service_tier", ultrafastRefusal)
		_ = c.conn.Close(websocket.StatusNormalClosure, "")
		time.Sleep(50 * time.Millisecond)
	}
	c := dialTierWS(t, env, ak, "")
	c.turn("gpt-6-sol", `"flex"`, `"hi"`)
	c.until("response.completed")
	assertUpstreamTiers(t, env, "gpt-6-sol/flex", "model=gpt-6-sol;tier=flex")
}

func TestServiceTierWSChangesBetweenTurns(t *testing.T) {
	const (
		user = `[{"type":"message","role":"user","content":[{"type":"input_text","text":"one"}]}]`
		tool = `[{"type":"function_call_output","call_id":"call_1","output":"ok"}]`
	)
	for name, seed := range map[string]string{
		"direct":   "",
		"pre-init": `{"type":"response.create","model":"gpt-6-sol","service_tier":"fast","has_turn_input":true,"first_user_sample":"one"}`,
	} {
		t.Run(name, func(t *testing.T) {
			env := bootHubTestEnv(t)
			_, ak := enableTierWS(t, env)
			c := dialTierWS(t, env, ak, seed)
			c.turn("gpt-6-sol", `"fast"`, user)
			c.until("response.completed")
			c.turn("gpt-6-sol", `"ultrafast"`, `"refused new turn"`)
			c.refused("unsupported_service_tier", ultrafastRefusal)
			// The refused turn did not end the first one: its tool output still
			// carries the handshake's turn state.
			c.turn("gpt-6-sol", "", tool)
			c.until("response.completed")
			c.turn("gpt-6-sol", `"default"`, `"two"`)
			c.until("response.completed")
			c.turn("gpt-6-sol", `"ultrafast"`, `"three"`)
			c.refused("unsupported_service_tier", ultrafastRefusal)
			c.turn("gpt-6-sol", `"flex"`, `"four"`)
			c.until("response.completed")

			assertUpstreamTiers(t, env, "gpt-6-sol/priority gpt-6-sol/ gpt-6-sol/ gpt-6-sol/flex", "model=gpt-6-sol;tier=priority")
			frames, _ := env.upstream.recordedWSFrames()
			for i, want := range []string{"ts-ws-upstream-01", "ts-ws-upstream-01", "", ""} {
				if got := gjson.GetBytes(frames[i], "client_metadata.x-codex-turn-state").Str; got != want {
					t.Fatalf("turn state of frame %d = %q, want %q", i+1, got, want)
				}
			}
		})
	}
}

// A seed cannot carry a non-string tier faithfully in every case; when only the
// real frame shows it, the turn is refused and the opened upstream stays usable
// for a turn of another model.
func TestServiceTierWSFirstFrameRefusedAfterUpstreamHandshake(t *testing.T) {
	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env)
	c := dialTierWS(t, env, ak, `{"model":"gpt-6-sol","has_turn_input":true,"first_user_sample":"hi"}`)
	c.turn("gpt-6-sol", `{"tier":"fast"}`, `"hi"`)
	c.refused("invalid_type", tierTypeRefusal)
	c.turn("gpt-6.3-astra", `"priority"`, `"hi"`)
	c.until("response.completed")
	assertUpstreamTiers(t, env, "gpt-6.3-astra/priority", "model=gpt-6-sol")
}

var ultrafastModels = []string{"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6-astra", "gpt-6.1-sol"}

func TestServiceTierUltrafastReachesUpstream(t *testing.T) {
	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env)
	for _, model := range ultrafastModels {
		if st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil,
			fmt.Sprintf(`{"model":%q,"input":"hi","service_tier":"ultrafast"}`, model)); st != http.StatusOK {
			t.Fatalf("%s = %d %s", model, st, raw)
		}
		last, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses")
		if gjson.GetBytes(last.Body, "service_tier").Str != "ultrafast" || last.Headers.Get("x-codex-routing-hint") != "model="+model+";tier=ultrafast" {
			t.Fatalf("upstream got %s / %v", last.Body, last.Headers)
		}
	}
	var turns, handshakes []string
	for _, model := range ultrafastModels {
		for _, seed := range []string{"", fmt.Sprintf(`{"model":%q,"service_tier":"ultrafast","has_turn_input":true,"first_user_sample":"hi"}`, model)} {
			c := dialTierWSModel(t, env, ak, seed, model)
			c.turn(model, `"ultrafast"`, `"hi"`)
			c.until("response.completed")
			c.turn(model, "", `"two"`)
			c.until("response.completed")
			c.turn("gpt-6.1-terra", `"ultrafast"`, `"three"`)
			c.refused("unsupported_service_tier", strings.Replace(ultrafastRefusal, "gpt-6-sol", "gpt-6.1-terra", 1))
			c.turn(model, `"ultrafast"`, `"four"`)
			c.until("response.completed")
			_ = c.conn.Close(websocket.StatusNormalClosure, "")
			time.Sleep(50 * time.Millisecond)
			turns = append(turns, model+"/ultrafast", model+"/", model+"/ultrafast")
			handshakes = append(handshakes, "model="+model+";tier=ultrafast")
		}
	}
	assertUpstreamTiers(t, env, strings.Join(turns, " "), strings.Join(handshakes, " "))
}

// A plan without ultrafast is the upstream's to refuse: its answer goes back as it
// is and takes no account out of service.
func TestServiceTierUpstreamPlanRefusalLeavesAccountAlone(t *testing.T) {
	const refusal = `{"error":{"type":"invalid_request_error","param":"service_tier","code":"unsupported_service_tier","message":"ultrafast is not available on this plan"}}`
	const request = `{"model":"gpt-6.2-astra","input":"hi","service_tier":"ultrafast"}`
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusForbidden} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			env := bootHubTestEnv(t)
			accID, ak := enableTierWS(t, env)
			// The refusal as an event of an open WebSocket.
			event := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				for {
					if _, _, err := conn.Read(r.Context()); err != nil {
						return
					}
					frame := fmt.Sprintf(`{"type":"error","status":%d,%s`, status, refusal[1:])
					if conn.Write(r.Context(), websocket.MessageText, []byte(frame)) != nil {
						return
					}
				}
			})
			env.upstream.wsOverride.Store(&event)
			c := dialTierWSModel(t, env, ak, "", "gpt-6.2-astra")
			for range 2 {
				c.turn("gpt-6.2-astra", `"ultrafast"`, `"hi"`)
				if raw := c.until("error"); gjson.GetBytes(raw, "status").Int() != int64(status) || gjson.GetBytes(raw, "error").Raw != gjson.Get(refusal, "error").Raw {
					t.Fatalf("event = %s", raw)
				}
			}
			view := waitForAccountRequests(t, env, accID, 1)
			if view.LastError != "" || view.LastErrorAt != nil || view.Status != store.StatusActive {
				t.Fatalf("the WebSocket refusal changed the account: %+v", view)
			}

			refuse := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(refusal))
			})
			env.upstream.responsesOverride.Store(&refuse)
			st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, request)
			if st != status || string(raw) != refusal {
				t.Fatalf("got %d %s", st, raw)
			}
			view = waitForAccountRequests(t, env, accID, 2)
			// Every HTTP 403 is noted in last_error, whatever its cause; it does not
			// degrade the account either.
			noted := status == http.StatusForbidden
			if (view.LastError != "") != noted || view.Status != store.StatusActive {
				t.Fatalf("the HTTP refusal changed the account: %+v", view)
			}
		})
	}
}

// OpenAI's Ultrafast guide sets service_tier in each response.create event: every
// frame is judged by its own body, never by the handshake or the frame before.
func TestServiceTierUltrafastIsPerResponseCreate(t *testing.T) {
	const (
		user    = `[{"type":"message","role":"user","content":[{"type":"input_text","text":"one"}]}]`
		tool    = `[{"type":"function_call_output","call_id":"call_1","output":"ok"}]`
		next    = `[{"type":"message","role":"user","content":[{"type":"input_text","text":"two"}]}]`
		ultra   = `,"service_tier":"ultrafast"`
		prewarm = `,"generate":false`
	)
	steps := []struct{ name, input, extra, want string }{
		{"prewarm", `[]`, prewarm + ultra, "ultrafast"},
		{"first turn", user, ultra, "ultrafast"},
		{"tool continuation", tool, ultra, "ultrafast"},
		{"new turn", next, ultra, "ultrafast"},
		{"turn without tier", next, "", ""},
		{"tool continuation without tier", tool, "", ""},
		{"prewarm without tier", `[]`, prewarm, ""},
		{"tier again", next, ultra, "ultrafast"},
		{"tool continuation again", tool, ultra, "ultrafast"},
		{"standard speed", next, `,"service_tier":"default"`, ""},
		{"prewarm again", `[]`, prewarm + ultra, "ultrafast"},
	}
	seeds := map[string]string{
		"direct":           "",
		"pre-init prewarm": `{"type":"response.create","model":%q,"service_tier":"ultrafast","generate":false,"has_turn_input":false}`,
		"pre-init turn":    `{"type":"response.create","model":%q,"service_tier":"ultrafast","has_turn_input":true,"first_user_sample":"one"}`,
	}
	for entry, seed := range seeds {
		t.Run(entry, func(t *testing.T) {
			env := bootHubTestEnv(t)
			_, ak := enableTierWS(t, env)
			for n, model := range ultrafastModels {
				encoded := seed
				if seed != "" {
					encoded = fmt.Sprintf(seed, model)
				}
				run := steps
				if entry == "pre-init turn" {
					run = steps[1:] // this handshake announces a turn, not a prewarm
				}
				c := dialTierWSModel(t, env, ak, encoded, model)
				for _, step := range run {
					c.send(fmt.Sprintf(`{"type":"response.create","model":%q,"input":%s%s}`, model, step.input, step.extra))
					c.until("response.completed")
				}
				_ = c.conn.Close(websocket.StatusNormalClosure, "")
				time.Sleep(50 * time.Millisecond)

				frames, headers := env.upstream.recordedWSFrames()
				if len(headers) != n+1 || headers[n].Get("x-codex-routing-hint") != "model="+model+";tier=ultrafast" {
					t.Fatalf("%s: handshakes %d, last %v", model, len(headers), headers[len(headers)-1])
				}
				frames = frames[len(frames)-len(run):]
				for i, step := range run {
					root := gjson.ParseBytes(frames[i])
					tier := root.Get("service_tier")
					if root.Get("type").Str != "response.create" || root.Get("model").Str != model || tier.Str != step.want || tier.Exists() != (step.want != "") {
						t.Fatalf("%s, %s: upstream frame %s", model, step.name, frames[i])
					}
					if root.Get("generate").Exists() != strings.Contains(step.extra, prewarm) {
						t.Fatalf("%s, %s: generate changed: %s", model, step.name, frames[i])
					}
				}
				if n == 0 {
					for i := range min(4, len(run)) {
						t.Logf("%s: %.420s", run[i].name, frames[i])
					}
				}
			}
			frames, _ := env.upstream.recordedWSFrames()
			if want := len(ultrafastModels) * len(steps); entry != "pre-init turn" && len(frames) != want {
				t.Fatalf("upstream frames = %d, want %d", len(frames), want)
			}
		})
	}
}

// The mapped upstream model decides, and a token refresh keeps the tier.
func TestServiceTierMappedModelAndTokenRefresh(t *testing.T) {
	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env)
	mapped := func(upstream string) (int, []byte) {
		st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, map[string]string{"X-Codex-Hub-Upstream-Model": upstream},
			`{"model":"gpt-6.2-sol","input":"hi","service_tier":"ultrafast"}`)
		return st, raw
	}
	st, raw := mapped("gpt-6-sol")
	if st != http.StatusBadRequest {
		t.Fatalf("mapped to gpt-6-sol: %d %s", st, raw)
	}
	assertTierError(t, raw, "unsupported_service_tier", ultrafastRefusal)

	rejectCurrentToken := func() int32 {
		if st, raw := mapped("gpt-6.1-sol"); st != http.StatusOK {
			t.Fatalf("mapped to gpt-6.1-sol: %d %s", st, raw)
		}
		last, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses")
		env.upstream.rejectTokenOnce.Store(strings.TrimPrefix(last.Headers.Get("Authorization"), "Bearer "))
		return env.upstream.refreshCalls.Load()
	}
	before := rejectCurrentToken()
	if st, raw := mapped("gpt-6.1-sol"); st != http.StatusOK || env.upstream.refreshCalls.Load() != before+1 {
		t.Fatalf("HTTP retry: %d %s, refreshes %d -> %d", st, raw, before, env.upstream.refreshCalls.Load())
	}
	last, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if gjson.GetBytes(last.Body, "service_tier").Str != "ultrafast" || last.Headers.Get("x-codex-routing-hint") != "model=gpt-6.1-sol;tier=ultrafast" {
		t.Fatalf("HTTP retry lost the tier: %s %v", last.Body, last.Headers)
	}

	before = rejectCurrentToken()
	c := dialTierWSModel(t, env, ak, "", "gpt-6.2-sol")
	c.turn("gpt-6.2-sol", `"ultrafast"`, `"hi"`)
	c.until("response.completed")
	if env.upstream.refreshCalls.Load() != before+1 {
		t.Fatal("the WebSocket handshake was not retried")
	}
	assertUpstreamTiers(t, env, "gpt-6.2-sol/ultrafast", "model=gpt-6.2-sol;tier=ultrafast")
}

func TestServiceTierUnaffectedRequestKinds(t *testing.T) {
	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env)

	// Images have no tier upstream; the field is ignored.
	if st, _, raw := env.doJSON(t, http.MethodPost, "/v1/images/generations", ak, nil,
		`{"model":"gpt-image-2","prompt":"dot","service_tier":"ultrafast"}`); st != http.StatusOK {
		t.Fatalf("image = %d %s", st, raw)
	}
	img, ok := env.upstream.lastRequestForPath("/backend-api/codex/images/generations")
	if !ok || gjson.GetBytes(img.Body, "service_tier").Exists() || img.Headers.Get("x-codex-routing-hint") != "" {
		t.Fatalf("image request carries a tier: %s %v", img.Body, img.Headers)
	}

	// Compaction and prewarm follow the same rules as any other request.
	compact := `{"model":%q,"input":[{"role":"user","content":"hi"},{"type":"compaction_trigger"}],"service_tier":"ultrafast"}`
	if st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, fmt.Sprintf(compact, "gpt-6.2-sol")); st != http.StatusOK {
		t.Fatalf("compaction = %d %s", st, raw)
	}
	last, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if gjson.GetBytes(last.Body, "service_tier").Str != "ultrafast" {
		t.Fatalf("compaction lost the tier: %s", last.Body)
	}
	if st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, fmt.Sprintf(compact, "gpt-6-sol")); st != http.StatusBadRequest {
		t.Fatalf("compaction on gpt-6-sol = %d %s", st, raw)
	}
	c := dialTierWS(t, env, ak, `{"model":"gpt-6-sol","service_tier":"ultrafast","generate":false,"has_turn_input":false}`)
	c.send(`{"type":"response.create","model":"gpt-6-sol","generate":false,"input":[],"service_tier":"ultrafast"}`)
	c.refused("unsupported_service_tier", ultrafastRefusal)
}
