package codex

import (
	"context"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// ValidateCredentials implements pluginsdk.Platform.
func (p *Plugin) ValidateCredentials(ctx context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	return p.acct.ValidateAndPushCredentials(ctx, in), nil
}

// BuildQuotaRequest implements pluginsdk.QuotaReader.
func (p *Plugin) BuildQuotaRequest(ctx context.Context, in *pluginv1.BuildQuotaRequestRequest) (*pluginv1.BuildQuotaRequestResponse, error) {
	if err := p.acct.EnsureProxySynced(ctx, in.GetAccount().GetId()); err != nil {
		return nil, err
	}
	return acctpkg.BuildQuotaRequest(in, p.Settings())
}

// ParseQuotaResponse implements pluginsdk.QuotaReader, caching reset-credit counts,
// Credits balance snapshots, and verified plan metadata.
func (p *Plugin) ParseQuotaResponse(ctx context.Context, in *pluginv1.ParseQuotaResponseRequest) (*pluginv1.QuotaResult, error) {
	out, err := p.acct.ParseAndCacheQuotaResponse(ctx, in)
	if err != nil {
		return nil, err
	}
	return out.Result, nil
}

// TestProxy implements pluginsdk.ProxyTester.
func (p *Plugin) TestProxy(ctx context.Context, in *pluginv1.TestProxyRequest) (*pluginv1.TestProxyResponse, error) {
	return p.acct.TestProxy(ctx, in)
}

// CheckModelAvailability implements pluginsdk.ModelAvailabilityChecker.
func (p *Plugin) CheckModelAvailability(ctx context.Context, in *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
	return p.acct.CheckModelAvailability(ctx, in)
}

// ClassifyError implements pluginsdk.ErrorClassifier.
func (p *Plugin) ClassifyError(ctx context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	return p.acct.ClassifyError(ctx, in)
}
