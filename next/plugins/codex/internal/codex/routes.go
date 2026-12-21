package codex

import (
	"context"
	"net/http"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func (p *Plugin) registerRoutes() {
	p.Handle(http.MethodPost, "/auth/device/start", p.acct.HandleDeviceStart)
	p.Handle(http.MethodPost, "/auth/device/poll", p.acct.HandleDevicePoll)
	p.Handle(http.MethodPost, "/auth/codex/start", p.acct.HandleCodexStart)
	p.Handle(http.MethodPost, "/auth/codex/exchange", p.acct.HandleCodexExchange)
	p.Handle(http.MethodPost, "/reset-credits/list", p.acct.HandleResetList)
	p.Handle(http.MethodPost, "/reset-credits/consume", p.acct.HandleResetConsume)
	p.Handle(http.MethodPost, "/reset-credits/summary", p.acct.HandleResetSummary)
	p.Handle(http.MethodPost, "/subscription/summary", p.acct.HandleSubscriptionSummary)
	p.Handle(http.MethodGet, DefaultAgentPath, p.acct.HandleDefaultAgent)
}

// OnBroadcast implements pluginsdk.BroadcastHandler.
func (p *Plugin) OnBroadcast(ctx context.Context, in *pluginv1.OnBroadcastRequest) (*pluginv1.OnBroadcastResponse, error) {
	if err := p.sim.HandleBroadcast(ctx, in.GetTopic(), in.GetPayload()); err != nil {
		return nil, err
	}
	return &pluginv1.OnBroadcastResponse{}, nil
}

// OnEvents implements pluginsdk.EventHandler.
func (p *Plugin) OnEvents(ctx context.Context, in *pluginv1.OnEventsRequest) (*pluginv1.OnEventsResponse, error) {
	if err := p.sim.HandleEvents(ctx, in.GetEvents()); err != nil {
		return nil, err
	}
	return &pluginv1.OnEventsResponse{}, nil
}

var (
	_ pluginsdk.Platform                  = (*Plugin)(nil)
	_ pluginsdk.UpstreamBuilder           = (*Plugin)(nil)
	_ pluginsdk.QuotaReader               = (*Plugin)(nil)
	_ pluginsdk.CredentialRefresher       = (*Plugin)(nil)
	_ pluginsdk.HTTP                      = (*Plugin)(nil)
	_ pluginsdk.BroadcastHandler          = (*Plugin)(nil)
	_ pluginsdk.EventHandler              = (*Plugin)(nil)
	_ pluginsdk.Initializer               = (*Plugin)(nil)
	_ pluginsdk.Configurer                = (*Plugin)(nil)
	_ pluginsdk.SettingsValidator         = (*Plugin)(nil)
	_ pluginsdk.HealthChecker             = (*Plugin)(nil)
	_ pluginsdk.Shutdowner                = (*Plugin)(nil)
	_ pluginsdk.UpstreamTransportProvider = (*Plugin)(nil)
)
