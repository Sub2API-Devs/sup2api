package grokbuild

import (
	"context"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// legacyQuotaReason starts the reason releases before 0.4.0 gave an account
// that had used up its credits. New credentials lift it: grok-hub reports used
// up credits anew.
const legacyQuotaReason = "Grok usage limit reached"

// OnEvents implements pluginsdk.EventHandler: what the core owns of an
// account goes to grok-hub in the order it changed.
func (p *Plugin) OnEvents(ctx context.Context, in *pluginv1.OnEventsRequest) (*pluginv1.OnEventsResponse, error) {
	return p.hub.OnEvents(ctx, in.GetEvents())
}
