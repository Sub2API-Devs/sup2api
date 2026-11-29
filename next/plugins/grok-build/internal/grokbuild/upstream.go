package grokbuild

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func accountCredentials(acc *pluginv1.Account) (credentials, error) {
	typ := acc.GetType()
	if !knownType(typ) {
		return credentials{}, status.Errorf(codes.FailedPrecondition, "account %d: unsupported account type %q", acc.GetId(), typ)
	}
	c, err := parseCredentials(acc.GetCredentialsJson())
	if err != nil {
		return c, status.Errorf(codes.InvalidArgument, "account %d: parse credentials: %v", acc.GetId(), err)
	}
	if c.effectiveToken(typ) == "" {
		return c, status.Errorf(codes.FailedPrecondition, "account %d has no access_token or api_key / 账号缺少凭证，请重新授权", acc.GetId())
	}
	return c, nil
}

func (p *Plugin) resolveBaseURL(typ string, c credentials) string {
	if c.BaseURL != "" {
		return c.BaseURL
	}
	if s := p.settings.Load(); s != nil && s.BaseURL != "" {
		return s.BaseURL
	}
	if isOAuthType(typ) {
		return p.ep.CLIBase
	}
	return p.ep.APIBase
}

func (p *Plugin) resolveIdentity(c credentials) (ver, ident, ua string) {
	s := p.settings.Load()
	ver = c.ClientVersion
	if ver == "" && s != nil {
		ver = s.ClientVersion
	}
	if ver == "" {
		ver = OfficialCLIVersion
	}
	ident = c.ClientIdentifier
	if ident == "" && s != nil {
		ident = s.ClientIdentifier
	}
	if ident == "" {
		ident = OfficialClientIdent
	}
	ua = c.UserAgent
	if ua == "" && s != nil {
		ua = s.UserAgent
	}
	if ua == "" {
		ua = defaultUserAgent(ident, ver)
	}
	return ver, ident, ua
}

func isCLIProxyTarget(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(u.Hostname()), "cli-chat-proxy.grok.com")
}

func (p *Plugin) buildHeaders(typ string, c credentials, targetURL, accept, contentType string) map[string]string {
	ver, ident, ua := p.resolveIdentity(c)
	h := map[string]string{
		"authorization": "Bearer " + c.effectiveToken(typ),
		"user-agent":    ua,
	}
	if accept != "" {
		h["accept"] = accept
	}
	if contentType != "" {
		h["content-type"] = contentType
	}
	// Official xai-org/grok-build v1.0.45 identity headers.
	if isOAuthType(typ) || isCLIProxyTarget(targetURL) {
		h["x-xai-token-auth"] = OfficialTokenAuth
		h["x-grok-client-version"] = ver
		h["x-grok-client-identifier"] = ident
		h["x-grok-client-mode"] = OfficialClientMode
	}
	if c.UserID != "" {
		h["x-grok-user-id"] = c.UserID
	}
	return h
}

func joinBasePath(base, rel string) string {
	b := strings.TrimRight(base, "/")
	r := strings.TrimLeft(rel, "/")
	if strings.HasSuffix(b, "/v1") && strings.HasPrefix(r, "v1/") {
		r = strings.TrimPrefix(r, "v1/")
	}
	return b + "/" + r
}

// BuildUpstream implements pluginsdk.UpstreamBuilder.
func (p *Plugin) BuildUpstream(_ context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	acc := in.GetAccount()
	typ := acc.GetType()
	c, err := accountCredentials(acc)
	if err != nil {
		return nil, err
	}
	base := p.resolveBaseURL(typ, c)
	proto := in.GetMeta().GetProtocol()

	method := http.MethodPost
	relPath := ""
	accept := "application/json, text/event-stream"
	contentType := "application/json"

	switch proto {
	case ProtocolResponses:
		relPath = "/responses"
	case ProtocolChat:
		relPath = "/chat/completions"
	case ProtocolImages:
		relPath = "/images/generations"
		accept = "application/json"
	case ProtocolImagesEdit:
		relPath = "/images/edits"
		accept = "application/json"
		if ct := strings.TrimSpace(in.GetInboundHeaders()["content-type"]); ct != "" {
			contentType = ct
		}
	case ProtocolVideosGenerations:
		relPath = "/videos/generations"
		accept = "application/json"
	case ProtocolVideosEdits:
		relPath = "/videos/edits"
		accept = "application/json"
	case ProtocolVideosExtensions:
		relPath = "/videos/extensions"
		accept = "application/json"
	case ProtocolVideosStatus:
		method = http.MethodGet
		id := strings.TrimSpace(in.GetMeta().GetPathParams()["id"])
		if id == "" {
			return nil, status.Error(codes.InvalidArgument, "video id is required")
		}
		relPath = "/videos/" + url.PathEscape(id)
		accept = "application/json"
		contentType = ""
	case ProtocolAudioTTS:
		relPath = "/tts"
		accept = "application/json, audio/*"
	case ProtocolAudioSTT:
		relPath = "/stt"
		accept = "application/json"
		if ct := strings.TrimSpace(in.GetInboundHeaders()["content-type"]); ct != "" {
			contentType = ct
		}
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", proto)
	}

	targetURL := joinBasePath(base, relPath)
	headers := p.buildHeaders(typ, c, targetURL, accept, contentType)
	if (proto == ProtocolResponses || proto == ProtocolChat) && (isOAuthType(typ) || isCLIProxyTarget(targetURL)) {
		headers["x-grok-conv-id"] = deriveConvID(acc.GetId(), in.GetMeta().GetApiKeyId(), in.GetBody())
	}

	u := pluginsdk.NewUpstream(method, targetURL).HeaderMap(headers)
	if method != http.MethodGet {
		u = u.Body(in.GetBody())
	}
	if model := pluginsdk.RequestModel(in); model != "" {
		u = u.Model(model)
	}
	return u.Build()
}

