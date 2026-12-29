package codex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	hubResponsesPath         = "/v1/responses"
	hubImagesGenerationsPath = "/v1/images/generations"
	hubImagesEditsPath       = "/v1/images/edits"
)

// BuildUpstream constructs the HTTP or WebSocket request forwarded to codex-hub.
func (p *Plugin) BuildUpstream(_ context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	acc := in.GetAccount()
	creds, err := acctpkg.AccountCredentials(acc)
	if err != nil {
		return nil, err
	}
	st := p.Settings()
	hubBase, err := acctpkg.ResolveHubBaseURL(st)
	if err != nil {
		return nil, err
	}
	meta := in.GetMeta()
	bodyBytes, root, effModel, err := rewriteRequestBodyModel(in.GetBody(), meta.GetModel(), meta.GetProtocol() == ProtocolResponsesWS)
	if err != nil {
		return nil, err
	}

	var u *pluginsdk.Upstream
	switch proto := meta.GetProtocol(); proto {
	case ProtocolResponses:
		u = pluginsdk.NewUpstream(http.MethodPost, hubBase+hubResponsesPath)
		subhubclient.ApplyInboundPassHeaders(persona.HubIdentity, u, in.GetInboundHeaders())
		u.DefaultHeader("content-type", "application/json")
		u.DefaultHeader("accept", "text/event-stream")
	case ProtocolResponsesWS:
		u = pluginsdk.NewUpstream(http.MethodGet, pluginsdk.WebSocketURL(hubBase+hubResponsesPath))
		subhubclient.ApplyInboundPassHeaders(persona.HubIdentity, u, in.GetInboundHeaders())
		if gjson.ParseBytes(in.GetBody()).IsObject() {
			u.DefaultHeader(HeaderHubWSInit, encodeWSInitHeader(bodyBytes, root, effModel))
		}
	case ProtocolImages:
		targetPath := hubImagesGenerationsPath
		if isImagesEditsEndpoint(meta) {
			targetPath = hubImagesEditsPath
		}
		u = pluginsdk.NewUpstream(http.MethodPost, hubBase+targetPath)
		subhubclient.ApplyInboundPassHeaders(persona.HubIdentity, u, in.GetInboundHeaders())
		u.DefaultHeader("content-type", "application/json")
		u.DefaultHeader("accept", imageAcceptHeader(root))
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", proto)
	}

	subhubclient.ApplyGatewayHeaders(persona.HubIdentity, u, meta, effModel, st.HubAPIKey, creds.AccountAPIKey, false)
	if effModel != "" {
		u.Model(effModel)
	}
	return u.Body(bodyBytes).Build()
}

// BuildTestRequest builds an ephemeral probe request to codex-hub /v1/responses or /v1/images/generations.
func (p *Plugin) BuildTestRequest(_ context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	acc := in.GetAccount()
	creds, err := acctpkg.AccountCredentials(acc)
	if err != nil {
		return nil, err
	}
	st := p.Settings()
	hubBase, err := acctpkg.ResolveHubBaseURL(st)
	if err != nil {
		return nil, err
	}
	rawModel := strings.TrimSpace(in.GetModel())
	protocols := in.GetProtocols()
	hasResponsesOrChat := slices.ContainsFunc(protocols, func(pr string) bool {
		return pr == ProtocolResponses || pr == ProtocolChat
	})
	hasImages := slices.Contains(protocols, ProtocolImages)
	isImageModel := strings.HasPrefix(strings.ToLower(rawModel), "gpt-image")
	if len(protocols) > 0 && !hasResponsesOrChat && !hasImages {
		return nil, status.Errorf(codes.FailedPrecondition, "no test request for protocols %v", protocols)
	}
	if (hasImages && (!hasResponsesOrChat || isImageModel)) || (len(protocols) == 0 && isImageModel) {
		return buildImageTestRequest(hubBase, st.HubAPIKey, creds.AccountAPIKey, cmp.Or(rawModel, DefaultImageModel)), nil
	}
	return buildResponsesTestRequest(hubBase, st.HubAPIKey, creds.AccountAPIKey, cmp.Or(rawModel, DefaultTestModel)), nil
}

