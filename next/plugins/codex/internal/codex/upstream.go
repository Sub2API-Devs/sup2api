package codex

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/clientsim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// BuildUpstream implements pluginsdk.UpstreamBuilder via single-pass clientsim.SimulateUpstream.
func (p *Plugin) BuildUpstream(ctx context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	acc := in.GetAccount()
	p.acct.UpsertAccountSettingsJSON(acc.GetId(), acc.GetSettingsJson())
	creds, err := acctpkg.AccountCredentials(acc)
	if err != nil {
		return nil, err
	}
	var targetURL string
	ws := false
	switch proto := in.GetMeta().GetProtocol(); proto {
	case ProtocolResponses:
		targetURL = p.responsesURL()
	case ProtocolResponsesWS:
		ws = true
		targetURL = pluginsdk.WebSocketURL(p.responsesURL())
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", proto)
	}
	u, err := p.sim.SimulateUpstream(ctx, clientsim.UpstreamInput{
		Request:        in,
		Account:        in.GetAccount(),
		Credentials:    creds,
		AccountID:      in.GetAccount().GetId(),
		ApiKeyID:       in.GetMeta().GetApiKeyId(),
		ClientProtocol: in.GetMeta().GetClientProtocol(),
		InboundHeaders: in.GetInboundHeaders(),
		RawBody:        in.GetBody(),
		TargetURL:      targetURL,
		EmulateClient:  true,
		WebSocket:      ws,
	})
	if err != nil {
		return nil, err
	}
	return u.Build()
}

// BuildTestRequest implements pluginsdk.Platform via ephemeral clientsim.SimulateTest.
func (p *Plugin) BuildTestRequest(ctx context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	creds, err := acctpkg.AccountCredentials(in.GetAccount())
	if err != nil {
		return nil, err
	}
	return p.sim.SimulateTest(ctx, in.GetAccount(), creds, in.GetModel(), in.GetProtocols())
}
