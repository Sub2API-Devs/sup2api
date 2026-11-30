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
)

const (
	authCooldown        = 5 * time.Minute
	billingCooldown     = 15 * time.Minute
	serverErrorCooldown = 10 * time.Second
)

var (
	clientErrorCodeRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)
	wkeTagRe          = regexp.MustCompile(`\[WKE=([A-Za-z0-9._:-]+)\]`)
)

// errorPolicy aligns with official xai-org/grok-build (xai-grok-sampling-types):
//   - 401 indicates rejected credentials (cooled down while token refresh runs).
//   - 403 on xAI distinguishes explicit account suspension (disable), spending-limit
//     blocks such as `personal-team-blocked:spending-limit` (billing cooldown + failover),
//     and per-request content-safety / ZDR / policy blocks (return to client, no disable).
//   - 426 indicates an outdated x-grok-client-version rejected by cli-chat-proxy.
//   - 429 distinguishes spending-limit / credit exhaustion from transient rate
//     limits (honoring Retry-After headers when present).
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
		{
			When:     classify.Status(http.StatusPaymentRequired),
			Effect:   classify.Cooldown,
			Cooldown: billingCooldown,
			Reason:   "Grok billing/credits exhausted (%d)",
		},
		{
			When:   classify.All(classify.Status(http.StatusForbidden), isAccountDisabled403),
			Effect: classify.Disable,
			Reason: "upstream disabled Grok account (%d)",
		},
		{
			When:     classify.All(classify.Status(http.StatusForbidden), isBillingExhausted),
			Effect:   classify.Cooldown,
			Cooldown: billingCooldown,
			Reason:   "Grok spending limit or credits exhausted (%d)",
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
		{
			When:     classify.All(classify.Status(http.StatusTooManyRequests), isBillingExhausted),
			Effect:   classify.Cooldown,
			Cooldown: billingCooldown,
			Reason:   "Grok spending limit or credits exhausted (%d)",
		},
		classify.RateLimit(classify.RetryAfter),
		classify.ServerErrors(serverErrorCooldown),
	},
}

// ClassifyError implements pluginsdk.Platform.
func (p *Plugin) ClassifyError(_ context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	resp := errorPolicy.Classify(p.currentTime(), in)
	if e := parseUpstreamError(in.GetBodyPrefix()); clientErrorCodeRe.MatchString(e.Code) {
		resp.ClientErrorCode = e.Code
	}
	return resp, nil
}

func isAccountDisabled403(in *classify.Input) bool {
	code := strings.ToLower(in.Error.Code)
	switch code {
	case "account_deactivated", "account_suspended", "account_disabled", "account_banned", "team_blocked", "organization_disabled":
		return true
	}
	if strings.HasPrefix(code, "personal-team-blocked") && !strings.Contains(code, "spending-limit") {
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
		"exhausted your",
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
