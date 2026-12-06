package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// switchOffProxies refuse every native handshake as the transport bridge
// does once its WebSocket switch is off, turning gated off at the first:
// the switch flipped between the session's routing and its dial.
type switchOffProxies struct {
	fakeProxies
	gated *gatedWSPlatform
	count *atomic.Int64
}

func (p switchOffProxies) HTTPClient(ctx context.Context, id *int64) (core.ProxyClient, error) {
	pc, err := p.fakeProxies.HTTPClient(ctx, id)
	if err != nil {
		return pc, err
	}
	next := pc.Client.Transport
	pc.Client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasPrefix(req.Header.Get("Authorization"), "Bearer oa-") {
			p.count.Add(1)
			p.gated.can.Store(false)
			return nil, fmt.Errorf("%w: transport bridge does not serve websocket upgrades", core.ErrUpstreamTransportLocal)
		}
		return next.RoundTrip(req)
	})
	return pc, nil
}

// A session routed natively whose handshakes the bridge refuses locally
// because its switch went off in between is not stuck native: having
// opened no upstream connection, its next turn is routed again and goes
// to the HTTP bridge (CONTRACTS §157.5).
func TestWebSocketSwitchOffBeforeTheFirstDial(t *testing.T) {
	e := newWSEnv(t)
	gated := &gatedWSPlatform{wsPlatform: e.wsPlat}
	gated.can.Store(true)
	e.gen.accountTypes[len(e.gen.accountTypes)-1].Client = gated
	b := addBridge(t, e.env)
	e.accounts.mu.Lock()
	e.accounts.groups[testGroup] = []int64{11}
	e.accounts.mu.Unlock()
	b.addAccount(21, 50, upResponses)
	refused := &atomic.Int64{}
	e.accounts.proxies = switchOffProxies{gated: gated, count: refused}

	c := e.mustDial()
	c.send(create(wsModel, "first"))
	if ev := c.until("error"); ev[len(ev)-1].Get("status").Int() != http.StatusServiceUnavailable {
		t.Fatalf("first turn: %v", ev)
	}
	e.record()
	if refused.Load() == 0 {
		t.Fatal("the first turn was not routed natively")
	}
	c.send(turn("second", ""))
	if text, _ := c.completedTurn(); !strings.HasPrefix(text, "hi from ") {
		t.Fatalf("second turn: %q", text)
	}
	if r := e.record(); !r.Success || r.UpstreamProtocol == convert.ProtocolResponsesWS {
		t.Fatalf("second turn record: %+v", r)
	}
}
