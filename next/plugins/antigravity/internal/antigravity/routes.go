package antigravity

import (
	"context"
	"errors"
	"net/http"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

func (p *Plugin) registerRoutes() {
	p.Handle(http.MethodPost, HubTestPath, p.acct.HandleHubTest)
	p.Handle(http.MethodGet, HubSettingsRoutePath, p.acct.HandleGetHubSettings)
	p.Handle(http.MethodPut, HubSettingsRoutePath, p.acct.HandlePutHubSettings)
	p.Handle(http.MethodPost, AccountRemotePath, p.acct.HandleAccountRemote)
	p.Handle(http.MethodPost, GoogleStartPath, p.acct.HandleGoogleStart)
	p.Handle(http.MethodPost, GoogleExchangePath, p.acct.HandleGoogleExchange)
	p.Handle(http.MethodPost, TokenImportPath, p.acct.HandleTokenImport)
	p.Handle(http.MethodPost, KeyVerifyPath, p.acct.HandleKeyVerify)
	p.Handle(http.MethodPost, SubscriptionSummaryPath, p.acct.HandleSubscriptionSummary)
	p.Handle(http.MethodPost, IssueSummaryPath, p.acct.HandleIssueSummary)
	p.Handle(http.MethodPost, IssueProbePath, p.acct.HandleIssueProbe)
}

// OnEvents implements pluginsdk.EventHandler.
func (p *Plugin) OnEvents(ctx context.Context, in *pluginv1.OnEventsRequest) (*pluginv1.OnEventsResponse, error) {
	acked, err := p.acct.ProcessRawEvents(ctx, in.GetEvents())
	if err == nil {
		return &pluginv1.OnEventsResponse{AckedThroughId: acked}, nil
	}
	cleanMsg := subhubclient.RedactSecrets(err.Error(), p.Settings().HubAPIKey)
	if acked > 0 {
		if p.log != nil {
			p.log.Warn("antigravity: partial event batch synced before retryable error", "acked_through_id", acked, "error", cleanMsg)
		}
		return &pluginv1.OnEventsResponse{AckedThroughId: acked}, nil
	}
	return nil, errors.New(cleanMsg)
}

var (
	_ pluginsdk.Platform                 = (*Plugin)(nil)
	_ pluginsdk.UpstreamBuilder          = (*Plugin)(nil)
	_ pluginsdk.ModelAvailabilityChecker = (*Plugin)(nil)
	_ pluginsdk.ErrorClassifier          = (*Plugin)(nil)
	_ pluginsdk.QuotaReader              = (*Plugin)(nil)
	_ pluginsdk.HTTP                     = (*Plugin)(nil)
	_ pluginsdk.EventHandler             = (*Plugin)(nil)
	_ pluginsdk.Initializer              = (*Plugin)(nil)
	_ pluginsdk.Configurer               = (*Plugin)(nil)
	_ pluginsdk.SettingsValidator        = (*Plugin)(nil)
	_ pluginsdk.HealthChecker            = (*Plugin)(nil)
	_ pluginsdk.Shutdowner               = (*Plugin)(nil)
)
