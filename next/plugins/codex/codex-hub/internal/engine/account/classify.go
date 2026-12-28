package account

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
)

const (
	authCooldown          = 5 * time.Minute
	serverErrorCooldown   = 10 * time.Second
	autoResetFailoverCool = 15 * time.Second

	codeCodexUsageLimit = "usage_limit_reached"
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
	if s != nil && id > 0 {
		s.UpsertAccountSettingsJSON(id, in.GetAccount().GetSettingsJson())
	}
	e := parseUpstreamError(in.GetBodyPrefix())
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
	if resp, ok := classifyImageRateLimit429(in, e, quotaHeaders, now); ok {
		return resp, nil
	}

	l, ok := terminalLimit(in, e, quotaHeaders, now)
	if !ok {
		if s != nil && id > 0 && in.GetStatus() == http.StatusTooManyRequests {
			policy := s.ResolvePolicy(id)
			if policy.EffectiveAutoCredits && s.hasUsableCreditsFor429(ctx, id, in.GetHeaders()) {
				return withClientCode(markWSSession(basePolicy.Classify(now, in), in.GetStatus(), e), e), nil
			}
		}
		until, full := UsedUpUntil(quotaHeaders, in, now)
		if !full && s != nil && id > 0 && in.GetStatus() == http.StatusTooManyRequests {
			until, full = s.observedFullWindowUntil(id, now.Unix())
		}
		if !full {
			return withClientCode(markWSSession(basePolicy.Classify(now, in), in.GetStatus(), e), e), nil
		}
		l = rateLimitWindow{reason: UsageLimitReason, until: until, src: "x-codex window reset"}
	}

	resp := withClientCode(classifyLimit(in, l, now), e)
	if s != nil && id > 0 && l.reason == UsageLimitReason {
		if reset7dUnix, ok7d := s.extractFull7dResetFor429(in, quotaHeaders, l, now); ok7d {
			if _, suppress := s.triggerOrInspectAutoReset(ctx, id, reset7dUnix, now.Unix()); suppress {
				resp.Action = pluginv1.ClassifyErrorResponse_ACTION_FAILOVER
				resp.AccountEffect = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN
				resp.CooldownUntilUnix = now.Add(autoResetFailoverCool).Unix()
				resp.AutomaticState = nil
			}
		}
	}
	return resp, nil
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

func (s *Service) extractFull7dResetFor429(
	in *pluginv1.ClassifyErrorRequest,
	quotaHeaders []manifest.QuotaHeader,
	l rateLimitWindow,
	now time.Time,
) (int64, bool) {
	id := in.GetAccount().GetId()
	nowUnix := now.Unix()
	var readings []manifest.QuotaReading
	if len(quotaHeaders) > 0 {
		get := func(name string) string { return codexprim.LookupHeaderCI(in.GetHeaders(), strings.ToLower(name)) }
		readings = manifest.ReadQuotaHeaders(quotaHeaders, get, now)
	}
	for _, r := range readings {
		if r.Key != "7d" {
			continue
		}
		if r.Utilization < 100 {
			return 0, false
		}
		if r.ResetsAt != nil && r.ResetsAt.After(now) {
			return r.ResetsAt.Unix(), true
		}
		if obsReset, ok := s.observedFull7dResetUnix(id, nowUnix); ok {
			return obsReset, true
		}
		if l.until.After(now) {
			return l.until.Unix(), true
		}
		return 0, false
	}
	if obsReset, ok := s.observedFull7dResetUnix(id, nowUnix); ok {
		return obsReset, true
	}
	const maxPrimary5hWindow = 5*time.Hour + 5*time.Minute
	if len(readings) == 0 && l.src != "default" && l.until.After(now) {
		if !s.observed7dKnownUnder100(id, nowUnix) || l.until.Sub(now) > maxPrimary5hWindow {
			return l.until.Unix(), true
		}
	}
	return 0, false
}

func (s *Service) observedFull7dResetUnix(id, nowUnix int64) (int64, bool) {
	s.obsMu.RLock()
	defer s.obsMu.RUnlock()
	if wm := s.observedWindows[id]; wm != nil {
		if w, ok := wm["7d"]; ok && !w.UtilizationUnknown && w.Utilization >= 100 && w.ResetsAtUnix > nowUnix {
			return w.ResetsAtUnix, true
		}
	}
	return 0, false
}

func (s *Service) observedFullWindowUntil(id, nowUnix int64) (time.Time, bool) {
	s.obsMu.RLock()
	defer s.obsMu.RUnlock()
	wm := s.observedWindows[id]
	if wm == nil {
		return time.Time{}, false
	}
	var maxUnix int64
	for _, w := range wm {
		if !w.UtilizationUnknown && w.Utilization >= 100 && w.ResetsAtUnix > nowUnix && w.ResetsAtUnix > maxUnix {
			maxUnix = w.ResetsAtUnix
		}
	}
	if maxUnix <= 0 {
		return time.Time{}, false
	}
	return time.Unix(maxUnix, 0), true
}

func (s *Service) observed7dKnownUnder100(id, nowUnix int64) bool {
	s.obsMu.RLock()
	defer s.obsMu.RUnlock()
	if wm := s.observedWindows[id]; wm != nil {
		if w, ok := wm["7d"]; ok && !w.UtilizationUnknown && w.Utilization < 100 && (w.ResetsAtUnix == 0 || w.ResetsAtUnix > nowUnix) {
			return true
		}
	}
	return false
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
