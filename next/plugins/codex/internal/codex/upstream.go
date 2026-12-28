package codex

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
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
		applyInboundPassHeaders(u, in.GetInboundHeaders())
		u.DefaultHeader("content-type", "application/json")
		u.DefaultHeader("accept", "text/event-stream")
	case ProtocolResponsesWS:
		u = pluginsdk.NewUpstream(http.MethodGet, pluginsdk.WebSocketURL(hubBase+hubResponsesPath))
		applyInboundPassHeaders(u, in.GetInboundHeaders())
		if gjson.ParseBytes(in.GetBody()).IsObject() {
			u.DefaultHeader(HeaderHubWSInit, encodeWSInitHeader(bodyBytes, root, effModel))
		}
	case ProtocolImages:
		targetPath := hubImagesGenerationsPath
		if isImagesEditsEndpoint(meta) {
			targetPath = hubImagesEditsPath
		}
		u = pluginsdk.NewUpstream(http.MethodPost, hubBase+targetPath)
		applyInboundPassHeaders(u, in.GetInboundHeaders())
		u.DefaultHeader("content-type", "application/json")
		u.DefaultHeader("accept", imageAcceptHeader(root))
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", proto)
	}

	applyHubContextHeaders(u, meta, effModel)
	u.Header("authorization", "Bearer "+creds.AccountAPIKey)
	if sig := computeHubGatewaySig(st.HubAPIKey, creds.AccountAPIKey, false); sig != "" {
		u.Header(HeaderHubGatewaySig, sig)
	}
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
	sig := computeHubGatewaySig(st.HubAPIKey, creds.AccountAPIKey, true)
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
		return buildImageTestRequest(hubBase, creds.AccountAPIKey, sig, cmp.Or(rawModel, DefaultImageModel)), nil
	}
	return buildResponsesTestRequest(hubBase, creds.AccountAPIKey, sig, cmp.Or(rawModel, DefaultTestModel)), nil
}

func buildResponsesTestRequest(hubBase, accountKey, gatewaySig, model string) *pluginv1.BuildTestRequestResponse {
	body, _ := json.Marshal(map[string]any{
		"model":  model,
		"input":  DefaultTestPrompt,
		"stream": true,
	})
	hdrs := map[string]string{
		"authorization":         "Bearer " + accountKey,
		"content-type":          "application/json",
		"accept":                "text/event-stream",
		HeaderHubIsProbe:        "1",
		HeaderHubClientProtocol: ProtocolResponses,
		HeaderHubUpstreamModel:  model,
	}
	if gatewaySig != "" {
		hdrs[HeaderHubGatewaySig] = gatewaySig
	}
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           hubBase + hubResponsesPath,
		Headers:       hdrs,
		BodyJson:      string(body),
		Model:         model,
		UsageProtocol: ProtocolResponses,
	}
}

func buildImageTestRequest(hubBase, accountKey, gatewaySig, model string) *pluginv1.BuildTestRequestResponse {
	body, _ := json.Marshal(map[string]any{
		"model":         model,
		"prompt":        "a simple geometric pixel dot",
		"n":             1,
		"size":          "1024x1024",
		"quality":       "low",
		"output_format": "png",
	})
	hdrs := map[string]string{
		"authorization":         "Bearer " + accountKey,
		"content-type":          "application/json",
		"accept":                "application/json",
		HeaderHubIsProbe:        "1",
		HeaderHubClientProtocol: ProtocolImages,
		HeaderHubUpstreamModel:  model,
	}
	if gatewaySig != "" {
		hdrs[HeaderHubGatewaySig] = gatewaySig
	}
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           hubBase + hubImagesGenerationsPath,
		Headers:       hdrs,
		BodyJson:      string(body),
		Model:         model,
		UsageProtocol: ProtocolImages,
	}
}

func sha256LowerHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func computeHubGatewaySig(hubAPIKey, accountAPIKey string, isProbe bool) string {
	trimmedHub := strings.TrimSpace(hubAPIKey)
	trimmedAcct := strings.TrimSpace(accountAPIKey)
	if trimmedHub == "" || trimmedAcct == "" {
		return ""
	}
	adminHash := sha256LowerHex(trimmedHub)
	acctHash := sha256LowerHex(trimmedAcct)
	isProbeFlag := "0"
	if isProbe {
		isProbeFlag = "1"
	}
	mac := hmac.New(sha256.New, []byte(adminHash))
	_, _ = mac.Write([]byte("codex-hub-gw-v1|" + acctHash + "|" + isProbeFlag))
	return hex.EncodeToString(mac.Sum(nil))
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

func applyInboundPassHeaders(u *pluginsdk.Upstream, inbound map[string]string) {
	for k, v := range inbound {
		lower := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		if !isForwardableInboundHeader(lower, val) {
			continue
		}
		u.DefaultHeader(lower, val)
	}
}

func isForwardableInboundHeader(lowerKey, val string) bool {
	if lowerKey == "" || val == "" || !codexprim.IsValidHeaderValue(val) {
		return false
	}
	if lowerKey == "authorization" || strings.HasPrefix(lowerKey, "x-codex-hub-") {
		return false
	}
	switch lowerKey {
	case "host", "connection", "upgrade", "keep-alive", "transfer-encoding", "content-length":
		return false
	}
	return true
}

func applyHubContextHeaders(u *pluginsdk.Upstream, meta *pluginv1.RequestMeta, effModel string) {
	setCleanDefault(u, HeaderHubRequestID, meta.GetRequestId())
	setCleanDefault(u, HeaderHubClientProtocol, cmp.Or(meta.GetClientProtocol(), meta.GetProtocol()))
	setCleanDefault(u, HeaderHubSessionFingerprint, meta.GetSessionFingerprint())
	setCleanDefault(u, HeaderHubUpstreamModel, effModel)
	setCleanDefault(u, HeaderHubEndpoint, cmp.Or(meta.GetUpstreamEndpoint(), meta.GetEndpoint()))
	if meta.GetApiKeyId() > 0 {
		u.DefaultHeader(HeaderHubAPIKeyID, strconv.FormatInt(meta.GetApiKeyId(), 10))
	}
	if meta.GetUserId() > 0 {
		u.DefaultHeader(HeaderHubUserID, strconv.FormatInt(meta.GetUserId(), 10))
	}
}

func setCleanDefault(u *pluginsdk.Upstream, name, rawVal string) {
	v := strings.TrimSpace(rawVal)
	if v != "" && codexprim.IsValidHeaderValue(v) {
		u.DefaultHeader(name, v)
	}
}
