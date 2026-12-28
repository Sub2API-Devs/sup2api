package account

import (
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
)

const (
	codeSpendLimit        = "spend_limit_reached"
	codeInsufficientQuota = "insufficient_quota"
	codeUsageNotIncluded  = "usage_not_included"
	codeStrongSession     = "daybreak_red_strong_session_required"

	spendLimitReason   = "Codex spend limit reached"
	quotaLimitReason   = "Codex quota or plan limit reached"
	AuthRejectedReason = "Codex OAuth token expired or revoked"

	usageLimitDefault = time.Hour
	spendLimitDefault = 24 * time.Hour
	maxBodyReset      = 366 * 24 * time.Hour
	maxLimitDisable   = 365 * 24 * time.Hour

	errorJSONHeader = "x-error-json"
)

var terminalQuota429Codes = map[string]bool{
	codeInsufficientQuota:               true,
	"credit_balance_exhausted":          true,
	"organization_usage_limit_exceeded": true,
	"api_key_spend_limit_exceeded":      true,
	"project_spend_limit_exceeded":      true,
	"organization_spend_limit_exceeded": true,
}

var requestRefusedRule = classify.Rule{
	When:   classify.Status(http.StatusForbidden),
	Return: true,
	Reason: "upstream refused the request (%d), not the account",
}

var forbiddenRules = map[string]classify.Rule{
	codeStrongSession:               accountDisableRule("re-login required (passkey/SSO strong session) / 需要重新登录（passkey/SSO 强会话）"),
	"codex_workspace_access_denied": accountDisableRule("workspace has no Codex access / 账号所在工作区无 Codex 权限"),
	"invalid_workspace_selected":    accountDisableRule("invalid workspace selected / 账号选择的工作区无效"),

	"unsupported_country_region_territory": accountFailoverRule("egress region not supported / 出口地区不受支持，请检查账号代理"),
	"access_program_not_enabled": {
		When:   classify.Status(http.StatusForbidden),
		Reason: "access program not enabled for this account / 账号未开通请求的访问计划 (%d)",
	},
	"model_not_found": {
		When:   classify.Status(http.StatusForbidden),
		Reason: "model not available to this account / 账号无权使用该模型 (%d)",
	},

	"request_authorization_denied":  requestRefusedRule,
	"misalignment_policy_violation": requestRefusedRule,
	"inference_hook_denied":         requestRefusedRule,
	"cyber_policy":                  requestRefusedRule,
	"bio_policy":                    requestRefusedRule,
	"content_policy_violation":      requestRefusedRule,
	"invalid_prompt":                requestRefusedRule,
	"invalid_access_program":        requestRefusedRule,
	"unsupported_access_program":    requestRefusedRule,
}

func accountFailoverRule(why string) classify.Rule {
	return classify.Rule{When: classify.Status(http.StatusForbidden), Reason: why + ": upstream %d"}
}

func accountDisableRule(why string) classify.Rule {
	return classify.Rule{When: classify.Status(http.StatusForbidden), Effect: classify.Disable, Reason: why + ": upstream %d"}
}

func decodeBase64ErrorJSON(val string) ([]byte, bool) {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return nil, false
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if raw, err := enc.DecodeString(trimmed); err == nil && len(raw) > 0 {
			return raw, true
		}
	}
	return nil, false
}

