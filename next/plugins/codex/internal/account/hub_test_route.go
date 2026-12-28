package account

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// HubTestPath is the admin route testing Codex Hub connectivity and optional management API key.
	HubTestPath = "/hub/test"
	// DefaultAgentPath is the admin route returning the effective default User-Agent and Originator.
	DefaultAgentPath = "/agent/default"
	// HubHealthzPath and HubOverviewPath are the Codex Hub endpoints probed by POST /hub/test.
	HubHealthzPath  = "/healthz"
	HubOverviewPath = "/api/v1/overview"
)

// DefaultAgent answers GET /agent/default.
type DefaultAgent struct {
	UserAgent  string `json:"user_agent"`
	Originator string `json:"originator"`
}

// HandleDefaultAgent returns the effective default (User-Agent, Originator) pair resolved from
// authoritative remote codex-hub settings and built-in 0.180.0 defaults.
func (s *Service) HandleDefaultAgent(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req != nil && (req.GetCaller() != nil || req.GetPath() != "") && req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	s.refreshRemoteSettingsIfStale(ctx)
	ag := s.EffectiveRemoteSettings().ResolveDefaultAgent()
	return pluginsdk.DataResponse(DefaultAgent{
		UserAgent:  ag.UserAgent,
		Originator: ag.Originator,
	}), nil
}

// HubTestRequest is the optional JSON body of POST /hub/test.
type HubTestRequest struct {
	HubBaseURL *string `json:"hub_base_url,omitempty"`
	HubAPIKey  *string `json:"hub_api_key,omitempty"`
}

// HubTestResponse answers POST /hub/test.
type HubTestResponse struct {
	NormalizedURL  string `json:"normalized_url"`
	HealthOK       bool   `json:"health_ok"`
	AuthChecked    bool   `json:"auth_checked"`
	AuthOK         bool   `json:"auth_ok"`
	TotalAccounts  *int64 `json:"total_accounts,omitempty"`
	ActiveAccounts *int64 `json:"active_accounts,omitempty"`
	Message        string `json:"message"`
}

// HandleHubTest probes <hub_base_url>/healthz and, when hub_api_key is supplied,
// verifies <hub_base_url>/api/v1/overview as a strictly read-only probe.
func (s *Service) HandleHubTest(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	if s.host() == nil {
		return errNotReady(), nil
	}
	var in HubTestRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	normURL, apiKey, bad := s.resolveHubTestInputs(in)
	if bad != nil {
		return bad, nil
	}

	healthResp, healthErr := s.fetchHubJSON(ctx, http.MethodGet, normURL+HubHealthzPath, "", nil)
	if bad := checkHubHealthProbe(healthResp, healthErr, apiKey); bad != nil {
		return bad, nil
	}
	if apiKey == "" {
		if !isHubHealth(healthResp.GetBody()) {
			return upstreamError("not_codex_hub", "the answer is not a Codex Hub health report; check the service URL / 响应不是 Codex Hub 的健康检查结果，请检查服务地址"), nil
		}
		return pluginsdk.DataResponse(HubTestResponse{
			NormalizedURL: normURL,
			HealthOK:      true,
			Message:       "Codex Hub /healthz is healthy (management API key not provided) / Codex Hub 健康检查通过（未填写管理密钥，跳过管理鉴权检查）",
		}), nil
	}

	ovResp, ovErr := s.fetchHubJSON(ctx, http.MethodGet, normURL+HubOverviewPath, apiKey, nil)
	if ovResp != nil && (ovResp.GetStatus() == http.StatusUnauthorized || ovResp.GetStatus() == http.StatusForbidden) {
		return pluginsdk.ErrorResponse(
			http.StatusBadRequest,
			"hub_auth_rejected",
			"Codex Hub /healthz is reachable, but the management API key was rejected on /api/v1/overview / Codex Hub 服务连通正常，但管理密钥在 /api/v1/overview 被拒绝",
		), nil
	}
	if bad := mapHubHTTPFailure(ovResp, ovErr, apiKey); bad != nil {
		return bad, nil
	}
	overview := unwrapHubData(ovResp.GetBody())
	if !isHubOverview(overview) {
		return upstreamError("not_codex_hub", "the answer has no Codex Hub overview; check the service URL / 响应中没有 Codex Hub 的概览数据，请检查服务地址"), nil
	}

	out := HubTestResponse{
		NormalizedURL: normURL,
		HealthOK:      true,
		AuthChecked:   true,
		AuthOK:        true,
		Message:       "Codex Hub /healthz and management API key verified / Codex Hub 健康检查与管理密钥验证通过",
	}
	populateOverviewCounts(&out, overview)
	return pluginsdk.DataResponse(out), nil
}

