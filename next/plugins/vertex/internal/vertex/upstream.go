package vertex

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/providers/gemini"
)

// action is the model method of protocol on the upstream endpoint: that of
// the gemini endpoint (generateContent, or streamGenerateContent as
// server-sent events, gemini.GenerateMethod; stream for a request naming
// no endpoint), or countTokens; ok is false for a protocol the plugin does
// not speak.
func action(protocol, endpoint string, stream bool) (method string, ok bool) {
	switch protocol {
	case ProtocolGenerate:
		return gemini.GenerateMethod(endpoint, stream), true
	case ProtocolCountTokens:
		return "countTokens", true
	}
	return "", false
}

const (
	// modelPrefix is the resource prefix clients may put before a model id.
	modelPrefix = "models/"
	// contentType is the media type of every model request body.
	contentType = "application/json"
	// versionStable and versionBeta are the Vertex AI API versions.
	versionStable = "v1"
	versionBeta   = "v1beta1"
)

// apiBase is the scheme and host serving t: the global host for the express
// address and the global location, the multi-region's own for us and eu
// (aiplatform.<us|eu>.rep.googleapis.com, Google's "multi-regional
// endpoints"), else the region's.
func (p *Plugin) apiBase(t target) string {
	switch {
	case p.ep.API != "":
		return p.ep.API
	case t.express() || t.Location == LocationGlobal:
		return "https://" + APIHost
	case slices.Contains(multiRegions, t.Location):
		return "https://aiplatform." + t.Location + ".rep.googleapis.com"
	}
	return "https://" + t.Location + "-" + APIHost
}

// apiVersion is the Vertex AI version of a request (CONTRACTS §134.2): a
// Gemini client's request (clientProtocol gemini.*) on a v1beta upstream
// endpoint goes to v1beta1, Vertex's beta; everything else to v1: a Gemini
// client's v1 request, a request converted from another protocol and the
// account test (neither has a Gemini version of its own, whatever endpoint
// the core picked), and a request naming no endpoint.
func apiVersion(clientProtocol, endpoint string) string {
	gem := strings.HasPrefix(clientProtocol, manifest.PlatformGemini+".")
	if gem && endpoint != "" && gemini.EndpointVersion(endpoint) == gemini.VersionV1Beta {
		return versionBeta
	}
	return versionStable
}

// modelURL is the address of action on a Google publisher model in Vertex
// AI version, and the model id it names. With project and location it is
// the full resource path; without (an API key's express address) the
// publisher path alone.
func (p *Plugin) modelURL(t target, version, model, action string) (address, id string, err error) {
	id = strings.TrimPrefix(strings.TrimSpace(model), modelPrefix)
	if id == "" {
		return "", "", status.Error(codes.InvalidArgument, "the request names no model")
	}
	path := "/" + version
	if !t.express() {
		path += "/projects/" + url.PathEscape(t.Project) + "/locations/" + url.PathEscape(t.Location)
	}
	return p.apiBase(t) + path + "/publishers/google/models/" + url.PathEscape(id) + ":" + action, id, nil
}

// auth is the authoritative header set of an account's requests at now:
// the API key, or the access token the core keeps renewing (with the quota
// project of user credentials). An account without a usable token (none
// fetched yet, or the stored one has expired) answers FAILED_PRECONDITION
// before anything is relayed; the gateway moves on to another account
// without penalizing this one.
func (a account) auth(now time.Time) (map[string]string, error) {
	if a.typ == TypeAPIKey {
		key := a.creds.Str(fieldAPIKey)
		if key == "" {
			return nil, status.Error(codes.FailedPrecondition, "the account has no API key / 账号没有 API Key")
		}
		return map[string]string{"x-goog-api-key": key}, nil
	}
	token := a.creds.Str(fieldAccessToken)
	if token == "" || a.tokenExpired(now) {
		return nil, status.Error(codes.FailedPrecondition, "the account has no valid access token (none yet, or expired); the next credential refresh fetches one / 账号没有有效的访问令牌（尚未获取或已过期），等待下一次凭证刷新")
	}
	h := map[string]string{"authorization": "Bearer " + token}
	if keyKinds[a.typ].quotaProject {
		h["x-goog-user-project"] = a.target.Project
	}
	return h, nil
}

// tokenExpired reports a stored access token whose expires_at has passed. A
// token without a readable expiry is not known to be expired.
func (a account) tokenExpired(now time.Time) bool {
	at, ok := expiry.ExpiresAt(a.creds)
	return ok && !at.After(now)
}

