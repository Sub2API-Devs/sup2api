package codex

import (
	"context"
	"errors"
	"net/http"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func (p *Plugin) registerRoutes() {
	p.Handle(http.MethodPost, HubTestPath, p.acct.HandleHubTest)
	p.Handle(http.MethodGet, HubSettingsRoutePath, p.acct.HandleGetHubSettings)
	p.Handle(http.MethodPut, HubSettingsRoutePath, p.acct.HandlePutHubSettings)
	p.Handle(http.MethodGet, DefaultAgentPath, p.acct.HandleDefaultAgent)
	p.Handle(http.MethodPost, AccountRemotePath, p.acct.HandleAccountRemote)
	p.Handle(http.MethodPost, "/auth/device/start", p.acct.HandleDeviceStart)
	p.Handle(http.MethodPost, "/auth/device/poll", p.acct.HandleDevicePoll)
	p.Handle(http.MethodPost, "/auth/codex/start", p.acct.HandleCodexStart)
	p.Handle(http.MethodPost, "/auth/codex/exchange", p.acct.HandleCodexExchange)
	p.Handle(http.MethodPost, KeyVerifyPath, p.acct.HandleKeyVerify)
	p.Handle(http.MethodPost, "/reset-credits/list", p.acct.HandleResetList)
	p.Handle(http.MethodPost, "/reset-credits/consume", p.acct.HandleResetConsume)
	p.Handle(http.MethodPost, "/reset-credits/summary", p.acct.HandleResetSummary)
	p.Handle(http.MethodPost, "/subscription/summary", p.acct.HandleSubscriptionSummary)
	p.Handle(http.MethodGet, AutomationDefaultsPath, p.acct.HandleAutomationDefaults)
	p.Handle(http.MethodPost, AutomationSummaryPath, p.acct.HandleAutomationSummary)
}

// OnEvents implements pluginsdk.EventHandler.
// When a prefix of events succeeds before a retryable error (acked > 0), OnEvents returns
// (resp, nil) so core's unary gRPC client preserves AckedThroughId, advances the cursor past
// the succeeded prefix, and immediately retries starting at the failing event (where acked == 0
// returns (nil, err) to trigger standard backoff).
func (p *Plugin) OnEvents(ctx context.Context, in *pluginv1.OnEventsRequest) (*pluginv1.OnEventsResponse, error) {
	acked, err := p.acct.ProcessRawEvents(ctx, in.GetEvents())
	if err == nil {
		return &pluginv1.OnEventsResponse{AckedThroughId: acked}, nil
	}
	cleanMsg := acctpkg.RedactSecrets(err.Error(), p.Settings().HubAPIKey)
	if acked > 0 {
		if p.log != nil {
			p.log.Warn("codex: partial event batch synced before retryable error", "acked_through_id", acked, "error", cleanMsg)
		}
		return &pluginv1.OnEventsResponse{AckedThroughId: acked}, nil
	}
	return nil, errors.New(cleanMsg)
}

var (
	_ pluginsdk.Platform                  = (*Plugin)(nil)
	_ pluginsdk.UpstreamBuilder           = (*Plugin)(nil)
	_ pluginsdk.UpstreamWebSocketReporter = (*Plugin)(nil)
	_ pluginsdk.ModelAvailabilityChecker  = (*Plugin)(nil)
	_ pluginsdk.ErrorClassifier           = (*Plugin)(nil)
	_ pluginsdk.QuotaReader               = (*Plugin)(nil)
	_ pluginsdk.HTTP                      = (*Plugin)(nil)
	_ pluginsdk.EventHandler              = (*Plugin)(nil)
	_ pluginsdk.Initializer               = (*Plugin)(nil)
	_ pluginsdk.Configurer                = (*Plugin)(nil)
	_ pluginsdk.SettingsValidator         = (*Plugin)(nil)
	_ pluginsdk.HealthChecker             = (*Plugin)(nil)
	_ pluginsdk.Shutdowner                = (*Plugin)(nil)
)
