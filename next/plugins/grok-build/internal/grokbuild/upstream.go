package grokbuild

import (
	"cmp"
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
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

func accountCredentials(acc *pluginv1.Account) (credentials, error) {
	if acc == nil {
		return credentials{}, status.Error(codes.FailedPrecondition, "account required")
	}
	typ := acc.GetType()
	if !knownType(typ) {
		return credentials{}, status.Errorf(codes.FailedPrecondition, "account %d: unsupported account type %q", acc.GetId(), typ)
	}
	c, err := decodeAccountConfig(acc)
	if err != nil {
		return c, err
	}
	if c.effectiveToken(typ) == "" {
		return c, status.Errorf(codes.FailedPrecondition, "account %d has no access_token or api_key / 账号缺少凭证，请重新授权", acc.GetId())
	}
	return c, nil
}

func (p *Plugin) resolveBaseURL(typ string, c credentials) string {
	fallback := p.ep.APIBase
	if isOAuthType(typ) {
		fallback = p.ep.CLIBase
	}
	return cmp.Or(c.BaseURL, fallback)
}

func (p *Plugin) resolveIdentity(c credentials) (ver, ident, ua string) {
	var s Settings
	if loaded := p.settings.Load(); loaded != nil {
		s = *loaded
	}
	ver = cmp.Or(c.ClientVersion, s.ClientVersion, OfficialCLIVersion)
	ident = cmp.Or(c.ClientIdentifier, s.ClientIdentifier, OfficialClientIdent)
	ua = cmp.Or(c.UserAgent, s.UserAgent, defaultUserAgent(ident, ver))
	return ver, ident, ua
}

func (p *Plugin) isCLIProxyTarget(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(u.Hostname()), "cli-chat-proxy.grok.com") {
		return true
	}
	if p.ep.CLIBase != "" && p.ep.CLIBase != p.ep.APIBase {
		if cliURL, err := url.Parse(p.ep.CLIBase); err == nil && cliURL.Host != "" {
			cliPrefix := strings.TrimRight(p.ep.CLIBase, "/")
			if strings.EqualFold(u.Host, cliURL.Host) &&
				(rawURL == cliPrefix || strings.HasPrefix(rawURL, cliPrefix+"/")) {
				return true
			}
		}
	}
	return false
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
	// Official xai-org/grok-build v1.0.45 identity headers:
	// `x-xai-token-auth` and `x-authenticateresponse` are stamped strictly for
	// non-API-Key accounts targeting `cli-chat-proxy.grok.com`, while
	// `x-grok-client-*` headers identify the client across both endpoints.
	if typ != TypeAPIKey && p.isCLIProxyTarget(targetURL) {
		h["x-authenticateresponse"] = OfficialAuthResp
		h["x-xai-token-auth"] = OfficialTokenAuth
	}
	h["x-grok-client-version"] = ver
	h["x-grok-client-identifier"] = ident
	h["x-grok-client-mode"] = OfficialClientMode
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

	rawBody := in.GetBody()
	isStream := in.GetMeta().GetStream() || (len(rawBody) > 0 && gjson.GetBytes(rawBody, "stream").Bool())
	model := pluginsdk.RequestModel(in)

	method := http.MethodPost
	relPath := ""
	accept := "application/json"
	contentType := "application/json"

	switch proto {
	case ProtocolResponses:
		relPath = "/responses"
		if isStream {
			accept = "text/event-stream"
		} else {
			accept = ""
		}
	case ProtocolChat:
		relPath = "/chat/completions"
		if isStream {
			accept = "text/event-stream"
		} else {
			accept = ""
		}
	case ProtocolImages:
		relPath = "/images/generations"
	case ProtocolImagesEdit:
		relPath = "/images/edits"
	case ProtocolVideosGenerations:
		relPath = "/videos/generations"
	case ProtocolVideosEdits:
		relPath = "/videos/edits"
	case ProtocolVideosExtensions:
		relPath = "/videos/extensions"
	case ProtocolVideosStatus:
		method = http.MethodGet
		id := strings.TrimSpace(in.GetMeta().GetPathParams()["id"])
		if id == "" {
			return nil, status.Error(codes.InvalidArgument, "video id is required")
		}
		relPath = "/videos/" + url.PathEscape(id)
		contentType = ""
	case ProtocolAudioTTS:
		relPath = "/tts"
		accept = "application/json, audio/*"
	case ProtocolAudioSTT:
		relPath = "/stt"
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", proto)
	}

	targetURL := joinBasePath(base, relPath)
	cliProxy := typ != TypeAPIKey && p.isCLIProxyTarget(targetURL)
	bodyToSend, err := rewriteGrokBody(proto, rawBody, isStream, cliProxy)
	if err != nil {
		return nil, err
	}

	headers := p.buildHeaders(typ, c, targetURL, accept, contentType)
	if proto == ProtocolResponses || proto == ProtocolChat {
		p.stampSamplingHeaders(headers, acc.GetId(), in.GetMeta().GetApiKeyId(), bodyToSend, model, cliProxy)
	}

	u := pluginsdk.NewUpstream(method, targetURL).HeaderMap(headers)
	if method != http.MethodGet {
		u = u.Body(bodyToSend)
	}
	if model != "" {
		u = u.Model(model)
	}
	return u.Build()
}

