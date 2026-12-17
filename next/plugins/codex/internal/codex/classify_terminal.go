package codex

import (
	"encoding/base64"
	"net/http"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
)

// Terminal errors (docs/PLUGIN-CODEX.md §44). The official client never
// retries them on the same session (codex-rs rust-v0.178.0
// codex-api/src/api_bridge.rs, PR #66999 and #67964): another try on the
// same account gets the same answer, so the request moves to another account
// and this one is disabled (automatic_state DISABLE with a release time, the
// only disable the core applies under a failure policy, CONTRACTS §69).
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
	// reloginReason is the reason of an account that needs a new sign-in.
	reloginReason = "re-login required (passkey/SSO strong session) / 需要重新登录（passkey/SSO 强会话）: upstream %d"

	// usageLimitDefault is how long a usage_limit_reached without a reset
	// time (no future resets_at or resets_in_seconds in the body, no used-up
	// window in the headers) keeps the account out. The shortest Codex usage
	// window is 5 hours; an hour lets a recovered account back soon, and an
	// account still out of usage costs one failed-over attempt an hour.
	usageLimitDefault = time.Hour
	// spendLimitDefault is the same for a spend cap without a reset time. A
	// cap is the workspace administrator's (daily to monthly budgets) and
	// ends when they raise it, never within minutes: a day keeps the account
	// from costing every request a failed-over attempt, and still picks a
	// raised cap up the next day. An administrator who raised it resets the
	// account's status at once from the console.
	spendLimitDefault = 24 * time.Hour
	// reloginDisable keeps an account that needs a new sign-in out until an
	// administrator signs it in again: the core does not apply a disable
	// without a release time under a failure policy, and refuses one more
	// than 366 days ahead (of its own clock: a day less leaves room for
	// clock skew).
	reloginDisable = 365 * 24 * time.Hour
	// reloginCooldown is the cooldown when the account may not be disabled
	// (its auto-disable or the global switch is off): a new sign-in never
	// comes by itself, so an hour, not authCooldown.
	reloginCooldown = time.Hour
	// maxBodyReset bounds a believable reset time in an error body (the
	// core's longest automatic disable); a later one is ignored.
	maxBodyReset = 366 * 24 * time.Hour
)

// errorJSONHeader carries the error as base64 JSON on some 403s; codex-rs
// reads its error.code when the body has none.
const errorJSONHeader = "x-error-json"

// terminalRule returns the rule for a usage limit or spend cap 429 (ok false
// for any other answer): the account is out until the latest reset the body
// (resets_at, resets_in_seconds) or the headers (a used-up window) name, else
// for the default.
func (p *Plugin) terminalRule(in *pluginv1.ClassifyErrorRequest, e classify.Error, now time.Time) (classify.Rule, bool) {
	if in.GetStatus() != http.StatusTooManyRequests {
		return classify.Rule{}, false
	}
	reason, def := usageLimitReason, usageLimitDefault
	switch {
	case e.Code == codeSpendLimit:
		reason, def = spendLimitReason, spendLimitDefault
	case e.Type != codeCodexUsageLimit && e.Code != codeCodexUsageLimit:
		return classify.Rule{}, false
	}
	until, src := now.Add(def), "default"
	if t, s, ok := bodyReset(in.GetBodyPrefix(), now); ok {
		until, src = t, s
	}
	if t, ok := p.usedUpUntil(in, now); ok && (src == "default" || t.After(until)) {
		until, src = t, "x-codex window reset"
	}
	return limitRule(reason, until, src), true
}

// limitRule takes an account out until until (src names where it came
// from); the request moves to another account.
func limitRule(reason string, until time.Time, src string) classify.Rule {
	return classify.Rule{When: classify.Status(http.StatusTooManyRequests), Effect: classify.Cooldown, Reason: reason,
		Until: func(*classify.Input) (time.Time, string, bool) { return until, src, true }}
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

// needsRelogin reports a 403 daybreak_red_strong_session_required, its code
// in the body (error.code, detail.code) or in the x-error-json header.
func needsRelogin(in *pluginv1.ClassifyErrorRequest, e classify.Error) bool {
	if in.GetStatus() != http.StatusForbidden {
		return false
	}
	if e.Code == codeStrongSession {
		return true
	}
	raw, err := base64.StdEncoding.DecodeString(in.GetHeaders()[errorJSONHeader])
	return err == nil && gjson.GetBytes(raw, "error.code").String() == codeStrongSession
}

// relogin classifies a 403 asking for a stronger sign-in: another account,
// and this one disabled until an administrator signs it in again (the
// longest disable the core takes; reset the status after the new sign-in,
// docs/PLUGIN-CODEX.md §44).
func relogin(in *pluginv1.ClassifyErrorRequest, now time.Time) *pluginv1.ClassifyErrorResponse {
	resp := policy.With(classify.Rule{When: classify.Status(http.StatusForbidden), Effect: classify.Cooldown,
		Cooldown: reloginCooldown, Reason: reloginReason}).Classify(now, in)
	resp.AutomaticState = disableUntil(resp.GetReason(), now.Add(reloginDisable).Unix())
	resp.ClientErrorCode = codeStrongSession
	return resp
}

// disableUntil is the automatic disable of a terminal error until untilUnix.
func disableUntil(reason string, untilUnix int64) *pluginv1.AccountAutomaticState {
	return &pluginv1.AccountAutomaticState{
		Action:  pluginv1.AccountAutomaticState_ACTION_DISABLE,
		Reason:  reason,
		Release: &pluginv1.AccountAutomaticState_UntilUnix{UntilUnix: untilUnix},
	}
}
