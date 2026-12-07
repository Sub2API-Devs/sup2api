package grokbuild

import (
	"cmp"
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const (
	authCooldown = 5 * time.Minute
	// billingCooldown holds a used-up account whose period end is unknown.
	billingCooldown     = 15 * time.Minute
	serverErrorCooldown = 10 * time.Second
)

var (
	clientErrorCodeRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)
	wkeTagRe          = regexp.MustCompile(`\[WKE=([A-Za-z0-9._:-]+)\]`)
)

// errorPolicy aligns with official xai-org/grok-build (xai-grok-sampling-types):
//   - 401 indicates rejected credentials (cooled down while token refresh runs).
//   - 402, a 403 spending-limit block such as `personal-team-blocked:spending-limit`
//     and a 429 out of credits are a used-up account (usageLimitRule): held until
//     the billing period ends, see ClassifyError.
//   - 403 on xAI otherwise distinguishes explicit account suspension (disable)
//     and per-request content-safety / ZDR / policy blocks (return to client, no disable).
//   - 426 indicates an outdated x-grok-client-version rejected by cli-chat-proxy.
//   - Any other 429 is a transient rate limit (honoring Retry-After headers when
//     present).
var errorPolicy = classify.Policy{
	Parse:     parseUpstreamError,
	ErrorType: upstreamErrorType,
	Detail:    classify.DetailCodeMessage,
	Rules: []classify.Rule{
		classify.EdgeBlock(),
		{
			When:     classify.Status(http.StatusUnauthorized),
			Effect:   classify.Cooldown,
			Cooldown: authCooldown,
			Reason:   "upstream rejected Grok credentials (%d); refresh token or re-authorize",
		},
		usageLimitRule(),
		{
			When:   classify.All(classify.Status(http.StatusForbidden), isAccountDisabled403),
			Effect: classify.Disable,
			Reason: "upstream disabled Grok account (%d)",
		},
		{
			When:   classify.Status(http.StatusForbidden),
			Return: true,
			Effect: classify.None,
			Reason: "upstream refused request under Grok policy (%d)",
		},
		{
			When:     classify.Status(http.StatusUpgradeRequired),
			Effect:   classify.Cooldown,
			Cooldown: authCooldown,
			Reason:   "Grok client version rejected (%d); update client_version in settings",
		},
		classify.RateLimit(classify.RetryAfter),
		classify.ServerErrors(serverErrorCooldown),
	},
}

// isUsageLimited reports a used-up account: 402, a 403 spending-limit block
// (not a suspension) and a 429 out of credits.
func isUsageLimited(in *classify.Input) bool {
	switch in.Status {
	case http.StatusPaymentRequired:
		return true
	case http.StatusForbidden:
		return !isAccountDisabled403(in) && isBillingExhausted(in)
	case http.StatusTooManyRequests:
		return isBillingExhausted(in)
	}
	return false
}

// usageLimitRule is the hold of a used-up account whose period end is
// unknown: billingCooldown, then a real request tries it again.
func usageLimitRule() classify.Rule {
	return classify.Rule{When: isUsageLimited, Effect: classify.Cooldown, Cooldown: billingCooldown,
		Reason: usageLimitReason + " (%d); billing period end unknown, retrying in 15m"}
}

// usageLimitUntilRule holds a used-up account until the end of its billing
// period (src names where the time came from).
func usageLimitUntilRule(now, until time.Time, src string) classify.Rule {
	return classify.Rule{When: isUsageLimited, Effect: classify.Cooldown, Cooldown: until.Sub(now),
		Reason: usageLimitReason + " until " + until.UTC().Format(time.RFC3339) + " (" + src + ", %d)"}
}

// ClassifyError implements pluginsdk.Platform.
//
// A used-up account (isUsageLimited) is held until its billing period ends:
// automatic_state DISABLE with that release time, which the core applies with
// or without a published failure policy and undoes by itself then (CONTRACTS
// §69), and a cooldown to the same time where the account may not be
// disabled. The end comes from the error body (usageLimitUntil), else from
// the last credits query, else from Retry-After, else it is unknown and the
// hold is billingCooldown. A force refresh showing the credits back under 100 %
// lifts it (quota.go). Every such reason starts with usageLimitReason.
func (p *Plugin) ClassifyError(ctx context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	now := p.currentTime()
	e := parseUpstreamError(in.GetBodyPrefix())
	policy := errorPolicy
	var until time.Time
	if in.GetStatus() > 0 && isUsageLimited(&classify.Input{Status: int(in.GetStatus()), Error: e}) {
		var src string
		if until, src = p.usageLimitUntil(ctx, in, now); !until.IsZero() {
			policy = errorPolicy.With(usageLimitUntilRule(now, until, src))
		}
	}
	resp := policy.Classify(now, in)
	resp.Reason = cleanReason(resp.GetReason())
	if !until.IsZero() {
		resp.AutomaticState = &pluginv1.AccountAutomaticState{
			Action:  pluginv1.AccountAutomaticState_ACTION_DISABLE,
			Reason:  resp.GetReason(),
			Release: &pluginv1.AccountAutomaticState_UntilUnix{UntilUnix: until.Unix()},
		}
	}
	if clientErrorCodeRe.MatchString(e.Code) {
		resp.ClientErrorCode = e.Code
	}
	return resp, nil
}