// testHeaders are the headers of a probe: no client, user or API key is behind it.
func testHeaders(hubKey, accountKey, protocol, accept, model string) map[string]string {
	hdrs := map[string]string{
		"authorization":         "Bearer " + accountKey,
		"content-type":          "application/json",
		"accept":                accept,
		HeaderHubIsProbe:        "1",
		HeaderHubClientProtocol: protocol,
		HeaderHubUpstreamModel:  model,
	}
	for name, sig := range subhubclient.GatewaySigHeaders(persona.HubIdentity, hubKey, accountKey, true, 0, 0) {
		hdrs[strings.ToLower(name)] = sig
	}
	return hdrs
}

func buildResponsesTestRequest(hubBase, hubKey, accountKey, model string) *pluginv1.BuildTestRequestResponse {
	body, _ := json.Marshal(map[string]any{
		"model":  model,
		"input":  DefaultTestPrompt,
		"stream": true,
	})
	hdrs := testHeaders(hubKey, accountKey, ProtocolResponses, "text/event-stream", model)
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           hubBase + hubResponsesPath,
		Headers:       hdrs,
		BodyJson:      string(body),
		Model:         model,
		UsageProtocol: ProtocolResponses,
	}
}

func buildImageTestRequest(hubBase, hubKey, accountKey, model string) *pluginv1.BuildTestRequestResponse {
	body, _ := json.Marshal(map[string]any{
		"model":         model,
		"prompt":        "a simple geometric pixel dot",
		"n":             1,
		"size":          "1024x1024",
		"quality":       "low",
		"output_format": "png",
	})
	hdrs := testHeaders(hubKey, accountKey, ProtocolImages, "application/json", model)
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           hubBase + hubImagesGenerationsPath,
		Headers:       hdrs,
		BodyJson:      string(body),
		Model:         model,
		UsageProtocol: ProtocolImages,
	}
}

func rewriteRequestBodyModel(rawBody []byte, metaModel string, allowEmpty bool) ([]byte, gjson.Result, string, error) {
	trimmedMeta := strings.TrimSpace(metaModel)
	if allowEmpty && len(bytes.TrimSpace(rawBody)) == 0 {
		return rawBody, gjson.Result{}, trimmedMeta, nil
	}
	doc, err := jsonedit.Parse(rawBody)
	if err != nil || !doc.Root().IsObject() {
		return nil, gjson.Result{}, "", status.Error(codes.InvalidArgument, "request body must be a JSON object / 请求体必须是 JSON 对象")
	}
	root := doc.Root()
	bodyModel := strings.TrimSpace(root.Get("model").Str)
	effModel := cmp.Or(trimmedMeta, bodyModel)
	if effModel != "" && root.Get("model").Str != effModel {
		quoted, mErr := json.Marshal(effModel)
		if mErr != nil {
			return nil, gjson.Result{}, "", status.Errorf(codes.InvalidArgument, "encode model: %v", mErr)
		}
		doc.Set("model", quoted)
	}
	outBytes, err := doc.Bytes()
	if err != nil {
		return nil, gjson.Result{}, "", status.Errorf(codes.InvalidArgument, "edit request body: %v", err)
	}
	return outBytes, root, effModel, nil
}

func isImagesEditsEndpoint(meta *pluginv1.RequestMeta) bool {
	up := strings.ToLower(strings.TrimSpace(meta.GetUpstreamEndpoint()))
	if up == "images_edits" || strings.HasSuffix(up, "/edits") {
		return true
	}
	ep := strings.ToLower(strings.TrimSpace(meta.GetEndpoint()))
	return ep == "images_edits" || strings.HasSuffix(ep, "/edits")
}

func imageAcceptHeader(root gjson.Result) string {
	if root.IsObject() && root.Get("stream").Bool() {
		return "text/event-stream"
	}
	return "application/json"
}
