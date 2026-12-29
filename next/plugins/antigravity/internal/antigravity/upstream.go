package antigravity

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	providers "github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/providers/gemini"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const countTokensTestBody = `{"contents":[{"role":"user","parts":[{"text":"ping"}]}]}`

// BuildUpstream constructs the HTTP request forwarded to antigravity-hub via Host.RelayUpstream.
func (p *Plugin) BuildUpstream(_ context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	creds, err := acctpkg.AccountCredentials(in.GetAccount())
	if err != nil {
		return nil, err
	}
	st := p.Settings()
	hubBase, err := acctpkg.ResolveHubBaseURL(st)
	if err != nil {
		return nil, err
	}
	meta := in.GetMeta()
	proto := meta.GetProtocol()
	if proto != ProtocolGenerate && proto != ProtocolCountTokens {
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", proto)
	}
	effModel := normalizeGeminiModel(meta.GetModel())
	if effModel == "" {
		return nil, status.Error(codes.InvalidArgument, "model is required (path /v1beta/models/{model}:...) / 请求缺少模型名称")
	}
	upstreamEp := strings.TrimSpace(meta.GetUpstreamEndpoint())
	isStream := isStreamEndpoint(proto, upstreamEp, in)
	targetURL := buildGeminiTargetURL(hubBase, proto, upstreamEp, effModel, isStream)

	u := pluginsdk.NewUpstream(http.MethodPost, targetURL)
	subhubclient.ApplyInboundPassHeaders(hubcfg.HubIdentity, u, in.GetInboundHeaders())
	u.DefaultHeader("content-type", "application/json")
	if isStream {
		u.DefaultHeader("accept", "text/event-stream")
	} else {
		u.DefaultHeader("accept", "application/json")
	}
	subhubclient.ApplyGatewayHeaders(hubcfg.HubIdentity, u, meta, effModel, st.HubAPIKey, creds.AccountAPIKey, false)
	u.Model(effModel)
	return u.Body(in.GetBody()).Build()
}

// BuildTestRequest constructs an ephemeral account probe request to antigravity-hub.
func (p *Plugin) BuildTestRequest(_ context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	creds, err := acctpkg.AccountCredentials(in.GetAccount())
	if err != nil {
		return nil, err
	}
	st := p.Settings()
	hubBase, err := acctpkg.ResolveHubBaseURL(st)
	if err != nil {
		return nil, err
	}
	chosenProto, err := chooseTestProtocol(in.GetProtocols())
	if err != nil {
		return nil, err
	}
	testEp := strings.TrimSpace(pluginsdk.TestEndpoint(in, chosenProto))
	effModel := cmp.Or(normalizeGeminiModel(in.GetModel()), DefaultTestModel)
	isStream := chosenProto == ProtocolGenerate && (testEp == "stream_generate_content" || testEp == "stream_generate_content_v1")
	targetURL := buildGeminiTargetURL(hubBase, chosenProto, testEp, effModel, isStream)

	accept := "application/json"
	if isStream {
		accept = "text/event-stream"
	}
	bodyJSON := providers.GenerateContentPingBody(1)
	if chosenProto == ProtocolCountTokens {
		bodyJSON = countTokensTestBody
	}
	hdrs := map[string]string{
		"authorization":         "Bearer " + creds.AccountAPIKey,
		"content-type":          "application/json",
		"accept":                accept,
		HeaderHubIsProbe:        "1",
		HeaderHubClientProtocol: chosenProto,
		HeaderHubUpstreamModel:  effModel,
	}
	if testEp != "" {
		hdrs[HeaderHubEndpoint] = testEp
	}
	for name, sig := range subhubclient.GatewaySigHeaders(hubcfg.HubIdentity, st.HubAPIKey, creds.AccountAPIKey, true, 0, 0) {
		hdrs[strings.ToLower(name)] = sig
	}
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           targetURL,
		Headers:       hdrs,
		BodyJson:      bodyJSON,
		Model:         effModel,
		UsageProtocol: chosenProto,
	}, nil
}

func chooseTestProtocol(protocols []string) (string, error) {
	if len(protocols) == 0 || slices.Contains(protocols, ProtocolGenerate) {
		return ProtocolGenerate, nil
	}
	if slices.Contains(protocols, ProtocolCountTokens) {
		return ProtocolCountTokens, nil
	}
	return "", status.Errorf(codes.FailedPrecondition, "no test request for protocols %v", protocols)
}

func normalizeGeminiModel(raw string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "models/"))
}

func isStreamEndpoint(proto, upstreamEp string, in *pluginv1.ExecuteRequest) bool {
	if proto == ProtocolCountTokens {
		return false
	}
	switch upstreamEp {
	case "stream_generate_content", "stream_generate_content_v1":
		return true
	case "generate_content", "generate_content_v1", "count_tokens", "count_tokens_v1":
		return false
	case "":
		return pluginsdk.RequestStream(in)
	default:
		return pluginsdk.RequestStream(in)
	}
}

func buildGeminiTargetURL(hubBase, proto, upstreamEp, model string, stream bool) string {
	versionSeg := "/v1beta"
	switch upstreamEp {
	case "generate_content_v1", "stream_generate_content_v1", "count_tokens_v1":
		versionSeg = "/v1"
	}
	methodSuffix := ":generateContent"
	switch {
	case proto == ProtocolCountTokens || upstreamEp == "count_tokens" || upstreamEp == "count_tokens_v1":
		methodSuffix = ":countTokens"
	case upstreamEp == "stream_generate_content" || upstreamEp == "stream_generate_content_v1" || (upstreamEp == "" && stream):
		methodSuffix = ":streamGenerateContent?alt=sse"
	}
	return hubBase + versionSeg + "/models/" + url.PathEscape(model) + methodSuffix
}
