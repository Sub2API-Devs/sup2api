package account

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// HubResetCreditsPath and HubResetConsumePath are per-account codex-hub reset endpoints (Bearer cxh_ak_...).
	HubResetCreditsPath = "/api/v1/account/reset-credits"
	HubResetConsumePath = HubResetCreditsPath + "/consume"

	// HubOAuthCodexStartPath, HubOAuthCodexExchangePath, HubOAuthDeviceStartPath, and
	// HubOAuthDevicePollPath are admin codex-hub endpoints (Bearer cxh_adm_...).
	HubOAuthCodexStartPath    = "/api/v1/oauth/codex/start"
	HubOAuthCodexExchangePath = "/api/v1/oauth/codex/exchange"
	HubOAuthDeviceStartPath   = "/api/v1/oauth/device/start"
	HubOAuthDevicePollPath    = "/api/v1/oauth/device/poll"
)

// HubAuthOptions holds common metadata forwarded to codex-hub OAuth and device-code endpoints.
type HubAuthOptions struct {
	subhubclient.AuthTarget
	Name                string `json:"name,omitempty"`
	UserAgent           string `json:"user_agent,omitempty"`
	Originator          string `json:"originator,omitempty"`
	PinUserAgentVersion *bool  `json:"pin_user_agent_version,omitempty"`
	InstallationID      string `json:"installation_id,omitempty"`
	ClearClientIdentity bool   `json:"clear_client_identity,omitempty"`
}

// beginAuth prepares a call that authorizes an account with payload and the identity of opts.
func (s *Service) beginAuth(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	opts HubAuthOptions,
	payload map[string]any,
	session subhubclient.AuthSession,
) (*subhubclient.AuthCall, *pluginv1.HTTPResponse) {
	for _, item := range []struct{ field, val string }{
		{"name", opts.Name},
		{"user_agent", opts.UserAgent},
		{"originator", opts.Originator},
		{"installation_id", opts.InstallationID},
	} {
		v := strings.TrimSpace(item.val)
		if !codexprim.IsValidHeaderValue(v) {
			return nil, pluginsdk.BadRequest(item.field, "pattern", item.field+" must not contain control characters / "+item.field+" 不能包含控制字符")
		}
		putTrimmed(payload, item.field, v)
	}
	if id := strings.TrimSpace(opts.InstallationID); id != "" && !codexprim.IsUUIDv4(id) {
		return nil, pluginsdk.BadRequest("installation_id", "pattern", "installation_id must be a valid UUID v4 / installation_id 必须是合法的 UUID v4")
	}
	if opts.PinUserAgentVersion != nil {
		payload["pin_user_agent_version"] = *opts.PinUserAgentVersion
	}
	if opts.ClearClientIdentity {
		payload["clear_client_identity"] = true
	}
	return s.auth.Begin(ctx, req, opts.AuthTarget, payload, session)
}

func putTrimmed(m map[string]any, key, val string) {
	if v := strings.TrimSpace(val); v != "" {
		m[key] = v
	}
}

// sendHub sends one JSON call to codex-hub.
func (s *Service) sendHub(ctx context.Context, r subhubclient.Request) (*pluginv1.ExecutionHTTPResponse, error) {
	return s.hub.Send(ctx, r)
}

func (s *Service) fetchHubJSON(ctx context.Context, method, urlStr, bearer string, payload any) (*pluginv1.ExecutionHTTPResponse, error) {
	return s.sendHub(ctx, subhubclient.Request{Method: method, URL: urlStr, Bearer: bearer, Payload: payload})
}

func hubSucceeded(r *pluginv1.ExecutionHTTPResponse, err error) bool {
	return err == nil && r.GetStatus() >= 200 && r.GetStatus() <= 299
}

// hubData is the data of a hub's answer; a zero Result when it is not JSON.
func hubData(body []byte) gjson.Result {
	return gjson.ParseBytes(subhubclient.UnwrapData(body))
}

// hubFailureText is what a failed answer says: its error message, else the start of
// its body. Pages split messages at " / ", so the JSON around one must not get in.
func hubFailureText(body []byte, secrets ...string) string {
	_, msg := subhubclient.ExtractError(body)
	return snippetText(cmp.Or(msg, string(body)), secrets...)
}

func hubFailure(r *pluginv1.ExecutionHTTPResponse, err error, secrets ...string) *pluginv1.HTTPResponse {
	return subhubclient.MapHTTPFailure(persona.HubIdentity, r, err, secrets...)
}

func describeHubFailure(r *pluginv1.ExecutionHTTPResponse, err error, secrets ...string) string {
	return subhubclient.DescribeFailure(persona.HubIdentity, r, err, secrets...)
}

func (s *Service) credentialsFromHubPayload(data gjson.Result) (Credentials, *pluginv1.HTTPResponse) {
	accObj := data.Get("account")
	if !accObj.IsObject() {
		accObj = data
	}
	key := cmp.Or(
		strings.TrimSpace(data.Get("account_api_key").Str),
		strings.TrimSpace(data.Get("api_key").Str),
		strings.TrimSpace(accObj.Get("account_api_key").Str),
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
