package subhubclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// HubTestRoutePath is the console route HandleTestConnection serves.
const HubTestRoutePath = "/hub/test"

// ConnectionTest configures HandleTestConnection.
type ConnectionTest struct {
	Identity Identity
	Host     HostFunc
	// Saved returns the connection of the saved plugin settings.
	Saved func() (hubBaseURL, hubAPIKey string)
	// AuthPath is what the management key is checked with, a read-only admin
	// endpoint: HubOverviewPath (default) or HubSettingsPath.
	AuthPath string
	// IsHealth and IsAuthAnswer recognize the hub by its /healthz body and
	// by the data at AuthPath, so that another service at the address does
	// not pass. By default a health report is an object with a status and
	// the other answer any object. Where IsAuthAnswer tells and a key is
	// given, the health report's form does not matter: a proxy in front of
	// the hub may answer /healthz itself.
	IsHealth     func(body []byte) bool
	IsAuthAnswer func(data json.RawMessage) bool
}

// ConnectionTestRequest is the body of the route; a field left out means the
// saved value.
type ConnectionTestRequest struct {
	HubBaseURL *string `json:"hub_base_url,omitempty"`
	HubAPIKey  *string `json:"hub_api_key,omitempty"`
}

// ConnectionTestResult is its answer.
type ConnectionTestResult struct {
	NormalizedURL  string `json:"normalized_url"`
	HealthOK       bool   `json:"health_ok"`
	AuthChecked    bool   `json:"auth_checked"`
	AuthOK         bool   `json:"auth_ok"`
	TotalAccounts  *int64 `json:"total_accounts,omitempty"`
	ActiveAccounts *int64 `json:"active_accounts,omitempty"`
	Message        string `json:"message"`
}

// HandleTestConnection checks that a hub answers at the address and, given a
// management key, that the hub accepts it. It changes nothing.
func (t ConnectionTest) HandleTestConnection(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	h := t.Host.host()
	if h == nil {
		return notReady(), nil
	}
	var in ConnectionTestRequest
	if bad := decodeOptionalJSON(req, &in); bad != nil {
		return bad, nil
	}
	base, key, bad := t.inputs(in)
	if bad != nil {
		return bad, nil
	}
	out := ConnectionTestResult{NormalizedURL: base, HealthOK: true}
	if bad := t.checkHealth(ctx, h, base, key); bad != nil {
		return bad, nil
	}
	name := t.Identity.HubDisplayName
	if key == "" {
		out.Message = fmt.Sprintf("%[1]s is healthy; no management key to check / %[1]s 健康检查通过（未填写管理密钥，跳过管理鉴权检查）", name)
		return pluginsdk.DataResponse(out), nil
	}
	if bad := t.checkKey(ctx, h, base, key, &out); bad != nil {
		return bad, nil
	}
	out.AuthChecked, out.AuthOK = true, true
	out.Message = fmt.Sprintf("%[1]s and the management key are verified / %[1]s 健康检查与管理密钥验证通过", name)
	return pluginsdk.DataResponse(out), nil
}

// inputs are the address and key to test. The saved key goes only to the
// saved address: anywhere else it would be handed to whoever answers there.
func (t ConnectionTest) inputs(in ConnectionTestRequest) (base, key string, bad *pluginv1.HTTPResponse) {
	savedURL, savedKey := "", ""
	if t.Saved != nil {
		savedURL, savedKey = t.Saved()
	}
	rawURL := savedURL
	if in.HubBaseURL != nil {
		rawURL = *in.HubBaseURL
	}
	base, err := NormalizeBaseURL(rawURL)
	if err != nil {
		return "", "", pluginsdk.BadRequest("hub_base_url", "invalid_url", err.Error())
	}
	if base == "" {
		return "", "", pluginsdk.ErrorResponse(http.StatusBadRequest, "hub_not_configured",
			fmt.Sprintf("enter the %[1]s service URL first / 请先填写 %[1]s 服务地址", t.Identity.HubDisplayName))
	}
	if in.HubAPIKey != nil && strings.TrimSpace(*in.HubAPIKey) != MaskedSecret {
		key = strings.TrimSpace(*in.HubAPIKey)
	} else {
		if saved, _ := NormalizeBaseURL(savedURL); base != saved {
			return "", "", pluginsdk.BadRequest("hub_api_key", "required", "enter the management key to test another service URL / 测试修改后的服务地址时必须填写明文管理密钥")
		}
		key = CleanSecret(savedKey)
	}
	if key != "" && !validSecret(key) {
		return "", "", pluginsdk.BadRequest("hub_api_key", "pattern", "the management key must not contain spaces or control characters / 管理密钥不能包含空格或控制字符")
	}
	return base, key, nil
}

