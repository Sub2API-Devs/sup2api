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
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/providers/openai"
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
	if c.AccessToken == "" {
		return c, status.Errorf(codes.FailedPrecondition, "account %d has no access_token; authorize it again / 账号缺少 access_token，请重新授权", acc.GetId())
	}
	return c, nil
}

func (p *Plugin) resolveBaseURL(c credentials) string {
	return cmp.Or(c.BaseURL, p.ep.CLIBase)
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
	if p.ep.CLIBase != "" {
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

func (p *Plugin) buildHeaders(c credentials, targetURL, accept, contentType string) map[string]string {
	ver, ident, ua := p.resolveIdentity(c)
	h := map[string]string{
		"authorization": "Bearer " + c.AccessToken,
		"user-agent":    ua,
	}
	if accept != "" {
		h["accept"] = accept
	}
	if contentType != "" {
		h["content-type"] = contentType
	}
	// Official xai-org/grok-build v1.0.45 identity headers:
	// `x-xai-token-auth` and `x-authenticateresponse` are stamped strictly when
	// targeting `cli-chat-proxy.grok.com` (never on direct `api.x.ai`), while
	// `x-grok-client-*` headers identify the client across endpoints.
	if p.isCLIProxyTarget(targetURL) {
		h["x-authenticateresponse"] = OfficialAuthResp
		h["x-xai-token-auth"] = OfficialTokenAuth
	}
	h["x-grok-client-version"] = ver
	h["x-grok-client-identifier"] = ident
	h["x-grok-client-mode"] = OfficialClientMode
	if c.UserID != "" && paramoverride.ValidHeaderValue(c.UserID) {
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
	c, err := accountCredentials(in.GetAccount())
	if err != nil {
		return nil, err
	}
	proto := in.GetMeta().GetProtocol()
	isStream := in.GetMeta().GetStream() || (len(in.GetBody()) > 0 && gjson.GetBytes(in.GetBody(), "stream").Bool())
	r, err := upstreamRoute(in, isStream)
	if err != nil {
		return nil, err
	}
	targetURL := joinBasePath(p.resolveBaseURL(c), r.path)
	cliProxy := p.isCLIProxyTarget(targetURL)
	bodyToSend, err := rewriteGrokBody(proto, in.GetBody(), isStream, cliProxy)
	if err != nil {
		return nil, err
	}
	headers := p.buildHeaders(c, targetURL, r.accept, r.contentType)
	if proto == ProtocolResponses || proto == ProtocolChat {
		p.stampSamplingHeaders(headers, c, in.GetAccount().GetId(), in.GetMeta().GetApiKeyId(), bodyToSend, r.model, cliProxy)
	}
	u := pluginsdk.NewUpstream(r.method, targetURL).HeaderMap(headers)
	if r.method != http.MethodGet {
		u = u.Body(bodyToSend)
	}
	if r.model != "" {
		u = u.Model(r.model)
	}
	return u.Build()
}

// route is where a request goes upstream: method, path below the base URL,
// accept and content type, and the model it reports.
type route struct {
	method, path, accept, contentType, model string
}

// routePaths are the paths of the protocols whose path is fixed.
var routePaths = map[string]string{
	ProtocolResponses: "/responses", ProtocolChat: "/chat/completions",
	ProtocolVideosGenerations: "/videos/generations", ProtocolVideosEdits: "/videos/edits", ProtocolVideosExtensions: "/videos/extensions",
	ProtocolAudioTTS: "/tts", ProtocolAudioSTT: "/stt",
}

// upstreamRoute is the route of in: by its protocol, and for openai.images
// by its upstream endpoint (generations or edits, CONTRACTS §156).
func upstreamRoute(in *pluginv1.ExecuteRequest, stream bool) (route, error) {
	const jsonType = "application/json"
	proto := in.GetMeta().GetProtocol()
	r := route{method: http.MethodPost, path: routePaths[proto], accept: jsonType, contentType: jsonType, model: pluginsdk.RequestModel(in)}
	switch proto {
	case ProtocolResponses, ProtocolChat:
		r.accept = streamAccept(stream, "")
	case ProtocolImages:
		r.path, r.accept = openai.ImagesPath(in.GetMeta().GetUpstreamEndpoint()), streamAccept(stream, jsonType)
	case ProtocolVideosGenerations, ProtocolVideosEdits, ProtocolVideosExtensions:
	case ProtocolVideosStatus:
		id := strings.TrimSpace(in.GetMeta().GetPathParams()["id"])
		if id == "" {
			return route{}, status.Error(codes.InvalidArgument, "video id is required")
		}
		r.method, r.path, r.contentType = http.MethodGet, "/videos/"+url.PathEscape(id), ""
	case ProtocolAudioTTS, ProtocolAudioSTT:
		r.model = audioModel(in.GetBody(), r.model)
		if proto == ProtocolAudioTTS {
			r.accept = "application/json, audio/*"
		}
	default:
		return route{}, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", proto)
	}
	return r, nil
}

// streamAccept is the accept header of an answer: an event stream, else
// whole.
func streamAccept(stream bool, whole string) string {
	if stream {
		return "text/event-stream"
	}
	return whole
}

// audioModel is the model of an audio request: the body's, when the
// request names none or the default grok-voice.
func audioModel(body []byte, model string) string {
	if m := strings.TrimSpace(gjson.GetBytes(body, "model").String()); m != "" && (model == "" || model == "grok-voice") {
		return m
	}
	return model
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

const (
	poolSizeHeader = "x-sub2api-grok-pool-size"
	poolTTLHeader  = "x-sub2api-grok-pool-ttl-min"
)

func (p *Plugin) stampSamplingHeaders(headers map[string]string, c credentials, accountID, apiKeyID int64, body []byte, model string, cliProxy bool) {
	headers["x-grok-conv-id"] = deriveConvID(accountID, apiKeyID, body)
	// Session ID starts from a deterministic per-account seed in Go while
	// sub2api-grok-cli manages bounded slot pooling and sliding TTL rotation.
	headers["x-grok-session-id"] = deriveAccountUUIDv4("session", accountID, "v1")
	// Agent ID is strictly 1-to-1 per Grok account (stored `agent_id` or deterministic
	// `accountAgentID(accountID)`), NEVER per downstream API key and NEVER shared across accounts.
	agentID := c.AgentID
	if agentID == "" || !paramoverride.ValidHeaderValue(agentID) {
		agentID = accountAgentID(accountID)
	}
	headers["x-grok-agent-id"] = agentID
	seq := p.nextReqSeq()
	reqSeed := strconv.FormatInt(p.currentTime().UnixNano(), 10) + ":" + strconv.FormatUint(seq, 10) + ":" + fullBodyDigest(body)
	headers["x-grok-req-id"] = deriveAccountUUIDv4("req", accountID, reqSeed)
	if cliProxy && model != "" && paramoverride.ValidHeaderValue(model) {
		headers["x-grok-model-override"] = model
	}
	poolSize, poolTTL := p.settings.Load().sessionPoolValues()
	headers[poolSizeHeader] = strconv.Itoa(poolSize)
	headers[poolTTLHeader] = strconv.Itoa(poolTTL)
}

func fullBodyDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:16])
}

func deriveAccountUUIDv4(kind string, accountID int64, extra string) string {
	sum := sha256.Sum256([]byte("sub2api-grok-" + kind + ":" + strconv.FormatInt(accountID, 10) + ":" + extra))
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
	c, err := accountCredentials(acc)
	if err != nil {
		return nil, err
	}
	targetURL := joinBasePath(p.resolveBaseURL(c), "/models")
	headers := p.buildHeaders(c, targetURL, "application/json", "")
	return &pluginv1.BuildModelsRequestResponse{
		Method:  http.MethodGet,
		Url:     targetURL,
		Headers: headers,
	}, nil
}

// ResolveModel implements pluginsdk.ModelResolver for endpoints whose model
// is optional or not carried in the JSON body (videos_status, audio_tts, audio_stt).
func (p *Plugin) ResolveModel(_ context.Context, in *pluginv1.ResolveModelRequest) (*pluginv1.ResolveModelResponse, error) {
	switch in.GetMeta().GetProtocol() {
	case ProtocolVideosStatus:
		return &pluginv1.ResolveModelResponse{Model: "grok-imagine-video"}, nil
	case ProtocolAudioTTS, ProtocolAudioSTT:
		return &pluginv1.ResolveModelResponse{Model: "grok-voice"}, nil
	default:
		return &pluginv1.ResolveModelResponse{Model: DefaultTestModel}, nil
	}
}

// BuildTestRequest implements pluginsdk.Platform.
func (p *Plugin) BuildTestRequest(_ context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	acc := in.GetAccount()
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

	base := p.resolveBaseURL(c)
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
		cliProxy := p.isCLIProxyTarget(targetURL)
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
	cliProxy := p.isCLIProxyTarget(targetURL)
	headers := p.buildHeaders(c, targetURL, accept, "application/json")
	p.stampSamplingHeaders(headers, c, acc.GetId(), 0, body, model, cliProxy)
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           targetURL,
		Headers:       headers,
		BodyJson:      string(body),
		Model:         model,
		UsageProtocol: usageProto,
	}, nil
}
