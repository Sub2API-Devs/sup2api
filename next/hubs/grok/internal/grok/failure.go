package grok

import (
	"cmp"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	defaultQuotaWait     = 15 * time.Minute
	defaultRateLimitWait = 15 * time.Second
	clientTooOldWait     = 5 * time.Minute
	maxQuotaWait         = 31 * 24 * time.Hour
	statusOverloaded     = 529
)

// Effect is what a failure says about the account.
type Effect int

const (
	// EffectNone: the request's own fault, or the content policy. Not recorded on the account.
	EffectNone Effect = iota
	// EffectNote: recorded as the account's last error only.
	EffectNote
	// EffectAuthExpired: the login no longer works.
	EffectAuthExpired
	// EffectBanned: xAI blocked the account, for good or until its owner verifies it.
	EffectBanned
	// EffectQuotaExhausted: the account's credits are used up.
	EffectQuotaExhausted
)

// Failure is a failed upstream answer.
type Failure struct {
	Status      int
	Header      http.Header
	Body        []byte
	Model       string    // what model_quota_exhausted names
	QuotaResets time.Time // when the account's quota period is known to end
	Now         time.Time
}

// upstreamError is the error object of an xAI answer.
type upstreamError struct {
	json      bool
	code      string // lower case
	rawCode   string // as xAI wrote it; not a mere error type
	message   string
	param     string
	appealURL string
	verifyURL string
}

// xAI puts its error key into some messages, e.g. "[WKE=unauthenticated:bad-credentials]".
var errorKeyRe = regexp.MustCompile(`\[WKE=([A-Za-z0-9._:-]+)\]`)

func parseError(body []byte) upstreamError {
	if !gjson.ValidBytes(body) {
		return upstreamError{}
	}
	root := gjson.ParseBytes(body)
	obj := root
	if inner := root.Get("error"); inner.IsObject() {
		obj = inner
	}
	text := func(paths ...string) string {
		for _, p := range paths {
			if v := obj.Get(p); v.Type == gjson.String && strings.TrimSpace(v.Str) != "" {
				return strings.TrimSpace(v.Str)
			}
		}
		return ""
	}
	e := upstreamError{
		json:      root.IsObject(),
		code:      strings.ToLower(text("code", "type")),
		rawCode:   text("code"),
		message:   text("message", "error", "detail"),
		param:     text("param"),
		appealURL: httpsURL(text("appeal_url", "appealUrl")),
		verifyURL: httpsURL(text("verify_url", "verifyUrl", "verification_url")),
	}
	if m := errorKeyRe.FindStringSubmatch(e.message); m != nil && e.rawCode == "" {
		e.code = strings.ToLower(m[1])
	}
	return e
}

// httpsURL drops anything a console could not safely link to.
func httpsURL(raw string) string {
	if strings.HasPrefix(raw, "https://") {
		return raw
	}
	return ""
}

// is reports whether the error has one of the codes, or a message containing one of the phrases.
func (e upstreamError) is(codes, phrases []string) bool {
	if slices.ContainsFunc(codes, func(c string) bool { return e.code == c }) {
		return true
	}
	msg := strings.ToLower(e.message)
	return slices.ContainsFunc(phrases, func(p string) bool { return strings.Contains(msg, p) })
}

func (e upstreamError) spendingLimit() bool {
	// The same words about one model are that model's quota.
	usedUp := e.is(nil, []string{"usage limit reached", "usage balance exhausted"}) && !e.modelQuota()
	return usedUp || strings.Contains(e.code, "spending-limit") || strings.Contains(e.code, "spending_limit") ||
		strings.Contains(e.code, "free-usage-exhausted") ||
		e.is([]string{"insufficient_quota", "out_of_credits", "billing_hard_limit_reached"},
			[]string{"spending-limit", "spending limit", "out of credits", "exhausted your credits", "insufficient credits"})
}

func (e upstreamError) banned() bool {
	if strings.HasPrefix(e.code, "personal-team-blocked") {
		return !e.spendingLimit()
	}
	return e.is(
		[]string{"account_deactivated", "account_suspended", "account_disabled", "account_banned", "team_blocked", "organization_disabled"},
		[]string{"account is suspended", "account has been suspended", "account is disabled", "account has been disabled",
			"account deactivated", "account has been deactivated", "account banned", "account has been banned"})
}

func (e upstreamError) contentPolicy() bool {
	return strings.Contains(e.code, "content_policy") || strings.Contains(e.code, "content-policy") ||
		strings.Contains(e.code, "content_filter") || strings.Contains(e.code, "moderation") ||
		e.is([]string{"safety_violation", "content_safety"}, []string{"content policy", "safety check", "content moderation", "usage guidelines"})
}

func (e upstreamError) verification() bool {
	return e.is([]string{"verification_required", "account_verification_required"}, nil)
}

func (e upstreamError) restrictedNetwork() bool {
	return e.code == "restricted_network" || strings.Contains(e.message, "RESTRICTED_NETWORK")
}

