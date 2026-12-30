package account

import (
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	codeSpendLimit        = "spend_limit_reached"
	codeInsufficientQuota = "insufficient_quota"
	codeUsageNotIncluded  = "usage_not_included"
	codeForbidden         = "forbidden"
	codeStrongSession     = "daybreak_red_strong_session_required"
	codeWorkspaceDenied   = "codex_workspace_access_denied"
	codeWorkspaceInvalid  = "invalid_workspace_selected"

	// refusedDisable is how long an account stays disabled that OpenAI refuses until its owner
	// does something about it.
	refusedDisable = 30 * 24 * time.Hour

	spendLimitReason = "Codex spend limit reached"
	quotaLimitReason = "Codex quota or plan limit reached"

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
	codeForbidden: {
		When:     classify.Status(http.StatusForbidden),
		Effect:   classify.Disable,
		NoDetail: true,
		Reason:   "upstream rejected account credential permission / 上游拒绝了账号凭证权限: upstream %d",
	},
	codeStrongSession:    accountDisableRule("re-login required (passkey/SSO strong session) / 需要重新登录（passkey/SSO 强会话）"),
	codeWorkspaceDenied:  accountDisableRule("workspace has no Codex access / 账号所在工作区无 Codex 权限"),
	codeWorkspaceInvalid: accountDisableRule("invalid workspace selected / 账号选择的工作区无效"),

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

// refusedState disables an account for one of the forbiddenRules that only its owner can settle:
// the core turns ACCOUNT_EFFECT_DISABLE alone into a cooldown of a minute.
func refusedState(rule classify.Rule, reason string) *pluginv1.AccountAutomaticState {
	if rule.Effect != classify.Disable {
		return nil
	}
	return &pluginv1.AccountAutomaticState{
		Action:  pluginv1.AccountAutomaticState_ACTION_DISABLE,
		Reason:  AccountRefusedReason + ": " + reason,
		Release: &pluginv1.AccountAutomaticState_DurationSeconds{DurationSeconds: int64(refusedDisable / time.Second)},
	}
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

// forbiddenRule resolves HTTP 403 error codes from body or x-error-json header.
// Per codex-rs/codex-api/src/api_bridge.rs:362-363, request_authorization_denied
// returns to the client ONLY when present in the response body (e.Code != "");
// when present only in x-error-json, it fails over across accounts.
func forbiddenRule(in *pluginv1.ClassifyErrorRequest, e subhubclient.StandardError) (rule classify.Rule, code string, ok bool) {
	if in.GetStatus() != http.StatusForbidden {
		return rule, "", false
	}
	fromBody := e.Code != ""
	code = e.Code
	if !fromBody {
		if raw, decoded := headerErrorJSON(in); decoded {
			code = subhubclient.ParseStandardError(raw).Code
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
func modelNotFoundRule(in *pluginv1.ClassifyErrorRequest, e subhubclient.StandardError) (classify.Rule, bool) {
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
		if subhubclient.LookupPartialString(in.GetBodyPrefix(), "subreason") == "model_not_in_accessible_catalog" {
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
	e subhubclient.StandardError,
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
	if t, s, ok := parseBodyReset(e, now); ok {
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
	resp := codexPolicy.With(rule).Classify(now, in)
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

// parseBodyReset is when the limit ends that e reports. e has what came of a body cut short.
func parseBodyReset(e subhubclient.StandardError, now time.Time) (time.Time, string, bool) {
	if t := time.Unix(e.ResetsAt, 0); t.After(now) && !t.After(now.Add(maxBodyReset)) {
		return t, "resets_at", true
	}
	if t, ok := deltaSecondsFutureTime(e.ResetsInSeconds, now); ok {
		return t, "resets_in_seconds", true
	}
	return time.Time{}, "", false
}
