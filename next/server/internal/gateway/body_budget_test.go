package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

func (e *env) setBodyBudget(mb int) {
	gw := defaultGatewaySettings()
	gw.MaxInflightBodyMB = mb
	e.setSettings(gw, defaultStickySettings())
}

func (e *env) requireNoBodyHeld() {
	e.t.Helper()
	waitFor(e.t, func() bool { return e.gw.bodies.used.Load() == 0 })
}

func TestInflightBodySetting(t *testing.T) {
	require.Zero(t, defaultGatewaySettings().maxInflightBodyBytes(), "no limit by default")
	for stored, want := range map[int]int{0: 0, -3: 0, 1: 1, 65536: 65536, 70000: 65536} {
		require.Equal(t, want, GatewaySettings{MaxInflightBodyMB: stored}.normalized().MaxInflightBodyMB, "stored %d", stored)
	}
	i := func(v int) *int { return &v }
	for _, ok := range []int{0, 1, 65536} {
		require.Empty(t, (&gatewaySettingsInput{MaxInflightBodyMB: i(ok)}).validate(context.Background()), "%d", ok)
	}
	for _, bad := range []int{-1, 65537} {
		fe := (&gatewaySettingsInput{MaxInflightBodyMB: i(bad)}).validate(core.WithLocale(context.Background(), "zh"))
		require.Equal(t, []core.FieldError{{Field: "max_inflight_body_mb", Code: "out_of_range", Message: "取值范围为 0 到 65536"}}, fe, "%d", bad)
	}
}

func TestInflightBodySettingSaved(t *testing.T) {
	e := newDBEnv(t)
	code, res := e.api("GET", "/settings/gateway", nil)
	require.Equal(t, 200, code, res.Raw)
	require.EqualValues(t, 0, res.Get("data.max_inflight_body_mb").Int())
	code, res = e.api("PUT", "/settings/gateway", map[string]any{"max_inflight_body_mb": 2048})
	require.Equal(t, 200, code, res.Raw)
	require.EqualValues(t, int64(2048)<<20, e.gw.settings.get(context.Background()).gateway.maxInflightBodyBytes())
	code, res = e.api("PUT", "/settings/gateway", map[string]any{"max_request_body_mb": 64})
	require.Equal(t, 200, code, res.Raw)
	require.EqualValues(t, 2048, res.Get("data.max_inflight_body_mb").Int(), "absent keeps the value")
	code, res = e.api("PUT", "/settings/gateway", map[string]any{"max_inflight_body_mb": 0})
	require.Equal(t, 200, code, res.Raw)
	require.EqualValues(t, 0, res.Get("data.max_inflight_body_mb").Int(), "0 turns it off again")
}

func TestInFlightBodyBudgetConcurrent(t *testing.T) {
	const limit, n = 1000, 7
	var b inFlightBodyBudget
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 500 {
				var h bodyHold
				for h.add(&b, n, limit) && h.bytes < 10*n {
				}
				if used := b.used.Load(); used > limit {
					t.Errorf("%d bytes held of %d", used, limit)
				}
				h.release()
				h.release()
			}
		})
	}
	wg.Wait()
	require.Zero(t, b.used.Load())
}

// The second request finds the budget taken while the first is served, and
// room again once it ended. Its declared length is refused unread, a chunked
// body as it is read.
func TestBodyBudgetRefusesHTTPWhileFull(t *testing.T) {
	e := newEnv(t)
	e.setBodyBudget(1)
	entered, leave := make(chan struct{}), make(chan struct{})
	var started atomic.Bool
	e.addHook(guardHook(5000, "open"), []string{"model"}, &fakeHook{fn: func(context.Context, *pluginv1.GatewayRequestHookRequest) (*pluginv1.GatewayRequestHookResponse, error) {
		if started.CompareAndSwap(false, true) {
			close(entered)
			<-leave
		}
		return allowResp(), nil
	}})
	big := body(testModel, false, "pad", strings.Repeat("x", 700<<10))
	raw, err := json.Marshal(big)
	require.NoError(t, err)
	done := make(chan result, 1)
	go func() { done <- e.messages(big) }()
	<-entered
	require.EqualValues(t, len(raw), e.gw.bodies.used.Load(), "what was read is held while the request runs")

	for _, chunked := range []bool{false, true} {
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/v1/messages", strings.NewReader(string(raw)))
		req.Header.Set("x-api-key", testKey)
		if chunked {
			req.ContentLength = -1
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		var answer struct {
			Error struct{ Message string }
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&answer))
		_ = resp.Body.Close()
		require.Equal(t, 503, resp.StatusCode, "chunked=%v", chunked)
		require.Equal(t, "1", resp.Header.Get("Retry-After"))
		require.Equal(t, "gateway in-flight request body budget exceeded", answer.Error.Message)
		rec := e.record()
		require.Equal(t, 503, rec.StatusCode)
		require.Equal(t, errTypeInternal, rec.ErrorType)
		waitFor(t, func() bool { return e.gw.bodies.used.Load() == int64(len(raw)) })
	}

	close(leave)
	require.Equal(t, 200, (<-done).status)
	e.record()
	e.requireNoBodyHeld()
	require.Equal(t, 200, e.messages(big).status)
	e.record()
	e.requireNoBodyHeld()
}

