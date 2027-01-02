package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
)

const preInitTurn = `{"type":"response.create","model":"gpt-6-sol","prompt_cache_key":"conv-a","has_turn_input":true,"first_user_sample":"one"}`

func convTurn(conversation, text, extra string) string {
	return fmt.Sprintf(`{"type":"response.create","model":"gpt-6-sol","prompt_cache_key":%q,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}]%s}`, conversation, text, extra)
}

// The handshake reserves the first turn. Once that turn is refused, a turn of
// another conversation is an ordinary new turn: it takes nothing from the
// handshake, exactly as when it follows a completed first turn.
func TestWSRefusedFirstTurnReleasesTheHandshakeTurn(t *testing.T) {
	type identity struct{ thread, session, cacheKey, turn, turnState string }
	run := func(t *testing.T, firstExtra, firstAnswer, next string) (hs http.Header, last identity) {
		env := bootHubTestEnv(t)
		_, ak := enableTierWS(t, env)
		c := dialTierWS(t, env, ak, preInitTurn)
		c.send(convTurn("conv-a", "one", firstExtra))
		c.until(firstAnswer)
		c.send(next)
		c.until("response.completed")
		frames, headers := env.upstream.recordedWSFrames()
		root := gjson.ParseBytes(frames[len(frames)-1])
		return headers[0], identity{
			thread:    root.Get("client_metadata.thread_id").Str,
			session:   root.Get("client_metadata.session_id").Str,
			cacheKey:  root.Get("prompt_cache_key").Str,
			turn:      root.Get("client_metadata.turn_id").Str,
			turnState: root.Get("client_metadata.x-codex-turn-state").Str,
		}
	}
	const bad = `,"service_tier":"ultrafast"`
	toolOutput := func(conversation string) string {
		return fmt.Sprintf(`{"type":"response.create","model":"gpt-6-sol","prompt_cache_key":%q,"input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`, conversation)
	}

	t.Run("another conversation", func(t *testing.T) {
		for first, answer := range map[string]string{bad: "error", "": "response.completed"} {
			hs, got := run(t, first, answer, convTurn("conv-b", "two", ""))
			if got.thread == "" || got.thread == hs.Get("Thread-Id") || got.turnState != "" ||
				got.turn == gjson.Get(hs.Get("X-Codex-Turn-Metadata"), "turn_id").Str {
				t.Fatalf("first turn answered with %s: conv-b runs as the handshake's turn: %+v, %v", answer, got, hs)
			}
			if got.session != got.cacheKey {
				t.Fatalf("first turn answered with %s: conv-b is split between two sessions: %+v", answer, got)
			}
		}
	})
	t.Run("tool output of another conversation", func(t *testing.T) {
		for first, answer := range map[string]string{bad: "error", "": "response.completed"} {
			hs, got := run(t, first, answer, toolOutput("conv-b"))
			if got.thread == "" || got.thread == hs.Get("Thread-Id") || got.turnState != "" ||
				got.turn == gjson.Get(hs.Get("X-Codex-Turn-Metadata"), "turn_id").Str {
				t.Fatalf("first turn answered with %s: conv-b continues the handshake's turn: %+v, %v", answer, got, hs)
			}
		}
	})
	t.Run("tool output of the same conversation", func(t *testing.T) {
		hs, got := run(t, "", "response.completed", toolOutput("conv-a"))
		if got.thread != hs.Get("Thread-Id") || got.turnState == "" ||
			got.turn != gjson.Get(hs.Get("X-Codex-Turn-Metadata"), "turn_id").Str {
			t.Fatalf("conv-a left the handshake's turn: %+v, %v", got, hs)
		}
	})
	t.Run("same conversation again", func(t *testing.T) {
		_, got := run(t, bad, "error", convTurn("conv-a", "one", ""))
		if got.thread == "" || got.turn == "" || got.session != got.cacheKey || got.turnState != "" {
			t.Fatalf("the resent turn is not an ordinary new turn: %+v", got)
		}
	})
}