// modelQuota tells a used-up quota of one model from a request rate limit, whose text names the model too.
func (e upstreamError) modelQuota() bool {
	if e.is([]string{"model_quota_exhausted", "model_limit_reached", "model_usage_limit_reached"}, nil) {
		return true
	}
	msg := strings.ToLower(e.message)
	if strings.Contains(msg, "rate limit") || strings.Contains(msg, "per minute") || strings.Contains(msg, "per second") || strings.Contains(msg, "too many requests") {
		return false
	}
	usedUp := strings.Contains(msg, "limit") || strings.Contains(msg, "quota")
	return usedUp && (strings.Contains(msg, "for this model") || strings.Contains(msg, "for model") || strings.Contains(msg, "model's"))
}

// RestrictedNetwork reports whether an answer refuses the network the call came from.
func RestrictedNetwork(body []byte) bool { return parseError(body).restrictedNetwork() }

// IsAuthFailure reports whether an answer rejects the access token itself, so that a refresh may help.
func IsAuthFailure(status int, body []byte) bool {
	if status == http.StatusUnauthorized {
		return true
	}
	if status != http.StatusForbidden {
		return false
	}
	e := parseError(body)
	return strings.Contains(e.code, "bad-credentials") || strings.HasPrefix(e.code, "unauthenticated")
}

// Classify translates a failed answer into the standard contract. It never trusts a 403 as it is: only a ban or a
// demanded verification stays one, because callers disable the account for it.
func Classify(f Failure) (*hubcore.HubError, Effect) {
	if hubcore.IsProxyChallenge403(f.Status, f.Header, f.Body) {
		return hubcore.NewProxyHTML403Error("", 0), EffectNote
	}
	e := parseError(f.Body)
	switch {
	case e.restrictedNetwork(), f.Status == http.StatusProxyAuthRequired:
		return ProxyError(e.message), EffectNote
	case IsAuthFailure(f.Status, f.Body):
		return &hubcore.HubError{HTTPStatus: http.StatusUnauthorized, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeUpstreamAuthRejected,
			Message: cmp.Or(e.message, "xAI rejected the account's authorization / 账号授权已失效，请重新授权")}, EffectAuthExpired
	case f.Status == http.StatusPaymentRequired:
		return f.quotaExhausted(e), EffectQuotaExhausted
	case f.Status == http.StatusForbidden:
		return f.forbidden(e)
	case f.Status == http.StatusTooManyRequests:
		return f.limited(e)
	case f.Status >= 500 || f.Status < 400:
		return f.serverError(e), EffectNote
	}
	return f.refused(e)
}

func (f Failure) forbidden(e upstreamError) (*hubcore.HubError, Effect) {
	account := func(code, fallback string) *hubcore.HubError {
		return &hubcore.HubError{HTTPStatus: http.StatusForbidden, Type: hubcore.TypeAccount, Code: code,
			Message: cmp.Or(e.message, fallback), AppealURL: e.appealURL, VerifyURL: e.verifyURL}
	}
	switch {
	case e.spendingLimit():
		return f.quotaExhausted(e), EffectQuotaExhausted
	case e.banned():
		return account(hubcore.CodeAccountBanned, "xAI suspended the account / 账号已被 xAI 封禁"), EffectBanned
	case e.verification():
		return account(hubcore.CodeVerificationRequired, "xAI asks the account owner to verify the account / 账号需要完成验证"), EffectBanned
	case !e.json:
		// xAI's API answers in JSON; plain text comes from an edge that refuses the exit address.
		return ProxyError(""), EffectNote
	}
	return contentPolicyError(e), EffectNone
}

func contentPolicyError(e upstreamError) *hubcore.HubError {
	return &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeContentPolicyViolation,
		Message: e.withCode(cmp.Or(e.message, "content policy violation / 请求被 xAI 内容策略拒绝"))}
}

// withCode adds xAI's own code to a message whose standard code replaces it.
func (e upstreamError) withCode(msg string) string {
	if e.rawCode == "" || strings.Contains(msg, e.rawCode) {
		return msg
	}
	return msg + " (" + e.rawCode + ")"
}

func (f Failure) limited(e upstreamError) (*hubcore.HubError, Effect) {
	if e.spendingLimit() || e.code == hubcore.CodeAccountQuotaExhausted {
		return f.quotaExhausted(e), EffectQuotaExhausted
	}
	if e.modelQuota() {
		wait := cmp.Or(f.bodyReset(), f.retryAfter(), defaultQuotaWait)
		return hubcore.NewModelQuotaExhaustedError(f.Model, cmp.Or(e.message, "The quota for this model is used up / 该模型额度已用尽"), hubcore.RetryAfterSeconds(wait)), EffectNote
	}
	return &hubcore.HubError{HTTPStatus: http.StatusTooManyRequests, Type: hubcore.TypeRateLimit, Code: hubcore.CodeRateLimited,
		Message:       cmp.Or(e.message, "xAI rate limit reached / 触发 xAI 速率限制"),
		RetryAfterSec: hubcore.RetryAfterSeconds(cmp.Or(f.retryAfter(), defaultRateLimitWait))}, EffectNote
}