// hubSpecificRule maps codex-hub control-plane and transport error codes so
// deleted, rotated, disabled, or mis-scoped Hub keys fail over cleanly across
// healthy accounts without leaking raw 404/401/403 or hammering disabled keys.
func hubSpecificRule(in *pluginv1.ClassifyErrorRequest, e classify.Error) (rule classify.Rule, code string, ok bool) {
	code = e.Code
	if code == "" && in.GetStatus() == http.StatusForbidden {
		if raw, decoded := decodeBase64ErrorJSON(codexprim.LookupHeaderCI(in.GetHeaders(), errorJSONHeader)); decoded {
			code = parseUpstreamError(raw).Code
		}
	}
	switch in.GetStatus() {
	case http.StatusNotFound:
		if code == "account_not_found" {
			return classify.Rule{
				When:     classify.Status(http.StatusNotFound),
				Effect:   classify.Disable,
				NoDetail: true,
				Reason:   "upstream account credential not found; re-authorize or disable account / 上游账号凭证不存在，请重新授权或停用账号: upstream %d",
			}, code, true
		}
	case http.StatusUnauthorized:
		switch code {
		case "invalid_api_key":
			return classify.Rule{
				When:     classify.Status(http.StatusUnauthorized),
				Effect:   classify.Disable,
				NoDetail: true,
				Reason:   "upstream rejected account credential; re-authorize account / 上游拒绝了账号凭证，请重新授权: upstream %d",
			}, code, true
		case "upstream_auth_rejected":
			return classify.Rule{
				When:   classify.Status(http.StatusUnauthorized),
				Effect: classify.Disable,
				Reason: AuthRejectedReason,
			}, code, true
		}
	case http.StatusConflict:
		if code == "auth_rejected" || code == "upstream_auth_rejected" {
			return classify.Rule{
				When:   classify.Status(http.StatusConflict),
				Effect: classify.Disable,
				Reason: AuthRejectedReason,
			}, code, true
		}
	case http.StatusForbidden:
		switch code {
		case "account_disabled":
			return classify.Rule{
				When:     classify.Status(http.StatusForbidden),
				Effect:   classify.Cooldown,
				Cooldown: authCooldown,
				NoDetail: true,
				Reason:   "upstream account is disabled / 上游账号已停用: upstream %d",
			}, code, true
		case "account_key_required", "cross_account_denied", "forbidden":
			return classify.Rule{
				When:     classify.Status(http.StatusForbidden),
				Effect:   classify.Disable,
				NoDetail: true,
				Reason:   "upstream rejected account credential permission / 上游拒绝了账号凭证权限: upstream %d",
			}, code, true
		}
	case http.StatusServiceUnavailable:
		if code == "local_bridge_unavailable" || code == "upstream_refresh_transient" {
			return classify.Rule{
				When:     classify.Status(http.StatusServiceUnavailable),
				Effect:   classify.Cooldown,
				Cooldown: serverErrorCooldown,
				NoDetail: true,
				Reason:   "upstream transient transport or refresh error / 上游传输或刷新暂时不可用 (%d)",
			}, code, true
		}
	}
	return classify.Rule{}, "", false
}

func sanitizeHubClassifyResponse(resp *pluginv1.ClassifyErrorResponse, code string) {
	if resp == nil {
		return
	}
	switch code {
	case "account_not_found", "invalid_api_key", "account_disabled", "account_key_required", "cross_account_denied", "forbidden":
		resp.ClientMessage = "upstream account temporarily unavailable"
	case "local_bridge_unavailable", "upstream_refresh_transient":
		resp.ClientMessage = "upstream service temporarily unavailable"
	default:
		lower := strings.ToLower(resp.ClientMessage)
		if strings.Contains(lower, "codex-hub") || strings.Contains(lower, "codex hub") || strings.Contains(lower, "cxh_") {
			resp.ClientMessage = "upstream request failed"
		}
	}
}

// forbiddenRule resolves HTTP 403 error codes from body or x-error-json header.
// Per codex-rs/codex-api/src/api_bridge.rs:362-363, request_authorization_denied
// returns to the client ONLY when present in the response body (e.Code != "");
// when present only in x-error-json, it fails over across accounts.
func forbiddenRule(in *pluginv1.ClassifyErrorRequest, e classify.Error) (rule classify.Rule, code string, ok bool) {
	if in.GetStatus() != http.StatusForbidden {
		return rule, "", false
	}
	fromBody := e.Code != ""
	code = e.Code
	if !fromBody {
		if raw, decoded := decodeBase64ErrorJSON(codexprim.LookupHeaderCI(in.GetHeaders(), errorJSONHeader)); decoded {
			code = parseUpstreamError(raw).Code
		}
	}
	if code == "request_authorization_denied" && !fromBody {
		return classify.Rule{
			When:   classify.Status(http.StatusForbidden),
			Reason: "request authorization denied on this account / 账号请求授权被拒绝 (%d)",
		}, code, true
	}
	rule, ok = forbiddenRules[code]
	return rule, code, ok
}

