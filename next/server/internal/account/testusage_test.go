package account

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The usage of a test answer is read by the rules of the endpoint the test
// went to, not by the first endpoint of its protocol (CONTRACTS §156); the
// account type's per-protocol override still wins; without an endpoint (a
// protocol the plugin named that was not offered) there is none.
func TestTestUsageFollowsTheEndpoint(t *testing.T) {
	edits := manifest.UsageRules{JSON: &manifest.UsageMap{Map: map[string]string{manifest.UsageInputTokens: "usage.output_tokens"}}}
	def := manifest.Platform{ID: "anthropic", Usage: anthropicUsage, Endpoints: []manifest.Endpoint{
		{ID: "first", Protocol: "anthropic.messages"},
		{ID: "second", Protocol: "anthropic.messages", Usage: &edits},
	}}
	target := func(id string, ap manifest.AccountPlatform) core.EndpointTarget {
		e, _ := def.Endpoint(id)
		return core.EndpointTarget{Platform: ap, Definition: &def, Endpoint: e}
	}
	body := []byte(testResponse)
	if u := testUsage(target("first", manifest.AccountPlatform{}), body); u == nil || u.InputTokens != 5 || u.OutputTokens != 7 {
		t.Fatalf("first: %+v", u)
	}
	if u := testUsage(target("second", manifest.AccountPlatform{}), body); u == nil || u.InputTokens != 7 || u.OutputTokens != 0 {
		t.Fatalf("second: %+v", u)
	}
	typed := manifest.AccountPlatform{Usage: map[string]manifest.UsageRules{"anthropic.messages": anthropicUsage}}
	if u := testUsage(target("second", typed), body); u == nil || u.InputTokens != 5 {
		t.Fatalf("type override: %+v", u)
	}
	if u := testUsage(core.EndpointTarget{}, body); u != nil {
		t.Fatalf("no endpoint: %+v", u)
	}
}
