package account

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	codeCodexUsageLimit = "usage_limit_reached"

	// UsageLimitReason is the automatic-disable reason for used-up free quota windows.
	UsageLimitReason = "Codex usage limit reached"

	// These stand for the shared classifier's reasons. They start with AutoLimitClearPrefix, so
	// that the account comes back once codex-hub reads its usage again, which takes a valid
	// authorization. Bans and verifications keep the shared reasons: a usage query proves
	// nothing about them.
	AuthRejectedReason       = "Codex OAuth token expired or revoked / 上游授权已失效，请重新授权"
	CredentialRejectedReason = "Codex account credential rejected / 上游拒绝了账号凭证，请重新授权"
	AccountQuotaReason       = "Codex account quota exhausted / 上游账号额度已用尽"
	AccountRefusedReason     = "Codex account access refused / 上游拒绝了账号访问"
)

var liftableReasons = []struct{ shared, codex string }{
	{subhubclient.ReasonAuthRejected, AuthRejectedReason},
	{subhubclient.ReasonCredentialRejected, CredentialRejectedReason},
	{subhubclient.ReasonAccountQuota, AccountQuotaReason},
}

var wsSessionCodes = []string{
	"previous_response_not_found",
	"websocket_connection_limit_reached",
	"websocket_message_too_large",
}

var clientCodeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// hubNameRE matches the hub in a reason: an account row must not read as if the hub itself had
// to be fixed.
var hubNameRE = regexp.MustCompile(`(?i)codex[- ]hub`)

// codexPolicy judges what OpenAI answers itself, which codex-hub passes on unchanged.
var codexPolicy = classify.Policy{
	Parse: func(body []byte) classify.Error {
		e := subhubclient.ParseStandardError(body)
		return classify.Error{Message: e.Message, Type: e.Type, Code: e.Code}
	},
	ErrorType: classifyErrorType,
	Detail:    classify.DetailCodeMessage,
	Rules: []classify.Rule{
		{When: classify.CodeIn(wsSessionCodes...), Return: true, Reason: "upstream WebSocket session error (%d)"},
		classify.EdgeBlock(),
		{When: classify.Status(http.StatusForbidden), Reason: "upstream refused the account (%d), unknown reason / 上游拒绝了账号，原因未知"},
		{When: classify.Status(http.StatusTooManyRequests), Return: true, Reason: "upstream 429 without a used-up usage window"},
		classify.ServerErrors(10 * time.Second),
	},
}

// ClassifyError classifies an upstream HTTP/WebSocket failure. The shared classifier knows the
// standard codes of a hub; classifyCodexError adds OpenAI's own and the Credits and
// automatic-reset protections.
func (s *Service) ClassifyError(ctx context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	resp := s.hub.Classifier.Classify(ctx, standardizeRequest(in), s.now())
	if e := subhubclient.ParseStandardError(in.GetBodyPrefix()); e.Code == "" {
		withClientCode(resp, e) // some of OpenAI's errors are named by their type alone
	}
	resp.Reason = codexReason(resp.GetReason())
	if st := resp.GetAutomaticState(); st != nil {
		st.Reason = codexReason(st.GetReason())
	}
	return resp, nil
}

func codexReason(reason string) string {
	for _, r := range liftableReasons {
		if rest, ok := strings.CutPrefix(reason, r.shared); ok {
			reason = r.codex + rest
			break
		}
	}
	return hubNameRE.ReplaceAllString(reason, "upstream")
}

// standardizeRequest brings the two forms of a standard error only codex-hub uses into the
// standard one: "auth_rejected" with status 409, and a 403 whose code is only in x-error-json.
func standardizeRequest(in *pluginv1.ClassifyErrorRequest) *pluginv1.ClassifyErrorRequest {
	switch in.GetStatus() {
	case http.StatusConflict:
		if !isAuthRejectedCode(in.GetBodyPrefix()) {
			return in
		}
		_, msg := subhubclient.ExtractError(in.GetBodyPrefix())
		out := proto.CloneOf(in)
		out.Status = http.StatusUnauthorized
		out.BodyPrefix, _ = json.Marshal(map[string]any{
			"error": map[string]string{"code": subhubclient.CodeUpstreamAuthRejected, "message": msg},
		})
		return out
	case http.StatusForbidden:
		raw, ok := headerErrorJSON(in)
		if !ok || subhubclient.ParseStandardError(in.GetBodyPrefix()).Code != "" ||
			!isHubStandard(http.StatusForbidden, subhubclient.ParseStandardError(raw).Code) {
			return in
		}
		out := proto.CloneOf(in)
		out.BodyPrefix = raw
		return out
	}
	return in
}

