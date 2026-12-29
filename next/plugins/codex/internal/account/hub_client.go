package account

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// HubAccountInfoPath, HubAccountSelfPath, and HubAccountUsagePath are per-account codex-hub endpoints (Bearer cxh_ak_...).
	HubAccountInfoPath  = "/api/v1/account/info"
	HubAccountSelfPath  = "/api/v1/account/self"
	HubAccountUsagePath = "/api/v1/account/usage"

	// HubResetCreditsPath and HubResetConsumePath are per-account codex-hub reset endpoints (Bearer cxh_ak_...).
	HubResetCreditsPath = "/api/v1/account/reset-credits"
	HubResetConsumePath = HubResetCreditsPath + "/consume"

	// HubOAuthCodexStartPath, HubOAuthCodexExchangePath, HubOAuthDeviceStartPath,
	// HubOAuthDevicePollPath, HubAccountsSummariesPath, HubAccountsPrefix, and
	// HubSettingsPath are admin codex-hub endpoints (Bearer cxh_adm_...).
	HubOAuthCodexStartPath    = "/api/v1/oauth/codex/start"
	HubOAuthCodexExchangePath = "/api/v1/oauth/codex/exchange"
	HubOAuthDeviceStartPath   = "/api/v1/oauth/device/start"
	HubOAuthDevicePollPath    = "/api/v1/oauth/device/poll"
	HubAccountsSummariesPath  = "/api/v1/accounts/summaries"
	HubAccountsPrefix         = "/api/v1/accounts/"
	HubSettingsPath           = "/api/v1/settings"

	// HeaderProxyTicket is the console header carrying an opaque proxy ticket for OAuth / device flows.
	HeaderProxyTicket = "X-Sub2API-Proxy-Ticket"

	// HeaderHubVerifyKeyHash is the admin ownership-guard header binding /api/v1/accounts/:id calls to an expected cxh_ak_... SHA-256 hash.
	HeaderHubVerifyKeyHash = "X-Codex-Hub-Verify-Key-Hash"
)

// HubAuthOptions holds common metadata forwarded to codex-hub OAuth and device-code endpoints.
// AccountID names a saved local sup2api accounts.id (checked against caller scope); RemoteAccountID
// names an unsaved create-mode draft's remote codex-hub gpt_accounts.id for in-place re-authorization.
type HubAuthOptions struct {
	AccountID           int64  `json:"account_id,omitempty"`
	RemoteAccountID     int64  `json:"remote_account_id,omitempty"`
	AccountAPIKey       string `json:"account_api_key,omitempty"`
	ProxyURL            string `json:"proxy_url,omitempty"`
	Name                string `json:"name,omitempty"`
	UserAgent           string `json:"user_agent,omitempty"`
	Originator          string `json:"originator,omitempty"`
	PinUserAgentVersion *bool  `json:"pin_user_agent_version,omitempty"`
	InstallationID      string `json:"installation_id,omitempty"`
	ClearClientIdentity bool   `json:"clear_client_identity,omitempty"`
}

func (o HubAuthOptions) validateHeaders() *pluginv1.HTTPResponse {
	for _, item := range []struct{ field, val string }{
		{"proxy_url", o.ProxyURL},
		{"name", o.Name},
		{"user_agent", o.UserAgent},
		{"originator", o.Originator},
		{"installation_id", o.InstallationID},
	} {
		v := strings.TrimSpace(item.val)
		if !codexprim.IsValidHeaderValue(v) {
			return pluginsdk.BadRequest(item.field, "pattern", item.field+" must not contain control characters / "+item.field+" 不能包含控制字符")
		}
		if item.field == "installation_id" && v != "" && !codexprim.IsUUIDv4(v) {
			return pluginsdk.BadRequest("installation_id", "pattern", "installation_id must be a valid UUID v4 / installation_id 必须是合法的 UUID v4")
		}
	}
	return nil
}

func (s *Service) requireAdminCallerAndHub(req *pluginv1.HTTPRequest) (hubBase, hubKey string, bad *pluginv1.HTTPResponse) {
	if req.GetCaller().GetUserId() <= 0 {
		return "", "", pluginsdk.Unauthenticated()
	}
	if s.host() == nil {
		return "", "", errNotReady()
	}
	st := s.settings()
	normURL, err := persona.NormalizeBaseURL(st.HubBaseURL)
	if err != nil || normURL == "" {
		return "", "", flowError("hub_not_configured", "configure Codex Hub service URL in plugin settings first / 请先在 Codex 插件设置中配置 Codex Hub 服务地址")
	}
	key := strings.TrimSpace(st.HubAPIKey)
	if key == "" {
		return "", "", flowError("hub_key_not_configured", "configure Codex Hub management API key (cxh_adm_...) in plugin settings first / 请先在 Codex 插件设置中配置 Codex Hub 管理密钥（cxh_adm_...）")
	}
	return normURL, key, nil
}

