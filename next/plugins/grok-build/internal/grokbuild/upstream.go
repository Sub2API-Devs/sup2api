package grokbuild

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/providers/openai"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	jsonType   = "application/json"
	streamType = "text/event-stream"
)

// BuildUpstream implements pluginsdk.UpstreamBuilder.
func (p *Plugin) BuildUpstream(_ context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	key, err := accountKey(in.GetAccount())
	if err != nil {
		return nil, err
	}
	base, err := p.hubAddress()
	if err != nil {
		return nil, err
	}
	stream := pluginsdk.RequestStream(in)
	r, err := upstreamRoute(in, stream)
	if err != nil {
		return nil, err
	}
	u := pluginsdk.NewUpstream(r.method, base+r.path)
	subhubclient.ApplyInboundPassHeaders(HubIdentity, u, in.GetInboundHeaders())
	u.DefaultHeader("accept", r.accept)
	if r.method != http.MethodGet {
		body, err := hubBody(in, r.model, stream)
		if err != nil {
			return nil, err
		}
		if ct := multipartType(in); ct != "" {
			u.Header("content-type", ct)
		} else {
			u.DefaultHeader("content-type", jsonType)
		}
		u.Body(body)
	}
	subhubclient.ApplyGatewayHeaders(HubIdentity, u, in.GetMeta(), r.model, p.saved().HubAPIKey, key, false)
	if r.model != "" {
		u.Model(r.model)
	}
	return u.Build()
}

// multipartType is the content type of an uploaded recording, "" for any other
// request. Its boundary is the client's: the hub cannot read the body by
// another content type.
func multipartType(in *pluginv1.ExecuteRequest) string {
	if in.GetMeta().GetProtocol() != ProtocolAudioSTT {
		return ""
	}
	for name, v := range in.GetInboundHeaders() {
		const form = "multipart/form-data"
		if v = strings.TrimSpace(v); strings.EqualFold(name, "content-type") && len(v) >= len(form) && strings.EqualFold(v[:len(form)], form) {
			return v
		}
	}
	return ""
}

// route is where a request goes on the hub, and the model it is for.
type route struct {
	method, path, accept, model string
}

// routePaths are the paths of the protocols whose path is fixed.
var routePaths = map[string]string{
	ProtocolResponses: "/v1/responses", ProtocolChat: "/v1/chat/completions",
	ProtocolVideosGenerations: "/v1/videos/generations", ProtocolVideosEdits: "/v1/videos/edits", ProtocolVideosExtensions: "/v1/videos/extensions",
	ProtocolAudioTTS: "/v1/tts", ProtocolAudioSTT: "/v1/stt",
}

// upstreamRoute is the route of in: by its protocol, and for openai.images by
// its upstream endpoint (generations or edits, CONTRACTS §156).
func upstreamRoute(in *pluginv1.ExecuteRequest, stream bool) (route, error) {
	proto := in.GetMeta().GetProtocol()
	r := route{method: http.MethodPost, path: routePaths[proto], accept: jsonType, model: strings.TrimSpace(in.GetMeta().GetModel())}
	if r.model == "" {
		r.model = strings.TrimSpace(pluginsdk.RequestModel(in))
	}
	switch proto {
	case ProtocolResponses, ProtocolChat:
		r.accept = streamAccept(stream)
	case ProtocolImages:
		r.path, r.accept = "/v1"+openai.ImagesPath(in.GetMeta().GetUpstreamEndpoint()), streamAccept(stream)
	case ProtocolVideosStatus:
		id := strings.TrimSpace(in.GetMeta().GetPathParams()["id"])
		if id == "" || id == "." || id == ".." {
			return route{}, status.Error(codes.InvalidArgument, "video id is required")
		}
		r.method, r.path = http.MethodGet, "/v1/videos/"+url.PathEscape(id)
	case ProtocolAudioTTS, ProtocolAudioSTT:
		r.model = audioModel(in.GetBody(), r.model)
		if proto == ProtocolAudioTTS {
			r.accept = "application/json, audio/*"
		}
	}
	if r.path == "" {
		return route{}, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", proto)
	}
	return r, nil
}

func streamAccept(stream bool) string {
	if stream {
		return streamType
	}
	return jsonType
}

// audioModel is the model of an audio request: the body's when the request
// names none or the default the plugin resolved (ResolveModel).
func audioModel(body []byte, model string) string {
	if m := bodyModel(body); m != "" && (model == "" || model == defaultVoiceModel) {
		return m
	}
	return model
}

func bodyModel(body []byte) string {
	if !gjson.ValidBytes(body) {
		return ""
	}
	return strings.TrimSpace(gjson.GetBytes(body, "model").Str)
}