func (s *Service) resolveHubTestInputs(in HubTestRequest) (normURL, apiKey string, bad *pluginv1.HTTPResponse) {
	st := s.settings()
	savedNormURL, _ := persona.NormalizeBaseURL(st.HubBaseURL)
	rawURL := st.HubBaseURL
	explicitURL := false
	if in.HubBaseURL != nil {
		rawURL = *in.HubBaseURL
		explicitURL = strings.TrimSpace(*in.HubBaseURL) != ""
	}
	var err error
	normURL, err = persona.NormalizeBaseURL(rawURL)
	if err != nil {
		return "", "", pluginsdk.BadRequest("hub_base_url", "invalid_url", err.Error())
	}
	if normURL == "" {
		return "", "", flowError("hub_not_configured", "enter Codex Hub service URL first / 请先填写 Codex Hub 服务地址")
	}

	urlModified := explicitURL && normURL != savedNormURL
	rawKey := st.HubAPIKey
	if in.HubAPIKey == nil {
		if urlModified {
			return "", "", pluginsdk.BadRequest("hub_api_key", "required", "hub_api_key is required when testing a modified hub_base_url / 测试修改后的服务地址时必须显式填写明文管理密钥")
		}
	} else {
		trimmed := strings.TrimSpace(*in.HubAPIKey)
		if trimmed == MaskedSecret {
			if urlModified {
				return "", "", pluginsdk.BadRequest("hub_api_key", "required", "hub_api_key is required when testing a modified hub_base_url / 测试修改后的服务地址时必须显式填写明文管理密钥")
			}
		} else {
			rawKey = trimmed
		}
	}
	apiKey = strings.TrimSpace(rawKey)
	if apiKey != "" && (!codexprim.IsValidHeaderValue(apiKey) || strings.ContainsAny(apiKey, " \t\r\n")) {
		return "", "", pluginsdk.BadRequest("hub_api_key", "pattern", "hub_api_key must not contain spaces or control characters / hub_api_key 不能包含空格或控制字符")
	}
	return normURL, apiKey, nil
}

func checkHubHealthProbe(r *pluginv1.ExecutionHTTPResponse, err error, secrets ...string) *pluginv1.HTTPResponse {
	if err != nil {
		msg := RedactSecrets(status.Convert(err).Message(), secrets...)
		if isPrivateUpstreamSSRFError(msg) {
			return privateUpstreamSSRFError()
		}
		if strings.Contains(msg, "neither one of the manifest's externalServices") ||
			strings.Contains(msg, "ui.settings.upstreamFields") {
			return pluginsdk.ErrorResponse(
				http.StatusBadRequest,
				"hub_url_not_saved",
				"Save plugin settings first so Sup2API allowlists the new Codex Hub address, then test the connection / 请先保存插件设置使 Sup2API 放行新的 Codex Hub 服务地址，再点击测试连接",
			)
		}
		return pluginsdk.Unavailable("cannot send request to Codex Hub / 无法向 Codex Hub 发送请求: " + msg)
	}
	st := r.GetStatus()
	if st == 0 {
		tErr := r.GetTransportError()
		if isPrivateUpstreamSSRFError(tErr) {
			return privateUpstreamSSRFError()
		}
		return upstreamError("hub_unreachable", "cannot reach Codex Hub /healthz / 无法连接 Codex Hub 健康检查接口: "+snippetText(tErr, secrets...))
	}
	if st >= 200 && st <= 299 {
		return nil
	}
	return upstreamError(
		"hub_unhealthy",
		fmt.Sprintf("Codex Hub /healthz returned HTTP %d / Codex Hub 健康检查返回 HTTP %d: %s", st, st, hubFailureText(r.GetBody(), secrets...)),
	)
}

// isHubHealth recognizes codex-hub's /healthz report. {"status":"ok"} alone is what
// many services answer; every hub also reports its transport bridge.
func isHubHealth(body []byte) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	report := gjson.ParseBytes(body)
	return report.Get("status").Type == gjson.String && report.Get("bridge_healthy").IsBool()
}

// isHubOverview recognizes the account counts every codex-hub overview has.
func isHubOverview(data gjson.Result) bool {
	return data.Get("total_accounts").Type == gjson.Number && data.Get("active").Type == gjson.Number
}

func populateOverviewCounts(out *HubTestResponse, data gjson.Result) {
	if !data.IsObject() {
		return
	}
	for _, k := range []string{"total", "total_accounts", "accounts.total"} {
		if v := data.Get(k); v.Type == gjson.Number {
			n := v.Int()
			out.TotalAccounts = &n
			break
		}
	}
	for _, k := range []string{"active", "active_accounts", "accounts.active"} {
		if v := data.Get(k); v.Type == gjson.Number {
			n := v.Int()
			out.ActiveAccounts = &n
			break
		}
	}
}

func isPrivateUpstreamSSRFError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "private, loopback")
}

func privateUpstreamSSRFError() *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(
		http.StatusBadRequest,
		"ssrf_private_upstream_blocked",
		"Blocked by Sup2API private-IP SSRF guard; set SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true on all Sup2API nodes when Codex Hub uses a private, loopback, or LAN address / 被 Sup2API 内网 SSRF 防护拦截：若 Codex Hub 部署在内网、局域网或本机回环地址，请在所有 Sup2API 节点设置环境变量 SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true",
	)
}