func TestBodyBudgetEdges(t *testing.T) {
	e := newEnv(t)
	twoMB := body(testModel, false, "pad", strings.Repeat("x", 2<<20))
	require.Equal(t, 200, e.messages(twoMB).status, "off by default")
	e.record()
	require.Zero(t, e.gw.bodies.used.Load())

	e.setBodyBudget(1)
	require.Equal(t, 503, e.messages(twoMB).status, "larger than the whole budget")
	e.record()
	e.requireNoBodyHeld()

	gw := defaultGatewaySettings()
	gw.MaxRequestBodyMB, gw.MaxInflightBodyMB = 1, 1
	e.setSettings(gw, defaultStickySettings())
	require.NotEqual(t, 200, e.messages(map[string]any{"pad": "no model"}).status)
	e.record()
	e.requireNoBodyHeld()

	gw.MaxInflightBodyMB = 8
	e.setSettings(gw, defaultStickySettings())
	require.Equal(t, 413, e.messages(twoMB).status, "the request body limit still answers 413")
	e.record()
	e.requireNoBodyHeld()
}

// A turn holds its message until it ends. One without room is answered with
// an error event, and the connection goes on.
func TestBodyBudgetOnWebSocketTurns(t *testing.T) {
	e := newWSEnv(t)
	e.setBodyBudget(1)
	c := e.mustDial()
	c.send(create(wsModel, strings.Repeat("x", 1<<20)))
	ev := c.until("error")[0]
	require.EqualValues(t, 503, ev.Get("status").Int(), ev.Raw)
	require.Equal(t, "gateway in-flight request body budget exceeded", ev.Get("error.message").String())
	require.Equal(t, 503, e.record().StatusCode)
	e.requireNoBodyHeld()

	for range 2 {
		c.send(create(wsModel, strings.Repeat("x", 700<<10)))
		c.until("response.completed")
		require.True(t, e.record().Success)
		e.requireNoBodyHeld()
	}

	c.send(map[string]any{"type": "response.create", "input": "no model"})
	c.until("error")
	e.record()
	e.requireNoBodyHeld()
}

func TestBodyBudgetOnBridgedTurns(t *testing.T) {
	b := newBridgeEnv(t)
	gw := noQueueSettings()
	gw.MaxInflightBodyMB = 1
	b.setSettings(gw, StickySettings{Enabled: false, DefaultTTLSeconds: 3600})
	b.addAccount(21, 50, upChat)
	c := b.dial()
	for range 3 {
		c.send(turn(strings.Repeat("x", 700<<10), ""))
		c.completedTurn()
		require.True(t, b.record().Success)
	}
	b.requireNoBodyHeld()
}

// Hooks get the same field values as before, read once per body version.
func TestHookFieldsAreCachedPerBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	gc, _ := gin.CreateTestContext(httptest.NewRecorder())
	c := &call{c: gc, body: []byte(`{"model":"m","messages":[{"content":"a"}],"n":null}`)}
	hb := core.HookBinding{GrantedFields: []string{"messages", "n", "absent", "messages.#.content"}}
	want := map[string]string{"messages": `[{"content":"a"}]`, "n": "null", "messages.#.content": `["a"]`}
	require.Equal(t, want, c.hookFields(hb))
	c.body = []byte(`{}`) // not setBody: the second read must not look at the body
	require.Equal(t, want, c.hookFields(hb))
	c.setBody([]byte(`{"messages":[],"absent":1}`))
	require.Equal(t, map[string]string{"messages": "[]", "absent": "1", "messages.#.content": "[]"}, c.hookFields(hb))
}