func (s *Service) prepareHubAuthPayload(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	opts HubAuthOptions,
	extra map[string]any,
	skipMode reauthSkipMode,
) (map[string]any, bool, *pluginv1.HTTPResponse) {
	if bad := opts.validateHeaders(); bad != nil {
		return nil, false, bad
	}
	reauthKey, remoteID, autoResolved, bad := s.resolveReauthTarget(ctx, req, opts.AccountAPIKey, opts.AccountID, skipMode)
	if bad != nil {
		return nil, false, bad
	}
	if opts.AccountID <= 0 && opts.RemoteAccountID > 0 && reauthKey == "" && skipMode == reauthSkipNone {
		return nil, false, pluginsdk.ErrorResponse(
			http.StatusForbidden,
			"forbidden",
			"remote_account_id requires account_id or matching account_api_key / 未保存账号传入 remote_account_id 时必须同时提供对应的明文 account_api_key",
		)
	}
	out := make(map[string]any, 11+len(extra))
	for k, v := range extra {
		out[k] = v
	}
	putTrimmed(out, "proxy_url", opts.ProxyURL)
	putTrimmed(out, "name", opts.Name)
	putTrimmed(out, "user_agent", opts.UserAgent)
	putTrimmed(out, "originator", opts.Originator)
	putTrimmed(out, "installation_id", opts.InstallationID)
	putTrimmed(out, "account_api_key", reauthKey)
	if opts.PinUserAgentVersion != nil {
		out["pin_user_agent_version"] = *opts.PinUserAgentVersion
	}
	if remoteID > 0 {
		out["account_id"] = remoteID
	}
	if opts.ClearClientIdentity {
		out["clear_client_identity"] = true
	}
	return out, autoResolved, nil
}

func putTrimmed(m map[string]any, key, val string) {
	if v := strings.TrimSpace(val); v != "" {
		m[key] = v
	}
}

func (s *Service) fetchHubJSON(ctx context.Context, method, urlStr, bearer string, payload any) (*pluginv1.ExecutionHTTPResponse, error) {
	return s.sendHubJSONHeaders(ctx, method, urlStr, bearer, nil, payload, false)
}

func (s *Service) sendHubJSON(
	ctx context.Context,
	method, urlStr, bearer string,
	payload any,
	background bool,
) (*pluginv1.ExecutionHTTPResponse, error) {
	return sendHubJSONHeadersWithHost(ctx, s.host(), method, urlStr, bearer, nil, payload, background)
}

func sendHubJSONWithHost(
	ctx context.Context,
	h pluginsdk.Host,
	method, urlStr, bearer string,
	payload any,
	background bool,
) (*pluginv1.ExecutionHTTPResponse, error) {
	return sendHubJSONHeadersWithHost(ctx, h, method, urlStr, bearer, nil, payload, background)
}

func unwrapHubData(body []byte) gjson.Result {
	if !gjson.ValidBytes(body) {
		return gjson.Result{}
	}
	root := gjson.ParseBytes(body)
	if d := root.Get("data"); d.IsObject() || d.IsArray() {
		return d
	}
	return root
}

func extractHubError(body []byte) (code, message string) {
	if !gjson.ValidBytes(body) {
		return "", ""
	}
	root := gjson.ParseBytes(body)
	if errObj := root.Get("error"); errObj.IsObject() {
		return strings.TrimSpace(errObj.Get("code").Str), strings.TrimSpace(errObj.Get("message").Str)
	}
	if errStr := root.Get("error"); errStr.Type == gjson.String {
		return "", strings.TrimSpace(errStr.Str)
	}
	return strings.TrimSpace(root.Get("code").Str), strings.TrimSpace(root.Get("message").Str)
}

// hubFailureText is what a failed answer says: its error message, else the start of
// its body. Pages split messages at " / ", so the JSON around one must not get in.
func hubFailureText(body []byte, secrets ...string) string {
	if _, msg := extractHubError(body); msg != "" {
		return RedactSecrets(msg, secrets...)
	}
	return snippetText(string(body), secrets...)
}

