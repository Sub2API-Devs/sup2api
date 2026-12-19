package codex

import (
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
)

// Terminal 429s and 403s (docs/PLUGIN-CODEX.md §46). The official client
// never retries them on the same session (codex-rs rust-v0.178.0
// codex-api/src/api_bridge.rs, PR #66999 and #67964). The owner's
// decision: a 429 is the plugin's to act on, a 403 the core's. A usage limit
// or spend cap 429 (and a 429 showing a used-up window) moves the request to
// another account and disables this one until its reset (automatic_state
// DISABLE with a release time, which the core applies with or without a
// failure policy, CONTRACTS §69), with a cooldown to the same time where it
// may not be disabled. A 403 is only classified: an account-level one moves
// the request to another account, a request-level one goes back to the
// client; neither cools down nor disables, as what an account's own
// problems do to it is the core's automatic disable rules and failure
// policy (CONTRACTS §42, §69).
const (
	// codeSpendLimit is the error code of a workspace spend cap: a 429 whose
	// error type is usage_limit_reached (GatewaySpendLimitExceeded).
	codeSpendLimit = "spend_limit_reached"
	// codeStrongSession is the error code of a 403 asking for a stronger
	// sign-in (passkey or SSO) for the requested access program.
	codeStrongSession = "daybreak_red_strong_session_required"

	// spendLimitReason is the reason of a spend cap. It does not start with
	// usageLimitReason: a usage query under the limits or an official reset
	// (liftUsageLimit) proves nothing about the cap and leaves it.
	spendLimitReason = "Codex spend limit reached"

	// usageLimitDefault is how long a usage_limit_reached without a reset
	// time (no future resets_at or resets_in_seconds in the body, no used-up
	// window in the headers) cools the account down. The shortest Codex
	// usage window is 5 hours; an hour lets a recovered account back soon,
	// and an account still out of usage costs one failed-over attempt an
	// hour.
	usageLimitDefault = time.Hour
	// spendLimitDefault is the same for a spend cap without a reset time. A
	// cap is the workspace administrator's (daily to monthly budgets) and
	// ends when they raise it, never within minutes: a day keeps the account
	// from costing every request a failed-over attempt, and still picks a
	// raised cap up the next day. An administrator who raised it resets the
	// account's status at once from the console.
	spendLimitDefault = 24 * time.Hour
	// maxBodyReset bounds a believable reset time in an error body (the
	// core's longest automatic disable); a later one (a millisecond value, a
	// bogus date) is ignored.
	maxBodyReset = 366 * 24 * time.Hour
	// maxLimitDisable bounds the automatic disable of a usage limit or spend
	// cap. The core takes a release time up to 366 days ahead of its own
	// clock; a day less leaves room for clock skew. The disable lasts to the
	// reset itself, not the 7 days a cooldown is clamped to
	// (classify.MaxCooldown): an account whose reset is further away would
	// otherwise come back only to fail one more request.
	maxLimitDisable = 365 * 24 * time.Hour
)

// errorJSONHeader carries the error as base64 JSON on some 403s; codex-rs
// reads its error.code when the body has none.
const errorJSONHeader = "x-error-json"

// forbiddenRules map the 403 codes codex-rs knows (rust-v0.178.0 and main:
// api_bridge.rs, error.rs parse_terminal_provider_error) and the OpenAI
// region refusal to what they mean. A 403 of another code is the base
// policy's (another account); a CDN / WAF page is EdgeBlock's.
var forbiddenRules = map[string]classify.Rule{
	// The account's sign-in is too weak for the requested access program
	// (StrongSessionRequired): an administrator signs it in again.
	codeStrongSession: accountFix("re-login required (passkey/SSO strong session) / 需要重新登录（passkey/SSO 强会话）"),
	// The account's workspace may not use Codex, or the selected workspace
	// is wrong (WorkspaceAccessDenied).
	"codex_workspace_access_denied": accountFix("workspace has no Codex access / 账号所在工作区无 Codex 权限"),
	"invalid_workspace_selected":    accountFix("invalid workspace selected / 账号选择的工作区无效"),
	// The OpenAI API's refusal of the egress country (not in codex-rs): the
	// account's proxy is in an unsupported region.
	"unsupported_country_region_territory": accountFix("egress region not supported / 出口地区不受支持，请检查账号代理"),
	// The account may not serve this request, others may: another account.
	"access_program_not_enabled": {When: classify.Status(http.StatusForbidden),
		Reason: "access program not enabled for this account / 账号未开通请求的访问计划 (%d)"},
	"model_not_found": {When: classify.Status(http.StatusForbidden),
		Reason: "model not available to this account / 账号无权使用该模型 (%d)"},
	// The request itself was refused: back to the client as is.
	"request_authorization_denied":  requestRefused,
	"misalignment_policy_violation": requestRefused,
	"inference_hook_denied":         requestRefused,
	"cyber_policy":                  requestRefused,
	"bio_policy":                    requestRefused,
	"content_policy_violation":      requestRefused,
	"invalid_prompt":                requestRefused,
	"invalid_access_program":        requestRefused,
	"unsupported_access_program":    requestRefused,
}

