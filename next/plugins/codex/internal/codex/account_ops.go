package codex

import (
	"context"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// ValidateCredentials implements pluginsdk.Platform.
func (p *Plugin) ValidateCredentials(_ context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	return acctpkg.ValidateCredentials(in), nil
}

// BuildRefreshRequest implements pluginsdk.CredentialRefresher.
func (p *Plugin) BuildRefreshRequest(_ context.Context, in *pluginv1.BuildRefreshRequestRequest) (*pluginv1.BuildRefreshRequestResponse, error) {
	return acctpkg.BuildRefreshRequest(in, p.ep.Auth, p.Settings())
}

// ParseRefreshResponse implements pluginsdk.CredentialRefresher and propagates
// refreshed or permanently rejected credentials into active client simulation state.
func (p *Plugin) ParseRefreshResponse(ctx context.Context, in *pluginv1.ParseRefreshResponseRequest) (*pluginv1.RefreshResult, error) {
	oldCreds, _ := acctpkg.ParseCredentials(in.GetAccount().GetCredentialsJson())
	out, err := acctpkg.ParseRefreshResponse(in, p.currentTime())
	if err != nil {
		return nil, err
	}
	p.sim.OnRefreshSynced(ctx, in.GetAccount(), oldCreds, out.Sync)
	if out.Result.GetErrorType() == pluginv1.RefreshResult_ERROR_TYPE_UNSPECIFIED {
		p.acct.StoreSubscription(ctx, in.GetAccount().GetId(), out.Subscription)
	}
	return out.Result, nil
}

// BuildQuotaRequest implements pluginsdk.QuotaReader and decorates auxiliary cookies/ObsCtx.
func (p *Plugin) BuildQuotaRequest(ctx context.Context, in *pluginv1.BuildQuotaRequestRequest) (*pluginv1.BuildQuotaRequestResponse, error) {
	return acctpkg.BuildQuotaRequest(ctx, in, p.ep.ChatGPT, p.Settings(), p.sim.AuxDecorator())
}

// ParseQuotaResponse implements pluginsdk.QuotaReader, caching any reset-credit count
// and propagating any observed plan_type into client simulation telemetry.
func (p *Plugin) ParseQuotaResponse(ctx context.Context, in *pluginv1.ParseQuotaResponseRequest) (*pluginv1.QuotaResult, error) {
	out, err := p.acct.ParseAndCacheQuotaResponse(ctx, in)
	if err != nil {
		return nil, err
	}
	if out.ObservedPlanType != "" {
		creds, _ := acctpkg.ParseCredentials(in.GetAccount().GetCredentialsJson())
		p.sim.OnQuotaPlanObserved(ctx, in.GetAccount(), creds, out.ObservedPlanType)
	}
	return out.Result, nil
}

// CheckModelAvailability implements pluginsdk.ModelAvailabilityChecker.
func (p *Plugin) CheckModelAvailability(ctx context.Context, in *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
	return p.acct.CheckModelAvailability(ctx, in)
}

// ClassifyError implements pluginsdk.ErrorClassifier.
func (p *Plugin) ClassifyError(ctx context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	return p.acct.ClassifyError(ctx, in, p.quota)
}