func isAuthRejectedCode(body []byte) bool {
	code, _ := subhubclient.ExtractError(body)
	return code == "auth_rejected" || code == subhubclient.CodeUpstreamAuthRejected
}

// headerErrorJSON is the error OpenAI's edge puts into a header instead of the body.
func headerErrorJSON(in *pluginv1.ClassifyErrorRequest) ([]byte, bool) {
	return decodeBase64ErrorJSON(codexprim.LookupHeaderCI(in.GetHeaders(), errorJSONHeader))
}

// isHubStandard reports whether the shared classifier judges the status and code. A 403 or 429
// without one of its codes, and the statuses it does not know, are OpenAI's.
func isHubStandard(status int32, code string) bool {
	switch status {
	case http.StatusForbidden:
		return code == subhubclient.CodeAccountBanned || code == subhubclient.CodeVerificationRequired ||
			code == subhubclient.CodeAccountKeyRequired || code == subhubclient.CodeCrossAccountDenied
	case http.StatusTooManyRequests:
		return code == subhubclient.CodeAccountQuotaExhausted || code == subhubclient.CodeModelQuotaExhausted ||
			code == subhubclient.CodeRateLimited
	case 0, http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity,
		http.StatusUpgradeRequired:
		return true
	}
	return status >= 500
}

func isHubCapacity(status int32, code string) bool {
	return status == http.StatusUpgradeRequired || code == subhubclient.CodeLocalCapacity ||
		code == subhubclient.CodeLocalWSCapacity || code == subhubclient.CodeWebSocketDisabled
}

// classifyCodexError judges the failures the shared classifier does not know; false leaves the
// failure to it.
func (s *Service) classifyCodexError(
	ctx context.Context,
	in *pluginv1.ClassifyErrorRequest,
	e subhubclient.StandardError,
	now time.Time,
) (*pluginv1.ClassifyErrorResponse, bool) {
	if isErrorFrame(in, e) {
		return s.classifyErrorFrame(ctx, in, e, now)
	}
	status, id := in.GetStatus(), in.GetAccount().GetId()
	if status > 0 && slices.Contains(wsSessionCodes, e.Code) {
		resp := withClientCode(codexPolicy.Classify(now, in), e)
		resp.LocalFailure = true
		return resp, true
	}
	if isHubCapacity(status, e.Code) {
		return nil, false
	}
	if rule, code, ok := forbiddenRule(in, e); ok {
		return classifyByRule(in, e, rule, code, now), true
	}
	if rule, ok := modelNotFoundRule(in, e); ok {
		return classifyByRule(in, e, rule, e.Code, now), true
	}
	if resp, ok := s.classifyRateLimitShield(in, e, id, now); ok {
		return resp, true
	}
	if isHubStandard(status, e.Code) {
		if status == http.StatusTooManyRequests && e.Code == subhubclient.CodeAccountQuotaExhausted {
			s.MarkCreditsExhausted(ctx, id)
		}
		return nil, false
	}
	if status == http.StatusTooManyRequests {
		return s.classifyLimit429(ctx, in, e, id, now), true
	}
	return withClientCode(codexPolicy.Classify(now, in), e), true
}

// isErrorFrame reports whether in is an error inside an answer that began with a 200 (an SSE
// "event: error", a response.failed or a WebSocket error), not a failure on the way to the hub.
// The core reports it with a 500 or 502 of its own when it read the stream to convert or collect
// it: OpenAI sends none of the errors frameStatus knows with those.
func isErrorFrame(in *pluginv1.ClassifyErrorRequest, e subhubclient.StandardError) bool {
	switch in.GetStatus() {
	case 0:
		return in.GetTransportError() == "" && len(in.GetBodyPrefix()) > 0
	case http.StatusInternalServerError, http.StatusBadGateway:
		return frameStatus(e) != 0
	}
	return false
}

