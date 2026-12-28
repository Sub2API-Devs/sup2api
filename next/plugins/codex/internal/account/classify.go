package account

import (
	"bytes"
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
)

const (
	authCooldown          = 5 * time.Minute
	serverErrorCooldown   = 10 * time.Second
	autoResetFailoverCool = 15 * time.Second

	codeCodexUsageLimit   = "usage_limit_reached"
	codeLocalWSCapacity   = "local_ws_capacity"
	codeWebSocketDisabled = "websocket_disabled"
	// HeaderHubRateLimitShield, BodyFieldRateLimitShield, and RateLimitShieldAutoReset
	// signal that codex-hub is actively consuming an official reset credit for this account.
	HeaderHubRateLimitShield = "X-Codex-Hub-Rate-Limit-Shield"
	BodyFieldRateLimitShield = "codex_hub_rate_limit_shield"
	RateLimitShieldAutoReset = "auto_reset_inflight"

	// UsageLimitReason is the automatic-disable reason for used-up free quota windows.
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
		{When: classify.Any(classify.Status(http.StatusUpgradeRequired), classify.CodeIn(codeLocalWSCapacity, codeWebSocketDisabled)), Reason: "upstream WebSocket unavailable on this account (%d)"},
		classify.EdgeBlock(),
		{When: classify.Status(http.StatusUnauthorized), Effect: classify.Cooldown, Cooldown: authCooldown, Reason: "upstream rejected the access token (%d)" + reauthorizeHint},
		{When: classify.Status(http.StatusForbidden), Reason: "upstream refused the account (%d), unknown reason / 上游拒绝了账号，原因未知"},
		{When: classify.Status(http.StatusTooManyRequests), Return: true, Reason: "upstream 429 without a used-up usage window"},
		classify.ServerErrors(serverErrorCooldown),
	},
}

// ClassifyError classifies an upstream HTTP/WebSocket failure as a pure function
// without per-account automation state.
func ClassifyError(
	in *pluginv1.ClassifyErrorRequest,
	quotaHeaders []manifest.QuotaHeader,
	now time.Time,
) (*pluginv1.ClassifyErrorResponse, error) {
	return classifyWithService(context.Background(), nil, in, quotaHeaders, now)
}

// ClassifyError classifies an upstream HTTP/WebSocket failure with account-aware
// Credits and automatic-reset anti-disable protections.
func (s *Service) ClassifyError(
	ctx context.Context,
	in *pluginv1.ClassifyErrorRequest,
	quotaHeaders []manifest.QuotaHeader,
) (*pluginv1.ClassifyErrorResponse, error) {
	return classifyWithService(ctx, s, in, quotaHeaders, s.now())
}

func classifyWithService(
	ctx context.Context,
	s *Service,
	in *pluginv1.ClassifyErrorRequest,
	quotaHeaders []manifest.QuotaHeader,
	now time.Time,
) (*pluginv1.ClassifyErrorResponse, error) {
	id := in.GetAccount().GetId()
	e := parseUpstreamError(in.GetBodyPrefix())
	if in.GetStatus() > 0 && slices.Contains(wsSessionCodes, e.Code) {
		return withClientCode(markWSSession(basePolicy.Classify(now, in), in.GetStatus(), e), e), nil
	}
	if in.GetStatus() > 0 && (in.GetStatus() == http.StatusUpgradeRequired || e.Code == codeLocalWSCapacity || (in.GetStatus() == http.StatusServiceUnavailable && e.Code == codeWebSocketDisabled)) {
		return withClientCode(basePolicy.Classify(now, in), e), nil
	}
	if rule, code, ok := hubSpecificRule(in, e); ok {
		resp := withClientCode(basePolicy.With(rule).Classify(now, in), e)
		if clientCodeRE.MatchString(code) {
			resp.ClientErrorCode = code
		}
		sanitizeHubClassifyResponse(resp, code)
		return resp, nil
	}
	if rule, code, ok := forbiddenRule(in, e); ok {
		resp := withClientCode(basePolicy.With(rule).Classify(now, in), e)
		if clientCodeRE.MatchString(code) {
			resp.ClientErrorCode = code
		}
		return resp, nil
	}
	if rule, ok := modelNotFoundRule(in, e); ok {
		return withClientCode(basePolicy.With(rule).Classify(now, in), e), nil
	}
	if resp, ok := s.classifyHubRateLimitShield429(in, e, id, now); ok {
		return resp, nil
	}
	if resp, ok := classifyImageRateLimit429(in, e, quotaHeaders, now); ok {
		return resp, nil
	}

	l, ok := terminalLimit(in, e, quotaHeaders, now)
	if !ok {
		if s != nil && id > 0 && in.GetStatus() == http.StatusTooManyRequests {
			if s.needsPolicySync([]int64{id}, now) {
				s.SyncAccountPolicies(ctx)
			}
			policy := s.ResolvePolicy(id)
			if policy.EffectiveAutoCredits && s.hasUsableCreditsFor429(ctx, id, in.GetHeaders()) {
				return withClientCode(markWSSession(basePolicy.Classify(now, in), in.GetStatus(), e), e), nil
			}
		}
		until, full := UsedUpUntil(quotaHeaders, in, now)
		if !full {
			return withClientCode(markWSSession(basePolicy.Classify(now, in), in.GetStatus(), e), e), nil
		}
		l = rateLimitWindow{reason: UsageLimitReason, until: until, src: "x-codex window reset"}
	}

	if s != nil && id > 0 && isCreditsExhausted429(e) {
		s.MarkCreditsExhausted(ctx, id)
	}
	return withClientCode(classifyLimit(in, l, now), e), nil
}