// upstreamRequest is a POST of an action on a model for an account.
type upstreamRequest struct {
	url string
	// model is the model id the URL names.
	model string
	// auth are the credential headers (account.auth).
	auth map[string]string
}

// request describes a POST of action on model in Vertex AI version for the
// account.
func (p *Plugin) request(acc *pluginv1.Account, version, model, action string) (upstreamRequest, error) {
	a, err := readAccount(acc)
	if err != nil {
		return upstreamRequest{}, err
	}
	auth, err := a.auth(p.now())
	if err != nil {
		return upstreamRequest{}, err
	}
	address, id, err := p.modelURL(a.target, version, model, action)
	return upstreamRequest{url: address, model: id, auth: auth}, err
}

// countWrappers are the members a Gemini API countTokens body wraps its
// generation request in (camelCase or snake_case).
var countWrappers = []string{"generateContentRequest", "generate_content_request"}

// countMembers are the members of a generation request Vertex AI's
// countTokens takes at its top level (camelCase or snake_case); the rest
// (model, toolConfig, safetySettings, cachedContent, labels) it refuses.
var countMembers = map[string]bool{
	"contents": true, "systemInstruction": true, "system_instruction": true,
	"tools": true, "generationConfig": true, "generation_config": true,
}

// countTokensBody is a Gemini API countTokens body as Vertex AI's
// countTokens takes it. The Gemini API wraps a request carrying a system
// instruction, tools or a generation config in generateContentRequest (the
// core's conversions always do, naming the model); Vertex AI has those
// members at the top level and no wrapper, so the wrapped request is
// unwrapped to the members it takes, as they were written. A body without
// the wrapper goes as it is.
func countTokensBody(body []byte) []byte {
	for _, k := range countWrappers {
		inner := gjson.GetBytes(body, k)
		if !inner.IsObject() {
			continue
		}
		out := []byte{'{'}
		inner.ForEach(func(key, value gjson.Result) bool {
			if countMembers[key.Str] {
				if len(out) > 1 {
					out = append(out, ',')
				}
				out = append(append(append(out, key.Raw...), ':'), value.Raw...)
			}
			return true
		})
		return append(out, '}')
	}
	return body
}

// BuildUpstream implements pluginsdk.UpstreamBuilder. Vertex AI takes the
// Gemini API's body as it is, so the body goes upstream byte for byte (a
// countTokens body wrapping its request is unwrapped, countTokensBody); the
// model (after the account's mapping) goes into the path. Only the
// credential is authoritative; the content type and the client headers the
// core hands over (the gemini platform's passHeaders, already filtered) are
// defaults the operator may override.
func (p *Plugin) BuildUpstream(_ context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	meta := in.GetMeta()
	protocol, endpoint := meta.GetProtocol(), meta.GetUpstreamEndpoint()
	method, ok := action(protocol, endpoint, pluginsdk.RequestStream(in))
	if !ok {
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", protocol)
	}
	req, err := p.request(in.GetAccount(), apiVersion(meta.GetClientProtocol(), endpoint), meta.GetModel(), method)
	if err != nil {
		return nil, err
	}
	body := in.GetBody()
	if protocol == ProtocolCountTokens {
		body = countTokensBody(body)
	}
	return pluginsdk.NewUpstream(http.MethodPost, req.url).
		DefaultHeaderMap(in.GetInboundHeaders()).
		DefaultHeader("content-type", contentType).
		HeaderMap(req.auth).
		Body(body).
		Model(req.model).
		Build()
}

// BuildTestRequest implements pluginsdk.Platform: the smallest
// gemini.generate call on the endpoint the core names for it (streamed on a
// stream endpoint), on Vertex's v1 like every request without a Gemini
// client. Its usage is read with the gemini.generate rules.
func (p *Plugin) BuildTestRequest(_ context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	model := strings.TrimSpace(in.GetModel())
	if model == "" {
		model = DefaultTestModel
	}
	endpoint := pluginsdk.TestEndpoint(in, ProtocolGenerate)
	req, err := p.request(in.GetAccount(), apiVersion("", endpoint), model, gemini.GenerateMethod(endpoint, false))
	if err != nil {
		return nil, err
	}
	headers := maps.Clone(req.auth)
	headers["content-type"] = contentType
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           req.url,
		Headers:       headers,
		BodyJson:      gemini.GenerateContentPingBody(1),
		Model:         req.model,
		UsageProtocol: ProtocolGenerate,
	}, nil
}
