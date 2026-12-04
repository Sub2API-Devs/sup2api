package bedrock

import (
	"context"
	"maps"
	"net/http"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/providers/anthropic"
)

// contentJSON is the content type of an InvokeModel request and of the
// answer asked for (a streamed answer is an event stream whatever Accept
// says).
const contentJSON = "application/json"

// sessionTokenHeader carries the session token of temporary credentials,
// covered by their signature.
const sessionTokenHeader = "X-Amz-Security-Token"

// BuildUpstream implements pluginsdk.UpstreamBuilder: a Claude request for
// InvokeModel, or InvokeModelWithResponseStream when it streams, with the
// final InvokeModel body (invokeBody); a request for another model for
// Converse or ConverseStream (converseBody). Authorized by the account.
func (p *Plugin) BuildUpstream(ctx context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	if protocol := in.GetMeta().GetProtocol(); protocol != ProtocolMessages {
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", protocol)
	}
	a, id, err := target(in)
	if err != nil {
		return nil, err
	}
	// Whether the answer streams is the client's choice, meta.stream, not
	// the body's flag (pluginsdk.RequestStream): no Bedrock account type is
	// stream-only, so the core never forces the flag, and an operator's
	// param_override adding "stream":true to a non-stream request must not
	// switch it to invoke-with-response-stream and answer SSE the client did
	// not ask for. The openai-style plugins read RequestStream on purpose,
	// for their stream-only types; the two are not to be unified.
	return p.request(conversion(ctx, in), a, id, in.GetMeta().GetStream(), in.GetBody(), in.GetInboundHeaders()[betaHeader])
}

// target is the account of an attempt and the Bedrock id of the model it
// asks for.
func target(in *pluginv1.ExecuteRequest) (account, string, error) {
	a, err := readAccount(in.GetAccount())
	if err != nil {
		return a, "", err
	}
	id, err := a.modelID(pluginsdk.RequestModel(in))
	return a, id, err
}

// request is the account's request for model id of a Messages body, given
// the client's anthropic-beta header: through Converse for a model that is
// not Claude (usesConverse), through InvokeModel otherwise.
func (p *Plugin) request(ctx *irconv.Context, a account, id string, stream bool, body []byte, betas string) (*pluginv1.UpstreamRequest, error) {
	if usesConverse(id) {
		out, err := converseBody(ctx, body, id)
		if err != nil {
			return nil, err
		}
		return p.invoke(a, id, conversePath(id, stream), out)
	}
	out, err := invokeBody(body, betas, id)
	if err != nil {
		return nil, err
	}
	return p.invoke(a, id, invokePath(id, stream), out)
}

// invoke is the runtime request of the account for model id: the action at
// path with the final body. Content-Type and Accept are defaults the operator may change;
// the authorization is authoritative, and with a signature so is the
// Content-Type it covers. The URL is the one signed. A session token goes
// only with a signature that covers it: without one (an access key, an API
// key) X-Amz-Security-Token is removed, so that one the operator's header
// settings add does not reach AWS and fail the request.
func (p *Plugin) invoke(a account, id, path string, body []byte) (*pluginv1.UpstreamRequest, error) {
	req, err := http.NewRequest(http.MethodPost, p.apiBase(a.region)+path, nil)
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, "the request has no valid address")
	}
	req.Header.Set("Content-Type", contentJSON)
	auth, err := a.authorize(req, body, p.now())
	if err != nil {
		return nil, err
	}
	u := pluginsdk.NewUpstream(req.Method, req.URL.String()).
		DefaultHeader("content-type", contentJSON).
		DefaultHeader("accept", contentJSON).
		Headers(auth).
		Body(body).
		Model(id)
	if auth.Get(sessionTokenHeader) == "" {
		u.RemoveHeader(sessionTokenHeader)
	}
	built, err := u.Build()
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return built, nil
}

// BuildTestRequest implements pluginsdk.Platform: a non-streaming call of
// the Messages ping, signed like a gateway request - InvokeModel's for a
// Claude model, Converse's for any other (usesConverse;
// TestConverseTestRequest). The host does not send it for these account
// types: their answers are the plugin's (manifest answer "plugin"), so the
// account test of the declared protocol goes through ExecuteStream like a
// request (CONTRACTS §151.7), where the answer of either API is read. It
// stays what the type's test request is for a host that asks for one.
func (p *Plugin) BuildTestRequest(ctx context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	a, err := readAccount(in.GetAccount())
	if err != nil {
		return nil, err
	}
	model := strings.TrimSpace(in.GetModel())
	if model == "" {
		model = DefaultTestModel
	}
	id, err := a.modelID(model)
	if err != nil {
		return nil, err
	}
	up, err := p.request(&irconv.Context{Context: ctx, Protocol: ProtocolMessages}, a, id, false, []byte(anthropic.MessagesPingBody(id, 1)), "")
	if err != nil {
		return nil, err
	}
	// The test request has no lower layers: an authoritative header that
	// removes one (an empty value) is simply not sent.
	headers := maps.Clone(up.GetDefaultHeaders())
	maps.Copy(headers, up.GetHeaders())
	maps.DeleteFunc(headers, func(_, v string) bool { return v == "" })
	return &pluginv1.BuildTestRequestResponse{
		Method: up.GetMethod(), Url: up.GetUrl(), Headers: headers, BodyJson: string(up.GetBody()),
		Model: id, UsageProtocol: ProtocolMessages,
	}, nil
}