func isCreditsExhausted429(e classify.Error) bool {
	return e.Type == codeCodexUsageLimit || e.Code == codeCodexUsageLimit ||
		e.Type == codeInsufficientQuota || e.Code == "credit_balance_exhausted"
}

func (s *Service) classifyHubRateLimitShield429(
	in *pluginv1.ClassifyErrorRequest,
	e classify.Error,
	accountID int64,
	now time.Time,
) (*pluginv1.ClassifyErrorResponse, bool) {
	hdrShield := strings.EqualFold(codexprim.LookupHeaderCI(in.GetHeaders(), HeaderHubRateLimitShield), RateLimitShieldAutoReset)
	bodyShield := hasBodyAutoResetShield(in.GetBodyPrefix())
	if !hdrShield && !bodyShield {
		return nil, false
	}
	if in.GetStatus() != http.StatusTooManyRequests && !bodyShield {
		return nil, false
	}
	rule := classify.Rule{
		When:     func(*classify.Input) bool { return true },
		Effect:   classify.Cooldown,
		Cooldown: autoResetFailoverCool,
		Reason:   "codex-hub automatic reset in flight; failing over temporarily (%d)",
	}
	resp := withClientCode(basePolicy.With(rule).Classify(now, in), e)
	if in.GetStatus() == 0 {
		resp.Action = pluginv1.ClassifyErrorResponse_ACTION_FAILOVER
		resp.AccountEffect = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN
		resp.CooldownUntilUnix = now.Add(autoResetFailoverCool).Unix()
		resp.Reason = "codex-hub automatic reset in flight; failing over temporarily"
	}
	resp.AutomaticState = nil
	if s != nil && accountID > 0 {
		s.triggerShieldQuotaRefreshAsync(accountID)
	}
	return resp, true
}

func hasBodyAutoResetShield(body []byte) bool {
	if !bytes.Contains(body, []byte(BodyFieldRateLimitShield)) || !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.ParseBytes(body)
	for _, path := range []string{
		BodyFieldRateLimitShield,
		"error." + BodyFieldRateLimitShield,
		"response.error." + BodyFieldRateLimitShield,
	} {
		if strings.EqualFold(strings.TrimSpace(root.Get(path).Str), RateLimitShieldAutoReset) {
			return true
		}
	}
	return false
}

func (s *Service) triggerShieldQuotaRefreshAsync(id int64) {
	if s == nil || id <= 0 || s.host() == nil {
		return
	}
	s.shieldMu.Lock()
	if s.shieldRefreshInflight[id] {
		s.shieldMu.Unlock()
		return
	}
	s.shieldRefreshInflight[id] = true
	s.shieldMu.Unlock()

	if !s.goBackground(func(bctx context.Context) {
		s.runShieldQuotaRefresh(bctx, id)
	}) {
		s.clearShieldRefreshFlight(id)
	}
}

func (s *Service) runShieldQuotaRefresh(ctx context.Context, id int64) {
	defer s.clearShieldRefreshFlight(id)
	if !sleepWithCtx(ctx, s.shieldRefreshDelay) {
		return
	}
	s.clearObservedWindows(id)
	_ = s.RefreshUsage(ctx, id)
	_ = s.restoreAccount(ctx, id)
}

func (s *Service) clearShieldRefreshFlight(id int64) {
	s.shieldMu.Lock()
	delete(s.shieldRefreshInflight, id)
	s.shieldMu.Unlock()
}

func parseHeaderBool(v string) (val, ok bool) {
	s := strings.TrimSpace(v)
	switch {
	case s == "1" || strings.EqualFold(s, "true"):
		return true, true
	case s == "0" || strings.EqualFold(s, "false"):
		return false, true
	default:
		return false, false
	}
}

func (s *Service) hasUsableCreditsFor429(ctx context.Context, id int64, headers map[string]string) bool {
	if unlim, ok := parseHeaderBool(codexprim.LookupHeaderCI(headers, "x-codex-credits-unlimited")); ok && unlim {
		return true
	}
	hdrBal := strings.TrimSpace(codexprim.LookupHeaderCI(headers, "x-codex-credits-balance"))
	balKnown := hdrBal != ""
	balPos := balKnown && parseBalancePositive(hdrBal)
	if has, ok := parseHeaderBool(codexprim.LookupHeaderCI(headers, "x-codex-credits-has-credits")); ok {
		if !has {
			return false
		}
		return !balKnown || balPos
	}
	if balKnown {
		return balPos
	}
	snap, ok := s.loadAccountCredits(ctx, id)
	return ok && snap.Usable()
}

func markWSSession(resp *pluginv1.ClassifyErrorResponse, status int32, e classify.Error) *pluginv1.ClassifyErrorResponse {
	if status > 0 && slices.Contains(wsSessionCodes, e.Code) {
		resp.LocalFailure = true
	}
	return resp
}

func withClientCode(resp *pluginv1.ClassifyErrorResponse, e classify.Error) *pluginv1.ClassifyErrorResponse {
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
	if !e.Exists() {
		e = gjson.GetBytes(body, "response.error")
	}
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