// frameStatus is the status OpenAI answers with when it reports e outside of a stream, 0 for the
// codes that are not its own.
func frameStatus(e subhubclient.StandardError) int32 {
	_, refused := forbiddenRules[e.Code]
	switch {
	case slices.Contains(wsSessionCodes, e.Code):
		return http.StatusBadRequest
	case isUsageLimit(e):
		return http.StatusTooManyRequests
	case refused:
		return http.StatusForbidden
	}
	return 0
}

func isUsageLimit(e subhubclient.StandardError) bool {
	for _, code := range []string{e.Code, e.Type} {
		if code == codeCodexUsageLimit || code == codeUsageNotIncluded || code == codeSpendLimit || terminalQuota429Codes[code] {
			return true
		}
	}
	return false
}

// classifyErrorFrame judges OpenAI's own errors in a stream as if they had come with their
// status. The hub's, and those nobody knows, are the shared classifier's.
func (s *Service) classifyErrorFrame(ctx context.Context, in *pluginv1.ClassifyErrorRequest, e subhubclient.StandardError, now time.Time) (*pluginv1.ClassifyErrorResponse, bool) {
	if resp, ok := s.classifyRateLimitShield(in, e, in.GetAccount().GetId(), now); ok {
		return resp, true
	}
	st := frameStatus(e)
	if st == 0 {
		return nil, false
	}
	full := proto.CloneOf(in)
	full.Status = st
	resp, ok := s.classifyCodexError(ctx, full, e, now)
	if ok && resp.GetClientStatus() == 0 {
		resp.ClientStatus = st // the client's own answer began with a 200
	}
	return resp, ok
}

func classifyByRule(in *pluginv1.ClassifyErrorRequest, e subhubclient.StandardError, rule classify.Rule, code string, now time.Time) *pluginv1.ClassifyErrorResponse {
	resp := withClientCode(codexPolicy.With(rule).Classify(now, in), e)
	if clientCodeRE.MatchString(code) {
		resp.ClientErrorCode = code
	}
	if code == codeForbidden {
		resp.ClientMessage = "upstream account temporarily unavailable"
	}
	resp.AutomaticState = refusedState(rule, resp.GetReason())
	return resp
}

// classifyLimit429 judges OpenAI's own 429s: a used-up window or budget disables the account
// until it resets, unless Credits still pay for it.
func (s *Service) classifyLimit429(ctx context.Context, in *pluginv1.ClassifyErrorRequest, e subhubclient.StandardError, id int64, now time.Time) *pluginv1.ClassifyErrorResponse {
	if resp, ok := classifyImageRateLimit429(in, e, s.quotaHeaders, now); ok {
		return resp
	}
	l, ok := terminalLimit(in, e, s.quotaHeaders, now)
	if !ok {
		until, full := UsedUpUntil(s.quotaHeaders, in, now)
		if !full || s.creditsPayFor429(ctx, in, id, now) {
			return withClientCode(codexPolicy.Classify(now, in), e)
		}
		l = rateLimitWindow{reason: UsageLimitReason, until: until, src: "x-codex window reset"}
	}
	if isCreditsExhausted429(e) {
		s.MarkCreditsExhausted(ctx, id)
	}
	return withClientCode(classifyLimit(in, l, now), e)
}

func (s *Service) creditsPayFor429(ctx context.Context, in *pluginv1.ClassifyErrorRequest, id int64, now time.Time) bool {
	if id <= 0 {
		return false
	}
	if s.needsPolicySync([]int64{id}, now) {
		s.SyncAccountPolicies(ctx)
	}
	return s.ResolvePolicy(id).EffectiveAutoCredits && s.hasUsableCreditsFor429(ctx, id, in.GetHeaders())
}

func isCreditsExhausted429(e subhubclient.StandardError) bool {
	return e.Type == codeCodexUsageLimit || e.Code == codeCodexUsageLimit ||
		e.Type == codeInsufficientQuota || e.Code == "credit_balance_exhausted"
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

func withClientCode(resp *pluginv1.ClassifyErrorResponse, e subhubclient.StandardError) *pluginv1.ClassifyErrorResponse {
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
	return resp
}

func classifyErrorType(in *classify.Input) string {
	switch {
	case in.Status == http.StatusForbidden:
		return "permission_error"
	case in.Status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case in.Status >= 500:
		return "server_error"
	case strings.HasSuffix(in.Error.Type, "_error"):
		return in.Error.Type
	default:
		return "invalid_request_error"
	}
}