func (f Failure) quotaExhausted(e upstreamError) *hubcore.HubError {
	var periodEnd time.Duration
	if f.QuotaResets.After(f.Now) {
		periodEnd = f.QuotaResets.Sub(f.Now)
	}
	// Retry-After comes last: for a used-up account it is often far too short.
	wait := min(cmp.Or(f.bodyReset(), periodEnd, f.retryAfter(), defaultQuotaWait), maxQuotaWait)
	return &hubcore.HubError{HTTPStatus: http.StatusTooManyRequests, Type: hubcore.TypeRateLimit, Code: hubcore.CodeAccountQuotaExhausted,
		Message: cmp.Or(e.message, "The account's credits are used up / 账号额度已用尽"), RetryAfterSec: hubcore.RetryAfterSeconds(wait)}
}

func (f Failure) serverError(e upstreamError) *hubcore.HubError {
	out := &hubcore.HubError{HTTPStatus: http.StatusBadGateway, Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamBadGateway,
		Message:       cmp.Or(e.message, "xAI answered HTTP "+strconv.Itoa(f.Status)+" / xAI 返回 HTTP "+strconv.Itoa(f.Status)),
		RetryAfterSec: hubcore.RetryAfterSeconds(f.retryAfter())}
	switch f.Status {
	case statusOverloaded:
		out.HTTPStatus, out.Code = statusOverloaded, hubcore.CodeServerIsOverloaded
	case http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		out.HTTPStatus, out.Code = http.StatusServiceUnavailable, hubcore.CodeUpstreamUnavailable
	}
	return out
}

// refused answers every other 4xx: the request's own fault.
func (f Failure) refused(e upstreamError) (*hubcore.HubError, Effect) {
	if f.Status == http.StatusUpgradeRequired {
		// Callers read a 426 as "no free connection here".
		return &hubcore.HubError{HTTPStatus: http.StatusBadGateway, Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamBadGateway,
			Message:       "xAI no longer accepts this client version; raise client_version in the settings / xAI 不再接受当前客户端版本，请在设置中提高 client_version",
			RetryAfterSec: int(clientTooOldWait / time.Second)}, EffectNote
	}
	if e.contentPolicy() {
		return contentPolicyError(e), EffectNone
	}
	return &hubcore.HubError{HTTPStatus: f.Status, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeInvalidRequest, Param: e.param,
		Message: cmp.Or(e.message, "xAI refused the request (HTTP "+strconv.Itoa(f.Status)+") / xAI 拒绝了请求")}, EffectNone
}

// ProxyError is the answer when xAI was not reached through the account's exit.
func ProxyError(detail string) *hubcore.HubError {
	msg := "Cannot reach xAI through the account's proxy or network / 无法通过账号代理或网络连接 xAI"
	if detail != "" {
		msg += ": " + detail
	}
	return &hubcore.HubError{HTTPStatus: http.StatusBadGateway, Type: hubcore.TypeUpstream, Code: hubcore.CodeProxyError, Message: msg}
}

// StreamFailure classifies an error event inside a stream, which has no status of its own.
func StreamFailure(f Failure) (*hubcore.HubError, Effect) {
	e := parseError(f.Body)
	switch {
	case IsAuthFailure(http.StatusForbidden, f.Body), e.code == "invalid_api_key":
		f.Status = http.StatusUnauthorized
	case e.spendingLimit():
		f.Status = http.StatusPaymentRequired
	case e.banned(), e.verification():
		f.Status = http.StatusForbidden
	case e.code == "rate_limit_exceeded", e.code == "rate_limit_error", e.modelQuota():
		f.Status = http.StatusTooManyRequests
	case e.contentPolicy(), strings.HasPrefix(e.code, "invalid_"), e.code == "context_length_exceeded":
		f.Status = http.StatusBadRequest
	default:
		f.Status = http.StatusInternalServerError
		hub, effect := Classify(f)
		hub.Message = e.withCode(hub.Message)
		return hub, effect
	}
	return Classify(f)
}

var resetFields = []string{
	"reset_at", "resets_at", "resetAt", "resetsAt", "period_end", "periodEnd", "currentPeriod.end",
}

// bodyReset is the wait until the time an error body names, or 0.
func (f Failure) bodyReset() time.Duration {
	if !gjson.ValidBytes(f.Body) {
		return 0
	}
	for _, prefix := range []string{"error.", ""} {
		for _, field := range resetFields {
			if t := parseTime(gjson.GetBytes(f.Body, prefix+field)); t.After(f.Now) {
				return min(t.Sub(f.Now), maxQuotaWait)
			}
		}
	}
	return 0
}

// retryAfter reads Retry-After as seconds or a date, or 0.
func (f Failure) retryAfter() time.Duration {
	raw := strings.TrimSpace(f.Header.Get("Retry-After"))
	if sec, err := strconv.ParseFloat(raw, 64); err == nil {
		if sec <= 0 || sec > maxQuotaWait.Seconds() {
			return 0
		}
		return time.Duration(sec * float64(time.Second))
	}
	if t, err := http.ParseTime(raw); err == nil && t.After(f.Now) {
		return min(t.Sub(f.Now), maxQuotaWait)
	}
	return 0
}