// deriveConvID deterministically produces a UUID-shaped `x-grok-conv-id` for
// multi-turn prompt-cache affinity on xAI's cli-chat-proxy, keyed by explicit
// conversation / prompt-cache hints when present or (accountID, apiKeyID).
func deriveConvID(accountID, apiKeyID int64, body []byte) string {
	seed := "acct:" + strconv.FormatInt(accountID, 10) + ":key:" + strconv.FormatInt(apiKeyID, 10)
	if len(body) > 0 && gjson.ValidBytes(body) {
		for _, field := range []string{"prompt_cache_key", "previous_response_id", "conversation_id"} {
			if v := strings.TrimSpace(gjson.GetBytes(body, field).String()); v != "" {
				seed = "acct:" + strconv.FormatInt(accountID, 10) + ":" + field + ":" + v
				break
			}
		}
	}
	sum := sha256.Sum256([]byte("sub2api-grok-conv:" + seed))
	sum[6] = (sum[6] & 0x0f) | 0x50
	sum[8] = (sum[8] & 0x3f) | 0x80
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// BuildModelsRequest implements pluginsdk.ModelLister (console "fetch models").
func (p *Plugin) BuildModelsRequest(_ context.Context, in *pluginv1.BuildModelsRequestRequest) (*pluginv1.BuildModelsRequestResponse, error) {
	acc := in.GetAccount()
	typ := acc.GetType()
	c, err := accountCredentials(acc)
	if err != nil {
		return nil, err
	}
	targetURL := joinBasePath(p.resolveBaseURL(typ, c), "/models")
	headers := p.buildHeaders(typ, c, targetURL, "application/json", "")
	return &pluginv1.BuildModelsRequestResponse{
		Method:  http.MethodGet,
		Url:     targetURL,
		Headers: headers,
	}, nil
}

// ResolveModel implements pluginsdk.ModelResolver for endpoints whose model
// is not carried in the JSON body (videos_status, audio_stt).
func (p *Plugin) ResolveModel(_ context.Context, in *pluginv1.ResolveModelRequest) (*pluginv1.ResolveModelResponse, error) {
	switch in.GetMeta().GetProtocol() {
	case ProtocolVideosStatus:
		return &pluginv1.ResolveModelResponse{Model: "grok-imagine-video"}, nil
	case ProtocolAudioSTT:
		return &pluginv1.ResolveModelResponse{Model: "grok-voice"}, nil
	default:
		return &pluginv1.ResolveModelResponse{Model: DefaultTestModel}, nil
	}
}

// BuildTestRequest implements pluginsdk.Platform.
func (p *Plugin) BuildTestRequest(_ context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	acc := in.GetAccount()
	typ := acc.GetType()
	c, err := accountCredentials(acc)
	if err != nil {
		return nil, err
	}
	model := strings.TrimSpace(in.GetModel())
	if model == "" {
		model = DefaultTestModel
	}

	protocols := in.GetProtocols()
	useChat := len(protocols) > 0 && !slices.Contains(protocols, ProtocolResponses) && slices.Contains(protocols, ProtocolChat)

	base := p.resolveBaseURL(typ, c)
	var targetURL string
	var body []byte
	var usageProto string

	if useChat {
		targetURL = joinBasePath(base, "/chat/completions")
		body, _ = json.Marshal(map[string]any{
			"model":    model,
			"messages": []map[string]string{{"role": "user", "content": "ping"}},
			"stream":   false,
		})
		usageProto = ProtocolChat
	} else {
		targetURL = joinBasePath(base, "/responses")
		body, _ = json.Marshal(map[string]any{
			"model": model,
			"input": []map[string]any{
				{
					"role":    "user",
					"content": []map[string]string{{"type": "input_text", "text": "ping"}},
				},
			},
			"stream": true,
			"store":  false,
		})
		usageProto = ProtocolResponses
	}

	accept := "text/event-stream"
	if useChat {
		accept = "application/json"
	}
	headers := p.buildHeaders(typ, c, targetURL, accept, "application/json")
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           targetURL,
		Headers:       headers,
		BodyJson:      string(body),
		Model:         model,
		UsageProtocol: usageProto,
	}, nil
}
