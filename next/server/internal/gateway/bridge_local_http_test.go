package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// httpLocalRefusingProxies hands out clients whose requests with the
// upstream key refused fail as the transport bridge's local refusals do
// (core.ErrUpstreamTransportLocal) with the helper's error text.
type httpLocalRefusingProxies struct {
	fakeProxies
	refused, text string
	count         *atomic.Int64
}

func (p httpLocalRefusingProxies) HTTPClient(ctx context.Context, id *int64) (core.ProxyClient, error) {
	pc, err := p.fakeProxies.HTTPClient(ctx, id)
	if err != nil {
		return pc, err
	}
	next := pc.Client.Transport
	pc.Client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("x-api-key") == p.refused {
			p.count.Add(1)
			return nil, fmt.Errorf("%w: %s", core.ErrUpstreamTransportLocal, p.text)
		}
		return next.RoundTrip(req)
	})
	return pc, nil
}

// An HTTP request the transport bridge refuses for its own reasons - its
// shared state store ("local state: ...") or its connection limits ("local
// capacity: ...") - moves to another account: nothing reached the
// upstream, so the plugin does not classify it, no account is cooled down
// and, under a failure policy that disables on 503 and on transport failures,
// no account rule runs (CONTRACTS §157.2, §157.9).
func TestHTTPBridgeLocalRefusalFailsOverWithoutPenalty(t *testing.T) {
	for _, text := range []string{
		core.BridgeLocalStatePrefix + "codex shared state unavailable",
		core.BridgeLocalCapacityPrefix + "4 connections of account 1 open",
	} {
		for _, policy := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/policy=%v", strings.Fields(text)[1], policy), func(t *testing.T) {
				e := newEnv(t)
				if policy {
					p := testFailurePolicy()
					p.AccountEnabled = true
					p.AccountRules = []FailureRule{
						{ID: "disable", Name: "Disable", Enabled: true, Match: FailureMatch{Source: "upstream", StatusCodes: "503"}, Action: "disable"},
						{ID: "disable-transport", Name: "Disable on transport", Enabled: true, Match: FailureMatch{Source: "transport"}, Action: "disable"},
					}
					p.RetryRules[0].Match = FailureMatch{Source: "transport"}
					e.setFailurePolicy(p)
				}
				refused := &atomic.Int64{}
				e.accounts.proxies = httpLocalRefusingProxies{refused: "acc-1", text: text, count: refused}
				require.Equal(t, http.StatusOK, e.messages(body(testModel, false)).status)
				r := e.record()
				require.True(t, r.Success)
				require.NotNil(t, r.AccountID)
				require.Equal(t, int64(2), *r.AccountID)
				require.Equal(t, int64(1), refused.Load())
				e.accounts.mu.Lock()
				defer e.accounts.mu.Unlock()
				require.Empty(t, e.accounts.disabled, "a local refusal disabled the account")
				require.Empty(t, e.accounts.cooldowns, "a local refusal cooled the account down")
				require.Empty(t, e.accounts.cooldown, "a local refusal cooled the account down")
				if policy {
					require.Contains(t, r.FailurePolicy, `"account_result":"unchanged"`)
				}
			})
		}
	}
}