func (t ConnectionTest) checkHealth(ctx context.Context, h pluginsdk.Host, base, key string) *pluginv1.HTTPResponse {
	r, err := SendJSON(ctx, h, Request{Method: http.MethodGet, URL: base + HubHealthzPath})
	if bad := unreachable(t.Identity, r, err, key); bad != nil {
		return bad
	}
	if !succeeded(r) {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "hub_unhealthy", DescribeFailure(t.Identity, r, nil, key))
	}
	healthy := t.IsHealth
	if healthy == nil {
		healthy = func(body []byte) bool { return parseObject(body).text("status") != "" }
	}
	if (key == "" || t.IsAuthAnswer == nil) && !healthy(r.GetBody()) {
		return t.anotherService()
	}
	return nil
}

func (t ConnectionTest) checkKey(ctx context.Context, h pluginsdk.Host, base, key string, out *ConnectionTestResult) *pluginv1.HTTPResponse {
	path := t.AuthPath
	if path == "" {
		path = HubOverviewPath
	}
	r, err := SendJSON(ctx, h, Request{Method: http.MethodGet, URL: base + path, Bearer: key})
	if st := r.GetStatus(); err == nil && (st == http.StatusUnauthorized || st == http.StatusForbidden) {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "hub_auth_rejected",
			fmt.Sprintf("%[1]s is reachable but rejected the management key / %[1]s 连通正常，但拒绝了管理密钥", t.Identity.HubDisplayName))
	}
	if bad := MapHTTPFailure(t.Identity, r, err, key); bad != nil {
		return bad
	}
	data := UnwrapData(r.GetBody())
	overview := parseObject(data)
	if overview == nil || t.IsAuthAnswer != nil && !t.IsAuthAnswer(data) {
		return t.anotherService()
	}
	out.TotalAccounts = overview.count("total_accounts", "total")
	out.ActiveAccounts = overview.count("active_accounts", "active")
	return nil
}

func (t ConnectionTest) anotherService() *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadGateway, "not_a_hub",
		fmt.Sprintf("the answer is not from %[1]s; check the service URL / 响应不是来自 %[1]s，请检查服务地址", t.Identity.HubDisplayName))
}

// count is the first of keys that holds a number.
func (o jsonObject) count(keys ...string) *int64 {
	for _, k := range keys {
		var n int64
		if raw := o[k]; len(raw) > 0 && !bytes.Equal(raw, []byte("null")) && json.Unmarshal(raw, &n) == nil {
			return &n
		}
	}
	return nil
}

func notReady() *pluginv1.HTTPResponse {
	return pluginsdk.Unavailable("the plugin is not ready / 插件尚未就绪")
}

// decodeOptionalJSON reads the body of a route into v; an empty one leaves v
// alone.
func decodeOptionalJSON(req *pluginv1.HTTPRequest, v any) *pluginv1.HTTPResponse {
	if len(bytes.TrimSpace(req.GetBody())) == 0 || json.Unmarshal(req.GetBody(), v) == nil {
		return nil
	}
	return pluginsdk.BadRequest("body", "invalid_json", "the request body is not valid JSON / 请求体不是合法 JSON")
}