// requestRefused returns a 403 the request caused to the client.
var requestRefused = classify.Rule{When: classify.Status(http.StatusForbidden), Return: true,
	Reason: "upstream refused the request (%d), not the account"}

// accountFix is the rule of a 403 an administrator has to fix on the
// account: another account, the reason says what to fix. No account effect.
func accountFix(why string) classify.Rule {
	return classify.Rule{When: classify.Status(http.StatusForbidden), Reason: why + ": upstream %d"}
}

// forbiddenRule returns the rule of a 403 of a known code, in the body
// (error.code, detail.code) or in the x-error-json header; ok is false for
// any other answer.
func forbiddenRule(in *pluginv1.ClassifyErrorRequest, e classify.Error) (rule classify.Rule, code string, ok bool) {
	if in.GetStatus() != http.StatusForbidden {
		return rule, "", false
	}
	code = e.Code
	if code == "" {
		if raw, err := base64.StdEncoding.DecodeString(in.GetHeaders()[errorJSONHeader]); err == nil {
			code = gjson.GetBytes(raw, "error.code").String()
		}
	}
	rule, ok = forbiddenRules[code]
	return rule, code, ok
}

// limit is a used-up usage limit or spend cap: its reason and its reset
// (src names where the time came from).
type limit struct {
	reason string
	until  time.Time
	src    string
}

// terminalLimit reads a usage limit or spend cap 429 (ok false for any other
// answer): the reset is the later of the body's (resets_at, else
// resets_in_seconds) and the headers' (a used-up window), else the default.
func (p *Plugin) terminalLimit(in *pluginv1.ClassifyErrorRequest, e classify.Error, now time.Time) (limit, bool) {
	if in.GetStatus() != http.StatusTooManyRequests {
		return limit{}, false
	}
	l := limit{reason: usageLimitReason, until: now.Add(usageLimitDefault), src: "default"}
	switch {
	case e.Code == codeSpendLimit:
		l.reason, l.until = spendLimitReason, now.Add(spendLimitDefault)
	case e.Type != codeCodexUsageLimit && e.Code != codeCodexUsageLimit:
		return limit{}, false
	}
	if t, s, ok := bodyReset(in.GetBodyPrefix(), now); ok {
		l.until, l.src = t, s
	}
	if t, ok := p.usedUpUntil(in, now); ok && (l.src == "default" || t.After(l.until)) {
		l.until, l.src = t, "x-codex window reset"
	}
	return l, true
}

// classifyLimit fails the request over and disables the account until the
// reset of l (at most maxLimitDisable ahead), with a cooldown to that time
// (clamped to classify.MaxCooldown) where it may not be disabled. The
// reason names the release time of the disable.
func classifyLimit(in *pluginv1.ClassifyErrorRequest, l limit, now time.Time) *pluginv1.ClassifyErrorResponse {
	rule := classify.Rule{When: classify.Status(http.StatusTooManyRequests), Effect: classify.Cooldown, Reason: l.reason,
		Until: func(*classify.Input) (time.Time, string, bool) { return l.until, l.src, true }}
	resp := policy.With(rule).Classify(now, in)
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

// bodyReset reads the reset time of a usage limit error body: error.resets_at
// (Unix seconds, what codex-rs reads), else error.resets_in_seconds (the
// backend sends both). A time not after now, or more than maxBodyReset
// ahead, is not believable and ignored.
func bodyReset(body []byte, now time.Time) (time.Time, string, bool) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return time.Time{}, "", false
	}
	e := gjson.GetBytes(body, "error")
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