// The handshake's model mapping belongs to the first real turn; a refused
// prewarm does not use it up.
func TestWSRefusedPrewarmKeepsTheModelMapping(t *testing.T) {
	for name, seed := range map[string]string{
		"direct":            "",
		"pre-init turn":     preInitTurn,
		"pre-init bad turn": strings.Replace(preInitTurn, `"has_turn_input"`, `"service_tier":5,"has_turn_input"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			env := bootHubTestEnv(t)
			_, ak := enableTierWS(t, env)
			c := dialTierWSModel(t, env, ak, seed, "gpt-6.2-sol")
			c.send(`{"type":"response.create","model":"gpt-6-sol","generate":false,"input":[],"service_tier":5}`)
			c.refused("invalid_type", tierTypeRefusal)
			c.send(convTurn("conv-a", "one", `,"service_tier":"ultrafast"`))
			c.until("response.completed")
			turns, _ := upstreamTiers(env)
			if got := strings.Join(turns, " "); got != "gpt-6.2-sol/ultrafast" {
				t.Fatalf("upstream turns = %q", got)
			}
		})
	}
}

// dialShortWait dials a hub whose first turn must come within firstFrame.
func dialShortWait(t *testing.T, env *hubTestEnv, ak string, firstFrame time.Duration) *tierWSClient {
	t.Helper()
	srv, err := httpapi.NewServer(context.Background(), httpapi.Config{
		Store: env.st, Valkey: env.vk, Enforcer: env.enf, Engine: env.eng,
		WSFirstFrameTimeout: firstFrame, AllowPrivateProxy: true, SkipSettingsSync: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); _ = srv.Shutdown(context.Background()) })
	short := *env
	short.httpSrv = ts
	return dialTierWS(t, &short, ak, "")
}

func (c *tierWSClient) closedWith(want websocket.StatusCode, within time.Duration) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.ctx, within)
	defer cancel()
	for {
		_, _, err := c.conn.Read(ctx)
		if err == nil {
			continue
		}
		var ce websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != want {
			c.t.Fatalf("connection ended with %v, want close code %d", err, want)
		}
		return
	}
}

// A connection without an upstream holds one of the account's slots, so the wait
// for a turn that can run is bounded whatever the client sends.
func TestWSWaitForTheFirstTurnIsBounded(t *testing.T) {
	const wait = 200 * time.Millisecond
	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env)
	keepSending := func(c *tierWSClient, frame string) {
		for {
			if c.conn.Write(c.ctx, websocket.MessageText, []byte(frame)) != nil {
				return
			}
			time.Sleep(wait / 4)
		}
	}
	refused := convTurn("conv-a", "one", `,"service_tier":"ultrafast"`)
	t.Run("silence", func(t *testing.T) {
		dialShortWait(t, env, ak, wait).closedWith(websocket.StatusTryAgainLater, 10*wait)
	})
	t.Run("cancel frames after a refusal", func(t *testing.T) {
		c := dialShortWait(t, env, ak, wait)
		c.send(refused)
		c.refused("unsupported_service_tier", ultrafastRefusal)
		go keepSending(c, `{"type":"response.cancel"}`)
		c.closedWith(websocket.StatusTryAgainLater, 10*wait)
	})
	t.Run("refused turns", func(t *testing.T) {
		c := dialShortWait(t, env, ak, wait)
		go keepSending(c, refused)
		c.closedWith(websocket.StatusTryAgainLater, 10*wait)
	})
	t.Run("a refused turn extends the wait", func(t *testing.T) {
		c := dialShortWait(t, env, ak, wait)
		for range 2 {
			time.Sleep(wait * 6 / 10)
			c.send(refused)
			c.refused("unsupported_service_tier", ultrafastRefusal)
		}
		c.send(convTurn("conv-a", "one", ""))
		c.until("response.completed")
	})
	t.Run("broken JSON is not a cancel", func(t *testing.T) {
		c := dialShortWait(t, env, ak, wait)
		c.send(refused)
		c.refused("unsupported_service_tier", ultrafastRefusal)
		c.send(`{"type":"response.cancel"`)
		if raw := c.until("error"); gjson.GetBytes(raw, "error.code").Str != "invalid_frame" {
			t.Fatalf("event = %s", raw)
		}
	})
}

// keyLastUsed reads when the account's key was last used.
func keyLastUsed(t *testing.T, env *hubTestEnv) string {
	t.Helper()
	cfg, err := gormpg.ParseConfig(env.dsn)
	if err != nil {
		t.Fatal(err)
	}
	db, sqlDB, err := gormpg.Open(cfg, gormpg.Options{Pool: gormpg.Settings{MaxConns: 1}, Gorm: &gorm.Config{}})
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	var at string
	if err := db.Raw(`SELECT COALESCE(MAX(last_used_at)::text, 'never') FROM "` + env.schema + `".api_keys WHERE account_id IS NOT NULL`).Scan(&at).Error; err != nil {
		t.Fatal(err)
	}
	return at
}

// Refused turns cost no database write each: the key's use is recorded once.
func TestWSRefusedTurnsRecordTheKeyOnce(t *testing.T) {
	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env)
	lastUsed := func() string {
		time.Sleep(100 * time.Millisecond) // recorded in the background
		return keyLastUsed(t, env)
	}
	before := lastUsed()
	c := dialTierWS(t, env, ak, "")
	refuse := func() string {
		c.send(convTurn("conv-a", "one", `,"service_tier":"ultrafast"`))
		c.refused("unsupported_service_tier", ultrafastRefusal)
		return lastUsed()
	}
	first := refuse()
	if first == before {
		t.Fatal("the use of the key was not recorded")
	}
	for range 2 {
		if got := refuse(); got != first {
			t.Fatalf("a further refused turn wrote the key: %s -> %s", first, got)
		}
	}
	_ = c.conn.Close(websocket.StatusNormalClosure, "")
	if got := lastUsed(); got != first {
		t.Fatalf("closing wrote the key: %s -> %s", first, got)
	}
}

func TestDuplicateServiceTierIsRefused(t *testing.T) {
	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env)
	for _, first := range []string{`"default"`, `null`, `"fast"`} {
		st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil,
			`{"model":"gpt-6-sol","service_tier":`+first+`,"input":"hi","service_tier":"ultrafast"}`)
		if st != http.StatusBadRequest {
			t.Fatalf("%s first: %d %s", first, st, raw)
		}
		assertTierError(t, raw, "duplicate_parameter", "Duplicate parameter 'service_tier' in the request body.")
	}
}