// modelNotFoundRule fails over on HTTP 404 model_not_found and HTTP 400
// model_not_found with error.subreason == "model_not_in_accessible_catalog".
func modelNotFoundRule(in *pluginv1.ClassifyErrorRequest, e classify.Error) (classify.Rule, bool) {
	if e.Code != "model_not_found" {
		return classify.Rule{}, false
	}
	switch in.GetStatus() {
	case http.StatusNotFound:
		return classify.Rule{
			When:   classify.Status(http.StatusNotFound),
			Reason: "model not available to this account / 账号无权使用该模型 (%d)",
		}, true
	case http.StatusBadRequest:
		if strings.TrimSpace(gjson.GetBytes(in.GetBodyPrefix(), "error.subreason").String()) == "model_not_in_accessible_catalog" {
			return classify.Rule{
				When:   classify.Status(http.StatusBadRequest),
				Reason: "model not in accessible catalog for this account / 该模型不在账号可用目录中 (%d)",
			}, true
		}
	}
	return classify.Rule{}, false
}

type rateLimitWindow struct {
	reason string
	until  time.Time
	src    string
}

func terminalLimit(
	in *pluginv1.ClassifyErrorRequest,
	e classify.Error,
	quotaHeaders []manifest.QuotaHeader,
	now time.Time,
) (rateLimitWindow, bool) {
	if in.GetStatus() != http.StatusTooManyRequests {
		return rateLimitWindow{}, false
	}
	l := rateLimitWindow{reason: UsageLimitReason, until: now.Add(usageLimitDefault), src: "default"}
	creditsOrSpendCap := false
	switch {
	case e.Code == codeSpendLimit:
		l.reason, l.until, creditsOrSpendCap = spendLimitReason, now.Add(spendLimitDefault), true
	case e.Type == codeInsufficientQuota || terminalQuota429Codes[e.Code]:
		l.reason, l.until, creditsOrSpendCap = quotaLimitReason, now.Add(spendLimitDefault), true
	case e.Type == codeUsageNotIncluded || e.Code == codeUsageNotIncluded:
		l.reason, l.until = quotaLimitReason, now.Add(spendLimitDefault)
	case e.Type == codeCodexUsageLimit || e.Code == codeCodexUsageLimit:
	default:
		return rateLimitWindow{}, false
	}
	if t, s, ok := parseBodyReset(in.GetBodyPrefix(), now); ok {
		l.until, l.src = t, s
	}
	if t, ok := UsedUpUntil(quotaHeaders, in, now); ok {
		if creditsOrSpendCap {
			if l.src == "default" || t.Before(l.until) {
				l.until, l.src = t, "x-codex window reset"
			}
		} else if l.src == "default" || t.After(l.until) {
			l.until, l.src = t, "x-codex window reset"
		}
	}
	return l, true
}

func classifyLimit(in *pluginv1.ClassifyErrorRequest, l rateLimitWindow, now time.Time) *pluginv1.ClassifyErrorResponse {
	rule := classify.Rule{
		When:   classify.Status(http.StatusTooManyRequests),
		Effect: classify.Cooldown,
		Reason: l.reason,
		Until:  func(*classify.Input) (time.Time, string, bool) { return l.until, l.src, true },
	}
	resp := basePolicy.With(rule).Classify(now, in)
	cooldown := time.Unix(resp.GetCooldownUntilUnix(), 0)
	release := l.until
	if hi := now.Add(maxLimitDisable); release.After(hi) {
		release = hi
	}
	if release.Before(cooldown) {
		release = cooldown
	}
	if release.Unix() != cooldown.Unix() {
		resp.Reason = strings.Replace(resp.GetReason(), cooldown.UTC().Format(time.RFC3339), release.UTC().Format(time.RFC3339), 1)
	}
	resp.AutomaticState = &pluginv1.AccountAutomaticState{
		Action:  pluginv1.AccountAutomaticState_ACTION_DISABLE,
		Reason:  resp.GetReason(),
		Release: &pluginv1.AccountAutomaticState_UntilUnix{UntilUnix: release.Unix()},
	}
	return resp
}

func parseBodyReset(body []byte, now time.Time) (time.Time, string, bool) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return time.Time{}, "", false
	}
	e := gjson.GetBytes(body, "error")
	if !e.IsObject() {
		e = gjson.GetBytes(body, "response.error")
	}
	if v := e.Get("resets_at"); v.Type == gjson.Number {
		if t := time.Unix(v.Int(), 0); t.After(now) && !t.After(now.Add(maxBodyReset)) {
			return t, "resets_at", true
		}
	}
	if v := e.Get("resets_in_seconds"); v.Type == gjson.Number {
		if s := v.Float(); s > 0 && s <= maxBodyReset.Seconds() {
			return now.Add(time.Duration(s * float64(time.Second))), "resets_in_seconds", true
		}
	}
	return time.Time{}, "", false
}