func mapHubHTTPFailure(r *pluginv1.ExecutionHTTPResponse, err error, secrets ...string) *pluginv1.HTTPResponse {
	if err != nil {
		msg := RedactSecrets(status.Convert(err).Message(), secrets...)
		if isPrivateUpstreamSSRFError(msg) {
			return privateUpstreamSSRFError()
		}
		return pluginsdk.Unavailable("cannot send request to Codex Hub / 无法向 Codex Hub 发送请求: " + msg)
	}
	st := r.GetStatus()
	if st == 0 {
		tErr := r.GetTransportError()
		if isPrivateUpstreamSSRFError(tErr) {
			return privateUpstreamSSRFError()
		}
		return upstreamError("hub_unreachable", "cannot reach Codex Hub / 无法连接 Codex Hub: "+snippetText(tErr, secrets...))
	}
	if st >= 200 && st <= 299 {
		return nil
	}
	code, msg := extractHubError(r.GetBody())
	msg = RedactSecrets(msg, secrets...)
	if st == http.StatusUnauthorized || st == http.StatusForbidden {
		if msg == "" {
			msg = fmt.Sprintf("Codex Hub rejected the API key (HTTP %d) / Codex Hub 拒绝了密钥（HTTP %d）", st, st)
		}
		return pluginsdk.ErrorResponse(http.StatusBadRequest, cmp.Or(code, "hub_auth_rejected"), msg)
	}
	if st >= 400 && st < 500 {
		if msg == "" {
			msg = fmt.Sprintf("Codex Hub refused the request (HTTP %d) / Codex Hub 拒绝了请求（HTTP %d）", st, st)
		}
		httpSt := int(st)
		if httpSt != http.StatusNotFound && httpSt != http.StatusConflict {
			httpSt = http.StatusBadRequest
		}
		return pluginsdk.ErrorResponse(httpSt, cmp.Or(code, "hub_rejected"), msg)
	}
	if msg == "" {
		msg = snippetText(string(r.GetBody()), secrets...)
	}
	return upstreamError(cmp.Or(code, "upstream_error"), fmt.Sprintf("Codex Hub returned HTTP %d / Codex Hub 返回 HTTP %d: %s", st, st, msg))
}

func (s *Service) credentialsFromHubPayload(data gjson.Result, fallbackKey string) (Credentials, *pluginv1.HTTPResponse) {
	accObj := data.Get("account")
	if !accObj.IsObject() {
		accObj = data
	}
	key := cmp.Or(
		strings.TrimSpace(data.Get("account_api_key").Str),
		strings.TrimSpace(data.Get("api_key").Str),
		strings.TrimSpace(accObj.Get("account_api_key").Str),
		strings.TrimSpace(fallbackKey),
	)
	if key == "" {
		return Credentials{}, upstreamError("upstream_error", "Codex Hub response is missing account_api_key / Codex Hub 响应缺少 account_api_key")
	}
	return parseAccountViewCredentials(accObj, key, s.now()), nil
}

func parseAccountViewCredentials(accObj gjson.Result, key string, now time.Time) Credentials {
	var verifiedUnix int64
	if v := accObj.Get("subscription_verified_at"); v.Exists() && v.Type != gjson.Null {
		verifiedUnix, _ = parseFlexibleUnixSeconds(json.RawMessage(v.Raw))
	}
	if verifiedUnix <= 0 {
		verifiedUnix = now.Unix()
	}
	until := NormalizeSubscriptionTime(accObj.Get("subscription_active_until").Str)
	plan := codexprim.NormalizePlanType(accObj.Get("plan_type").Str)
	if plan == "" && until == "" {
		verifiedUnix = 0
	}
	var expMs int64
	for _, expField := range []string{"token_expires_at", "expires_at"} {
		if v := accObj.Get(expField); v.Exists() && v.Type != gjson.Null {
			if parsed, ok := parseFlexibleUnixMillis(json.RawMessage(v.Raw)); ok {
				expMs = parsed
				break
			}
		}
	}
	instID := strings.TrimSpace(accObj.Get("installation_id").Str)
	if b, ver, ok := codexprim.ParseUUIDBytes(instID); ok && ver == 4 {
		instID = codexprim.FormatUUID(b)
	}
	remoteID := cmp.Or(accObj.Get("account_id").Int(), accObj.Get("id").Int())
	return Credentials{
		AccountAPIKey:           key,
		RemoteAccountID:         max(remoteID, 0),
		Email:                   strings.TrimSpace(accObj.Get("email").Str),
		PlanType:                plan,
		ChatGPTAccountID:        strings.TrimSpace(accObj.Get("chatgpt_account_id").Str),
		ExpiresAt:               expMs,
		SubscriptionActiveUntil: until,
		SubscriptionVerifiedAt:  verifiedUnix,
		InstallationID:          instID,
		UserAgent:               strings.TrimSpace(accObj.Get("user_agent").Str),
		Originator:              strings.TrimSpace(accObj.Get("originator").Str),
		PinUserAgentVersion:     accObj.Get("pin_user_agent_version").Bool(),
	}
}

func hashAccountKey(rawKey string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawKey)))
	return hex.EncodeToString(sum[:])
}
