package grokbuild

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
)

const (
	authCooldown        = 5 * time.Minute
	billingCooldown     = 15 * time.Minute
	rateLimitCooldown   = 60 * time.Second
	serverErrorCooldown = 10 * time.Second
)

var errorPolicy = classify.Policy{
	Parse:     parseUpstreamError,
	ErrorType: func(in *classify.Input) string { return in.Error.Type },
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
			When:   classify.Status(http.StatusForbidden),
			Effect: classify.Disable,
			Reason: "upstream refused Grok account (%d)",
		},
		{
			When:     classify.Status(http.StatusTooManyRequests),
			Effect:   classify.Cooldown,
			Cooldown: rateLimitCooldown,
			Reason:   "Grok upstream rate limit reached (%d)",
		},
		classify.ServerErrors(serverErrorCooldown),
	},
}

// ClassifyError implements pluginsdk.Platform.
func (p *Plugin) ClassifyError(_ context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	return errorPolicy.Classify(p.now(), in), nil
}

func parseUpstreamError(body []byte) classify.Error {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return classify.Error{}
	}
	res := gjson.ParseBytes(body)
	if errObj := res.Get("error"); errObj.IsObject() {
		return classify.Error{
			Type:    strings.TrimSpace(errObj.Get("type").String()),
			Code:    strings.TrimSpace(errObj.Get("code").String()),
			Message: strings.TrimSpace(errObj.Get("message").String()),
		}
	}
	return classify.Error{
		Code:    strings.TrimSpace(res.Get("code").String()),
		Message: strings.TrimSpace(res.Get("error").String()),
	}
}
