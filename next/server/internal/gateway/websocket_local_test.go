package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/sdk/observation"
)

// localRefusingProxies hands out clients whose handshakes for the API key
// refused fail as the transport bridge's local refusals do
// (core.ErrUpstreamTransportLocal): the helper's connection limits.
type localRefusingProxies struct {
	fakeProxies
	refused string // the API key refused, "*" for every one
	count   *atomic.Int64
}

func (p localRefusingProxies) HTTPClient(ctx context.Context, id *int64) (core.ProxyClient, error) {
	pc, err := p.fakeProxies.HTTPClient(ctx, id)
	if err != nil {
		return pc, err
	}
	next := pc.Client.Transport
	pc.Client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "); p.refused == "*" || key == p.refused {
			p.count.Add(1)
			return nil, fmt.Errorf("%w: %slimit of 4 websocket connections per account reached", core.ErrUpstreamTransportLocal, core.BridgeLocalCapacityPrefix)
		}
		return next.RoundTrip(req)
	})
	return pc, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// A handshake the transport bridge refuses for its own connection limits
// (503 + "local capacity: ...") moves to another account: the plugin is not
// asked, no account is cooled down or disabled, and the attempt is a local
// failure the account's health leaves out - with a failure policy too
// (CONTRACTS §157.2).
func TestWebSocketBridgeLocalCapacityFailsOverWithoutCooldown(t *testing.T) {
	for _, policy := range []bool{false, true} {
		t.Run(fmt.Sprintf("policy=%v", policy), func(t *testing.T) {
			e := newWSEnv(t)
			if policy {
				p := testFailurePolicy()
				p.RetryEnabled, p.MaxRetries, p.Egress = true, 2, "account_configured"
				p.RetryRules[0].Match = FailureMatch{Source: "transport"}
				p.RetryRules[0].Egress = "account_configured"
				e.setFailurePolicy(p)
			}
			refused := &atomic.Int64{}
			e.accounts.proxies = localRefusingProxies{refused: "oa-11", count: refused}
			capture := observationCapture{events: make(chan *pluginv1.RequestObservation, 64)}
			e.gw.d.Observations = capture
			c := e.mustDial()
			c.send(create(wsModel, "hello"))
			c.until("response.completed")
			r := e.record()
			if !r.Success || r.AccountID == nil || *r.AccountID != 12 || r.Attempts != 2 || refused.Load() != 1 {
				t.Fatalf("record: %+v (refused %d)", r, refused.Load())
			}
			e.accounts.mu.Lock()
			cooldowns, disabled := len(e.accounts.cooldowns)+len(e.accounts.cooldown), len(e.accounts.disabled)
			e.accounts.mu.Unlock()
			if cooldowns != 0 || disabled != 0 {
				t.Fatalf("the refused account was penalized: cooldowns %v disabled %v", e.accounts.cooldowns, e.accounts.disabled)
			}
			if policy && !strings.Contains(r.FailurePolicy, `"account_result":"unchanged"`) {
				t.Fatalf("failure policy ran an account rule: %s", r.FailurePolicy)
			}
			e.wsPlat.mu.Lock()
			classified := len(e.wsPlat.classify)
			e.wsPlat.mu.Unlock()
			if classified != 0 {
				t.Fatalf("the plugin classified a local refusal %d times", classified)
			}
			var finished bool
			for len(capture.events) > 0 {
				ev := <-capture.events
				if ev.GetAccountId() == 11 && ev.GetPhase() == observation.AttemptFinished {
					finished = true
					if !ev.GetLocalFailure() || ev.GetSuccess() {
						t.Fatalf("the refusal counts against the account's health: %+v", ev)
					}
				}
			}
			if !finished {
				t.Fatal("no attempt observation for the refused account")
			}
		})
	}
}

// After native WebSocket is switched off, a native session whose upstream
// connection ended (60-minute limit, 401) does not connect again - which
// would find no account and penalize none - but ends with Service Restart,
// so the client's next session is routed by the new judgement
// (CONTRACTS §157.5).
func TestWebSocketSwitchedOffSessionReconnectAsksToRestart(t *testing.T) {
	for _, end := range []string{"connection-limit", "unauthorized"} {
		t.Run(end, func(t *testing.T) {
			e := newWSEnv(t)
			gated := &gatedWSPlatform{wsPlatform: e.wsPlat}
			gated.can.Store(true)
			e.gen.accountTypes[len(e.gen.accountTypes)-1].Client = gated
			c := e.mustDial()
			c.send(create(wsModel, "first"))
			c.until("response.completed")
			e.record()
			c.send(create(wsModel, end))
			c.until("error")
			e.record()
			waitFor(t, func() bool { return e.wsUp.open.Load() == 0 })
			// What the ending turn itself did to the account (a 401 rule)
			// is not the reconnect's.
			e.accounts.mu.Lock()
			cooledBefore, disabledBefore := len(e.accounts.cooldowns), len(e.accounts.disabled)
			e.accounts.mu.Unlock()
			gated.can.Store(false)
			var err error
			if end == "connection-limit" {
				// The session's reader notices the end a moment after the
				// upstream does, and a turn sent in between fails on its
				// own. The switch is judged before the message is, so ask
				// with one that never starts a turn until it has noticed.
				waitFor(t, func() bool {
					c.sendRaw("{}")
					_, err = c.next()
					return err != nil
				})
			} else { // the session itself dropped the connection
				c.send(create(wsModel, "again"))
				_, err = c.next()
			}
			if code := websocket.CloseStatus(err); code != wsCloseRestart {
				t.Fatalf("close code %v (%v), want %v", code, err, wsCloseRestart)
			}
			e.accounts.mu.Lock()
			cooldowns, disabled := len(e.accounts.cooldowns)-cooledBefore, len(e.accounts.disabled)-disabledBefore
			e.accounts.mu.Unlock()
			if cooldowns != 0 || disabled != 0 {
				t.Fatalf("accounts penalized by the reconnect: cooldowns %v disabled %v", e.accounts.cooldowns, e.accounts.disabled)
			}
			e.wsUp.mu.Lock()
			dialed := len(e.wsUp.dialed)
			e.wsUp.mu.Unlock()
			if dialed != 1 {
				t.Fatalf("handshakes: %d", dialed)
			}
		})
	}
}

// A local refusal of the only account (the bridge's limits, or its switch
// turned off between the routing and the handshake, a race nativeRouteGone
// cannot close) fails the turn as "no available account" without cooling
// the account down (CONTRACTS §157.2, §157.5).
func TestWebSocketBridgeLocalRefusalOfTheOnlyAccount(t *testing.T) {
	e := newWSEnv(t)
	refused := &atomic.Int64{}
	e.accounts.proxies = localRefusingProxies{refused: "*", count: refused}
	c := e.mustDial()
	c.send(create(wsModel, "hello"))
	ev := c.until("error")
	if st := ev[len(ev)-1].Get("status").Int(); st != http.StatusServiceUnavailable {
		t.Fatalf("error event: %v", ev)
	}
	r := e.record()
	if r.Success || r.ErrorType == errTypeUpstream {
		t.Fatalf("record: %+v", r)
	}
	e.accounts.mu.Lock()
	defer e.accounts.mu.Unlock()
	if len(e.accounts.cooldowns)+len(e.accounts.cooldown) != 0 || len(e.accounts.disabled) != 0 {
		t.Fatalf("account penalized: cooldowns %v disabled %v", e.accounts.cooldowns, e.accounts.disabled)
	}
}
