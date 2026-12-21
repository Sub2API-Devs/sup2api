package account

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
)

const (
	authCooldown        = 5 * time.Minute
	serverErrorCooldown = 10 * time.Second

	codeCodexUsageLimit = "usage_limit_reached"
	// UsageLimitReason is the automatic-disable reason prefix cleared by LiftUsageLimit().
	UsageLimitReason = "Codex usage limit reached"
	reauthorizeHint  = "; refresh the token or authorize the account again"

	statusOverloaded = 529
)

var wsSessionCodes = []string{
	"previous_response_not_found",
	"websocket_connection_limit_reached",
	"websocket_message_too_large",
}

var clientStatuses = map[string]int32{
	"server_is_overloaded": statusOverloaded,
}

var clientCodeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

var basePolicy = classify.Policy{
	Parse:     parseUpstreamError,
	ErrorType: classifyErrorType,
	Detail:    classify.DetailCodeMessage,
	Rules: []classify.Rule{
		{When: classify.CodeIn(wsSessionCodes...), Return: true, Reason: "upstream WebSocket session error (%d)"},
		classify.EdgeBlock(),
		{When: classify.Status(http.StatusUnauthorized), Effect: classify.Cooldown, Cooldown: authCooldown, Reason: "upstream rejected the access token (%d)" + reauthorizeHint},
		{When: classify.Status(http.StatusForbidden), Reason: "upstream refused the account (%d), unknown reason / 上游拒绝了账号，原因未知"},
		{When: classify.Status(http.StatusTooManyRequests), Return: true, Reason: "upstream 429 without a used-up usage window"},
		classify.ServerErrors(serverErrorCooldown),
	},
}

// ClassifyError classifies an upstream HTTP/WebSocket failure for core scheduling,
// cooldown, automatic account disable, or direct client return.
func ClassifyError(
	in *pluginv1.ClassifyErrorRequest,
	quotaHeaders []manifest.QuotaHeader,
	now time.Time,
) (*pluginv1.ClassifyErrorResponse, error) {
	e := parseUpstreamError(in.GetBodyPrefix())
	if rule, code, ok := forbiddenRule(in, e); ok {
		resp := withClientCode(basePolicy.With(rule).Classify(now, in), in)
		if clientCodeRE.MatchString(code) {
			resp.ClientErrorCode = code
		}
		return resp, nil
	}
	if rule, ok := modelNotFoundRule(in, e); ok {
		return withClientCode(basePolicy.With(rule).Classify(now, in), in), nil
	}
	l, ok := terminalLimit(in, e, quotaHeaders, now)
	if !ok {
		until, full := UsedUpUntil(quotaHeaders, in, now)
		if !full {
			return withClientCode(markWSSession(basePolicy.Classify(now, in), in), in), nil
		}
		l = rateLimitWindow{reason: UsageLimitReason, until: until, src: "x-codex window reset"}
	}
	return withClientCode(classifyLimit(in, l, now), in), nil
}

func markWSSession(resp *pluginv1.ClassifyErrorResponse, in *pluginv1.ClassifyErrorRequest) *pluginv1.ClassifyErrorResponse {
	if in.GetStatus() > 0 && slices.Contains(wsSessionCodes, parseUpstreamError(in.GetBodyPrefix()).Code) {
		resp.LocalFailure = true
	}
	return resp
}

func withClientCode(resp *pluginv1.ClassifyErrorResponse, in *pluginv1.ClassifyErrorRequest) *pluginv1.ClassifyErrorResponse {
	e := parseUpstreamError(in.GetBodyPrefix())
	code := e.Code
	if code == "" {
		switch e.Type {
		case codeCodexUsageLimit, codeInsufficientQuota, codeUsageNotIncluded:
			code = e.Type
		}
	}
	if clientCodeRE.MatchString(code) {
		resp.ClientErrorCode = code
	}
	if st, ok := clientStatuses[code]; ok {
		resp.ClientStatus = st
	}
	return resp
}

func parseUpstreamError(body []byte) classify.Error {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return classify.Error{}
	}
	e := gjson.GetBytes(body, "error")
	switch {
	case e.IsObject():
		return classify.Error{Message: e.Get("message").String(), Type: e.Get("type").String(), Code: e.Get("code").String()}
	case e.Type == gjson.String:
		return classify.Error{Message: e.String()}
	}
	switch d := gjson.GetBytes(body, "detail"); {
	case d.Type == gjson.String:
		return classify.Error{Message: d.String()}
	case d.IsObject():
		return classify.Error{Message: d.Get("message").String(), Code: d.Get("code").String()}
	}
	return classify.Error{Message: gjson.GetBytes(body, "message").String(), Code: gjson.GetBytes(body, "code").String()}
}

func classifyErrorType(in *classify.Input) string {
	switch {
	case in.Status == http.StatusUnauthorized:
		return "authentication_error"
	case in.Status == http.StatusForbidden:
		return "permission_error"
	case in.Status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case in.Status == 0 || in.Status >= 500:
		return "server_error"
	case in.Error.Type != "" && strings.HasSuffix(in.Error.Type, "_error"):
		return in.Error.Type
	default:
		return "invalid_request_error"
	}
}