func rewriteGrokBody(proto string, raw []byte, isStream, cliProxy bool) ([]byte, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	switch proto {
	case ProtocolResponses:
		out, err := jsonedit.Edit(raw, func(d *jsonedit.Doc) {
			if !d.Root().IsObject() {
				return
			}
			d.Default("store", []byte("false"))
			if cliProxy {
				ensureEncryptedContentInclude(d, d.Root().Get("include"))
			}
		})
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "invalid JSON request body")
		}
		return out, nil
	case ProtocolChat:
		if !isStream {
			return raw, nil
		}
		out, err := jsonedit.Edit(raw, func(d *jsonedit.Doc) {
			if !d.Root().IsObject() {
				return
			}
			d.Default("stream_options.include_usage", []byte("true"))
		})
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "invalid JSON request body")
		}
		return out, nil
	default:
		return raw, nil
	}
}

func ensureEncryptedContentInclude(d *jsonedit.Doc, inc gjson.Result) {
	const reqItem = "reasoning.encrypted_content"
	if !inc.Exists() || inc.Type == gjson.Null {
		d.Set("include", []byte(`["reasoning.encrypted_content"]`))
		return
	}
	if !inc.IsArray() {
		return
	}
	var items []string
	has := false
	inc.ForEach(func(_, v gjson.Result) bool {
		if v.Type == gjson.String {
			if v.Str == reqItem {
				has = true
			}
			items = append(items, v.Str)
		}
		return true
	})
	if has {
		return
	}
	items = append(items, reqItem)
	encoded, _ := json.Marshal(items)
	d.Replace(inc, encoded)
}

func (p *Plugin) stampSamplingHeaders(headers map[string]string, accountID, apiKeyID int64, body []byte, model string, cliProxy bool) {
	headers["x-grok-conv-id"] = deriveConvID(accountID, apiKeyID, body)
	headers["x-grok-session-id"] = deriveScopedUUIDv4(accountID, apiKeyID, "session", "")
	headers["x-grok-agent-id"] = deriveScopedUUIDv4(accountID, apiKeyID, "agent", "")
	headers["x-grok-req-id"] = deriveScopedUUIDv4(accountID, apiKeyID, "req", strconv.FormatInt(p.currentTime().UnixNano(), 10)+":"+shortBodyDigest(body))
	if cliProxy && model != "" && paramoverride.ValidHeaderValue(model) {
		headers["x-grok-model-override"] = model
	}
}

func shortBodyDigest(body []byte) string {
	sample := body
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	sum := sha256.Sum256(sample)
	return hex.EncodeToString(sum[:12])
}

func deriveScopedUUIDv4(accountID, apiKeyID int64, kind, extra string) string {
	sum := sha256.Sum256([]byte("sub2api-grok-" + kind + ":" + strconv.FormatInt(accountID, 10) + ":" + strconv.FormatInt(apiKeyID, 10) + ":" + extra))
	sum[6] = (sum[6] & 0x0f) | 0x40
	sum[8] = (sum[8] & 0x3f) | 0x80
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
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
		cliProxy := typ != TypeAPIKey && p.isCLIProxyTarget(targetURL)
		payload := map[string]any{
			"model": model,
			"input": []map[string]any{
				{
					"role":    "user",
					"content": []map[string]string{{"type": "input_text", "text": "ping"}},
				},
			},
			"stream": true,
			"store":  false,
		}
		if cliProxy {
			payload["include"] = []string{"reasoning.encrypted_content"}
		}
		body, _ = json.Marshal(payload)
		usageProto = ProtocolResponses
	}

	accept := "text/event-stream"
	if useChat {
		accept = ""
	}
	cliProxy := typ != TypeAPIKey && p.isCLIProxyTarget(targetURL)
	headers := p.buildHeaders(typ, c, targetURL, accept, "application/json")
	p.stampSamplingHeaders(headers, acc.GetId(), 0, body, model, cliProxy)
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           targetURL,
		Headers:       headers,
		BodyJson:      string(body),
		Model:         model,
		UsageProtocol: usageProto,
	}, nil
}