// maxReasonBytes bounds a reason (the upstream code is not clipped by the
// policy's detail).
const maxReasonBytes = 1000

// cleanReason drops invalid UTF-8 from a reason and cuts it to
// maxReasonBytes on a rune boundary ("..." included).
func cleanReason(s string) string {
	return textutil.Clip(strings.ToValidUTF8(s, ""), maxReasonBytes-len("..."))
}

// resetFields are where an xAI error body may say when the limit resets.
var resetFields = []string{
	"error.reset_at", "error.resets_at", "error.resetAt", "error.resetsAt", "error.period_end", "error.periodEnd", "error.currentPeriod.end",
	"reset_at", "resets_at", "resetAt", "resetsAt", "period_end", "periodEnd", "currentPeriod.end",
}

// usageLimitUntil is when a used-up account may be used again, and where
// that came from: a reset in the error body, else the period end the last
// credits query saw (storedPeriodEnd), else the Retry-After (often short, so
// it never cuts a known period end). A time not ahead
// of now is ignored, one beyond maxUsageLimitHold is cut to it. Zero: unknown.
func (p *Plugin) usageLimitUntil(ctx context.Context, in *pluginv1.ClassifyErrorRequest, now time.Time) (time.Time, string) {
	until, src := time.Time{}, ""
	if body := in.GetBodyPrefix(); len(body) > 0 && gjson.ValidBytes(body) {
		for _, f := range resetFields {
			if t, ok := parseResetTime(gjson.GetBytes(body, f)); ok && t.After(now) {
				until, src = t, "error response"
				break
			}
		}
	}
	if until.IsZero() {
		if t, ok := p.storedPeriodEnd(ctx, in.GetAccount().GetId(), now); ok {
			until, src = t, "billing period end"
		}
	}
	// Retry-After is often short: only when the period end is unknown.
	if until.IsZero() {
		headers := make(map[string]string, len(in.GetHeaders()))
		for k, v := range in.GetHeaders() {
			headers[strings.ToLower(k)] = strings.TrimSpace(v)
		}
		if t, _, ok := classify.RetryAfter(&classify.Input{Now: now, Headers: headers}); ok && t.After(now) {
			until, src = t, "retry-after"
		}
	}
	if until.IsZero() {
		return until, ""
	}
	if hi := now.Add(maxUsageLimitHold); until.After(hi) {
		until = hi
	}
	return until.Truncate(time.Second), src
}

func isAccountDisabled403(in *classify.Input) bool {
	code := strings.ToLower(in.Error.Code)
	switch code {
	case "account_deactivated", "account_suspended", "account_disabled", "account_banned", "team_blocked", "organization_disabled":
		return true
	}
	if strings.HasPrefix(code, "personal-team-blocked") && !strings.Contains(code, "spending-limit") && !strings.Contains(code, "spending_limit") {
		return true
	}
	msg := strings.ToLower(in.Error.Message)
	for _, marker := range []string{
		"account is suspended",
		"account has been suspended",
		"account is disabled",
		"account has been disabled",
		"account deactivated",
		"account banned",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func isBillingExhausted(in *classify.Input) bool {
	code := strings.ToLower(in.Error.Code)
	if strings.Contains(code, "spending-limit") || strings.Contains(code, "spending_limit") ||
		code == "insufficient_quota" || code == "out_of_credits" || code == "billing_hard_limit_reached" {
		return true
	}
	msg := strings.ToLower(in.Error.Message)
	for _, marker := range []string{
		"spending-limit",
		"spending limit",
		"ran out of credits",
		"out of credits",
		"exhausted your credits",
		"insufficient credits",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func upstreamErrorType(in *classify.Input) string {
	switch {
	case in.Error.Type != "" && strings.HasSuffix(in.Error.Type, "_error"):
		return in.Error.Type
	case in.Status == http.StatusUnauthorized:
		return "authentication_error"
	case in.Status == http.StatusForbidden:
		return "permission_error"
	case in.Status == http.StatusTooManyRequests || in.Status == http.StatusPaymentRequired:
		return "rate_limit_error"
	case in.Status == 0 || in.Status >= 500 || in.Status == http.StatusUpgradeRequired:
		return "server_error"
	case in.Error.Type != "":
		return in.Error.Type
	default:
		return "invalid_request_error"
	}
}

func parseUpstreamError(body []byte) classify.Error {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return classify.Error{}
	}
	res := gjson.ParseBytes(body)
	var out classify.Error
	if errObj := res.Get("error"); errObj.IsObject() {
		out = classify.Error{
			Type:    strings.TrimSpace(errObj.Get("type").String()),
			Code:    strings.TrimSpace(errObj.Get("code").String()),
			Message: strings.TrimSpace(errObj.Get("message").String()),
		}
	} else {
		msg := cmp.Or(
			strings.TrimSpace(res.Get("error").String()),
			strings.TrimSpace(res.Get("detail").String()),
			strings.TrimSpace(res.Get("message").String()),
		)
		out = classify.Error{
			Type:    strings.TrimSpace(res.Get("type").String()),
			Code:    strings.TrimSpace(res.Get("code").String()),
			Message: msg,
		}
	}
	if out.Code == "" && out.Message != "" {
		if m := wkeTagRe.FindStringSubmatch(out.Message); len(m) == 2 {
			out.Code = m[1]
		}
	}
	return out
}