// hubBody is the request body with the model it is for. A body that is not a
// JSON object stays as it is, and an audio body that names no model gets one
// only when it is not the default.
func hubBody(in *pluginv1.ExecuteRequest, model string, stream bool) ([]byte, error) {
	body, proto := in.GetBody(), in.GetMeta().GetProtocol()
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return body, nil
	}
	audio := proto == ProtocolAudioTTS || proto == ProtocolAudioSTT
	out, err := jsonedit.Edit(body, func(d *jsonedit.Doc) {
		current := d.Root().Get("model")
		implied := audio && model == defaultVoiceModel && !current.Exists()
		if model != "" && current.Str != model && !implied {
			quoted, _ := json.Marshal(model)
			d.Set("model", quoted)
		}
		if proto == ProtocolChat && stream {
			// The core bills a stream by the usage of its last chunk.
			d.Default("stream_options.include_usage", []byte("true"))
		}
	})
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid JSON request body / 请求体不是合法 JSON")
	}
	return out, nil
}

// ResolveModel implements pluginsdk.ModelResolver for the endpoints whose
// model is not in the JSON body (videos_status, audio_tts, audio_stt).
func (p *Plugin) ResolveModel(_ context.Context, in *pluginv1.ResolveModelRequest) (*pluginv1.ResolveModelResponse, error) {
	switch in.GetMeta().GetProtocol() {
	case ProtocolVideosStatus:
		return &pluginv1.ResolveModelResponse{Model: defaultVideoModel}, nil
	case ProtocolAudioTTS, ProtocolAudioSTT:
		return &pluginv1.ResolveModelResponse{Model: defaultVoiceModel}, nil
	}
	return &pluginv1.ResolveModelResponse{Model: DefaultTestModel}, nil
}

// hubCall is the address and the headers of a request on an account's key that
// no client is behind.
func (p *Plugin) hubCall(acc *pluginv1.Account, isProbe bool) (base string, headers map[string]string, err error) {
	key, err := accountKey(acc)
	if err != nil {
		return "", nil, err
	}
	if base, err = p.hubAddress(); err != nil {
		return "", nil, err
	}
	headers = map[string]string{"authorization": "Bearer " + key, "accept": jsonType}
	for name, sig := range subhubclient.GatewaySigHeaders(HubIdentity, p.saved().HubAPIKey, key, isProbe, 0, 0) {
		headers[strings.ToLower(name)] = sig
	}
	if isProbe {
		headers[strings.ToLower(HubIdentity.HeaderIsProbe())] = "1"
	}
	return base, headers, nil
}

// BuildModelsRequest implements pluginsdk.ModelLister (console "fetch models").
func (p *Plugin) BuildModelsRequest(_ context.Context, in *pluginv1.BuildModelsRequestRequest) (*pluginv1.BuildModelsRequestResponse, error) {
	base, headers, err := p.hubCall(in.GetAccount(), false)
	if err != nil {
		return nil, err
	}
	return &pluginv1.BuildModelsRequestResponse{Method: http.MethodGet, Url: base + "/v1/models", Headers: headers}, nil
}

// BuildTestRequest implements pluginsdk.Platform: a short prompt over
// /v1/responses, or over /v1/chat/completions for an account that serves only
// that.
func (p *Plugin) BuildTestRequest(_ context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	base, headers, err := p.hubCall(in.GetAccount(), true)
	if err != nil {
		return nil, err
	}
	model := strings.TrimSpace(in.GetModel())
	if model == "" {
		model = DefaultTestModel
	}
	proto, payload := ProtocolResponses, map[string]any{
		"model": model, "stream": true, "store": false,
		"input": []map[string]any{{"role": "user", "content": []map[string]string{{"type": "input_text", "text": "ping"}}}},
	}
	headers["accept"], headers["content-type"] = streamType, jsonType
	if asked := in.GetProtocols(); !slices.Contains(asked, ProtocolResponses) && slices.Contains(asked, ProtocolChat) {
		proto, payload = ProtocolChat, map[string]any{
			"model": model, "stream": false, "messages": []map[string]string{{"role": "user", "content": "ping"}},
		}
		headers["accept"] = jsonType
	}
	headers[strings.ToLower(HubIdentity.HeaderClientProtocol())] = proto
	headers[strings.ToLower(HubIdentity.HeaderUpstreamModel())] = model
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return &pluginv1.BuildTestRequestResponse{
		Method: http.MethodPost, Url: base + routePaths[proto], Headers: headers,
		BodyJson: string(body), Model: model, UsageProtocol: proto,
	}, nil
}
