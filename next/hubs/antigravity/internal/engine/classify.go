package engine

import (
	"cmp"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// Ordered longest-first so RESTRICTED_DASHER_USER matches before DASHER_USER.
var orderedReasonCodes = []string{
	"GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT",
	"PUP_ACCOUNT_RESTRICTED",
	"RESTRICTED_DASHER_USER",
	"UNSUPPORTED_LOCATION",
	"VALIDATION_REQUIRED",
	"RESTRICTED_NETWORK",
	"CONSUMER_SUSPENDED",
	"INELIGIBLE_ACCOUNT",
	"UNSUPPORTED_CLIENT",
	"PROXY_UNREACHABLE",
	"ACCOUNT_DISABLED",
	"SERVICE_DISABLED",
	"UNKNOWN_LOCATION",
	"NON_USER_ACCOUNT",
	"RESTRICTED_AGE",
	"TOS_VIOLATION",
	"DASHER_USER",
	"BYOID_USER",
	"UNKNOWN",
}

var knownReasonSet = func() map[string]bool {
	m := make(map[string]bool, len(orderedReasonCodes))
	for _, c := range orderedReasonCodes {
		m[c] = true
	}
	return m
}()

// BanReasonCodes lists the 11 confirmed account ban / restriction reason codes that map to 403 account_banned.
var BanReasonCodes = map[string]bool{
	"TOS_VIOLATION":          true,
	"PUP_ACCOUNT_RESTRICTED": true,
	"ACCOUNT_DISABLED":       true,
	"SERVICE_DISABLED":       true,
	"CONSUMER_SUSPENDED":     true,
	"INELIGIBLE_ACCOUNT":     true,
	"NON_USER_ACCOUNT":       true,
	"RESTRICTED_AGE":         true,
	"DASHER_USER":            true,
	"RESTRICTED_DASHER_USER": true,
	"BYOID_USER":             true,
}

var (
	reAppealURLFallback = regexp.MustCompile(`https://(?:forms\.gle/[A-Za-z0-9_-]+|support\.google\.com/[^\s"'\\<>]+)`)
	reVerifyURLFallback = regexp.MustCompile(`https://(?:accounts\.google\.com/[^\s"'\\<>]+|console\.cloud\.google\.com/[^\s"'\\<>]+)`)
	reContentSafety400  = regexp.MustCompile(`(?i)\bCONTENT_SAFETY\b|\bPROHIBITED_CONTENT\b|\bSAFETY\b|blocked by content safety filters|blocked by Gemini's filters|Generative AI Prohibited Use policy|The prompt could not be submitted`)
	reAccountPUPText    = regexp.MustCompile(`(?i)account restrictions?\s+for\s+Prohibited Use Policy|Prohibited Use Policy\s*\(PUP\)\s*violations?|blocked due to (?:the )?account restrictions`)
	reQuotaDetails429   = regexp.MustCompile(`(?i)ErrorInfo|QuotaFailure|quotaReset|retryDelay|quotaExceeded|RATE_LIMIT_EXCEEDED|quota_?metric`)
	reAccountQuota429   = regexp.MustCompile(`(?i)ACCOUNT_QUOTA_EXHAUSTED|individual quota reached|upgrade your subscription|weekly[ _-]*quota|weekly limit`)
	reDurationSec       = regexp.MustCompile(`(?i)"(?:quotaResetDelay|retryDelay)"\s*:\s*"([0-9]+(?:\.[0-9]+)?)s"`)
)

// FailureInput describes an upstream HTTP response or transport/ACP failure for ClassifyFailure.
type FailureInput struct {
	Status           int
	ContentType      string
	Headers          http.Header
	Body             []byte
	UpstreamModel    string // verbatim X-Antigravity-Hub-Upstream-Model or fallback path model
	ProxyUnreachable bool
	ExplicitReason   string
	ExplicitVerify   string
	RetryAfterHint   int
	Now              time.Time
}

// ClassifiedFailure holds the mapped HubError and DB state transition instructions.
type ClassifiedFailure struct {
	HubErr        *hubcore.HubError
	ReasonCode    string
	NextStatus    string
	StatusReason  string
	VerifyURL     string
	AppealURL     string
	BanCode       string
	IsClientFault bool
}

// ClassifyFailure implements the 5-tier Google Cloud Code / Antigravity failure classification contract.
func ClassifyFailure(in FailureInput) *ClassifiedFailure {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	reasonCode := cmp.Or(strings.ToUpper(strings.TrimSpace(in.ExplicitReason)), ExtractReasonCode(in.Body))
	if in.ProxyUnreachable || reasonCode == "PROXY_UNREACHABLE" {
		return classifyProxyFailure("PROXY_UNREACHABLE", extractUpstreamMessage(in.Body), max(in.RetryAfterHint, 120))
	}

	// Account-level PUP restrictions can arrive on 400 or 403; intercept before client-fault 400 handling.
	if reasonCode == "PUP_ACCOUNT_RESTRICTED" || reAccountPUPText.Match(in.Body) {
		return classifyBannedAccount("PUP_ACCOUNT_RESTRICTED", in.Body)
	}

	switch {
	case in.Status == http.StatusUnauthorized:
		return classifyUnauthorized(in.Body)
	case in.Status == http.StatusForbidden:
		return classifyForbidden(in, reasonCode)
	case in.Status == http.StatusTooManyRequests:
		return classifyRateLimit(in, now)
	case in.Status == http.StatusBadRequest:
		return classifyBadRequest(in.Body)
	case hubcore.IsClientFaultStatus(in.Status):
		msg := cmp.Or(extractUpstreamMessage(in.Body), "Invalid upstream request / 上游请求参数无效")
		return &ClassifiedFailure{
			HubErr:        &hubcore.HubError{HTTPStatus: in.Status, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeInvalidRequest, Message: msg},
			IsClientFault: true,
		}
	default:
		return classifyServerFailure(in.Status, in.Body, reasonCode)
	}
}

func classifyProxyFailure(code, rawMsg string, retrySec int) *ClassifiedFailure {
	msg := cmp.Or(strings.TrimSpace(rawMsg), "Proxy or egress network failure / 代理或出口网络异常")
	return &ClassifiedFailure{
		ReasonCode: code,
		HubErr: &hubcore.HubError{
			HTTPStatus:    http.StatusBadGateway,
			RetryAfterSec: max(retrySec, 30),
			Type:          hubcore.TypeUpstream,
			Code:          hubcore.CodeProxyError,
			Message:       msg,
		},
	}
}

func classifyUnauthorized(body []byte) *ClassifiedFailure {
	msg := cmp.Or(extractUpstreamMessage(body), "Upstream Google OAuth authorization rejected or expired / Google OAuth 授权已失效或被撤销")
	return &ClassifiedFailure{
		ReasonCode:   "AUTH_EXPIRED",
		NextStatus:   "auth_expired",
		StatusReason: "upstream_auth_rejected: " + msg,
		HubErr: &hubcore.HubError{
			HTTPStatus: http.StatusUnauthorized,
			Type:       hubcore.TypeInvalidRequest,
			Code:       hubcore.CodeUpstreamAuthRejected,
			Message:    msg,
		},
	}
}

func classifyForbidden(in FailureInput, reasonCode string) *ClassifiedFailure {
	if reasonCode == "" && hubcore.IsProxyHTML403(in.Status, in.ContentType, in.Body) {
		return &ClassifiedFailure{
			ReasonCode: "PROXY_HTML_403",
			HubErr:     hubcore.NewProxyHTML403Error("", max(in.RetryAfterHint, 60)),
		}
	}
	if reasonCode == "" && containsVerifyPrompt(in.Body) {
		reasonCode = "VALIDATION_REQUIRED"
	}
	switch reasonCode {
	case "RESTRICTED_NETWORK", "UNSUPPORTED_LOCATION", "UNKNOWN_LOCATION":
		msg := cmp.Or(extractUpstreamMessage(in.Body), "Egress IP or location is restricted ("+reasonCode+") / 出口 IP 或地区受限")
		return classifyProxyFailure(reasonCode, msg, max(in.RetryAfterHint, 1800))
	case "VALIDATION_REQUIRED":
		return classifyVerificationRequired(in.Body, in.ExplicitVerify)
	case "GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT", "UNSUPPORTED_CLIENT", "UNKNOWN", "":
		rc := cmp.Or(reasonCode, "UNKNOWN")
		msg := cmp.Or(extractUpstreamMessage(in.Body), "Upstream rejected client profile or returned unclassified 403 ("+rc+") / 上游拒绝当前客户端版本或返回未分类 403")
		return &ClassifiedFailure{
			ReasonCode: rc,
			HubErr: &hubcore.HubError{
				HTTPStatus:    http.StatusBadGateway,
				RetryAfterSec: 60,
				Type:          hubcore.TypeUpstream,
				Code:          hubcore.CodeUpstreamBadGateway,
				Message:       msg,
			},
		}
	default:
		if BanReasonCodes[reasonCode] {
			return classifyBannedAccount(reasonCode, in.Body)
		}
		return &ClassifiedFailure{
			ReasonCode: reasonCode,
			HubErr: &hubcore.HubError{
				HTTPStatus:    http.StatusBadGateway,
				RetryAfterSec: 60,
				Type:          hubcore.TypeUpstream,
				Code:          hubcore.CodeUpstreamBadGateway,
				Message:       cmp.Or(extractUpstreamMessage(in.Body), "Upstream returned 403 "+reasonCode),
			},
		}
	}
}

func classifyVerificationRequired(body []byte, explicitVerify string) *ClassifiedFailure {
	_, verifyURL, upMsg := ExtractBanAndVerifyDetails(body)
	cleanVerify := SanitizeHTTPSURL(cmp.Or(explicitVerify, verifyURL))
	msg := cmp.Or(upMsg, "Google requires interactive account verification / Google 要求账号完成二次身份验证")
	return &ClassifiedFailure{
		ReasonCode:   "VALIDATION_REQUIRED",
		NextStatus:   "error",
		StatusReason: "verification_required: " + msg,
		VerifyURL:    cleanVerify,
		HubErr: &hubcore.HubError{
			HTTPStatus: http.StatusForbidden,
			Type:       hubcore.TypeAccount,
			Code:       hubcore.CodeVerificationRequired,
			Message:    msg,
			VerifyURL:  cleanVerify,
		},
	}
}

func classifyBannedAccount(banCode string, body []byte) *ClassifiedFailure {
	appealURL, _, upMsg := ExtractBanAndVerifyDetails(body)
	cleanAppeal := SanitizeHTTPSURL(appealURL)
	msg := cmp.Or(upMsg, "Google account restricted or banned ("+banCode+") / Google 账号受限或已被封禁 ("+banCode+")")
	return &ClassifiedFailure{
		ReasonCode:   banCode,
		NextStatus:   "error",
		StatusReason: "account_banned (" + banCode + "): " + msg,
		BanCode:      banCode,
		AppealURL:    cleanAppeal,
		HubErr: &hubcore.HubError{
			HTTPStatus: http.StatusForbidden,
			Type:       hubcore.TypeAccount,
			Code:       hubcore.CodeAccountBanned,
			Message:    msg,
			AppealURL:  cleanAppeal,
		},
	}
}

func classifyBadRequest(body []byte) *ClassifiedFailure {
	msg := cmp.Or(extractUpstreamMessage(body), "Invalid request rejected by upstream / 请求被上游拒绝")
	if reContentSafety400.Match(body) {
		return &ClassifiedFailure{
			ReasonCode:    "CONTENT_POLICY_VIOLATION",
			IsClientFault: true,
			HubErr: &hubcore.HubError{
				HTTPStatus: http.StatusBadRequest,
				Type:       hubcore.TypeInvalidRequest,
				Code:       hubcore.CodeContentPolicyViolation,
				Message:    msg,
			},
		}
	}
	return &ClassifiedFailure{
		IsClientFault: true,
		HubErr: &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Type:       hubcore.TypeInvalidRequest,
			Code:       hubcore.CodeInvalidRequest,
			Message:    msg,
		},
	}
}

func classifyRateLimit(in FailureInput, now time.Time) *ClassifiedFailure {
	ra := in.RetryAfterHint
	if hdrRA := ParseRetryAfterHeader(in.Headers.Get("Retry-After"), now); hdrRA > 0 {
		ra = hdrRA
	}
	if bodyRA := parseBodyRetrySeconds(in.Body); bodyRA > ra {
		ra = bodyRA
	}
	msg := cmp.Or(extractUpstreamMessage(in.Body), "Upstream quota or rate limit reached / 上游触发配额或速率限制")

	if strings.EqualFold(in.ExplicitReason, "ACCOUNT_QUOTA_EXHAUSTED") || reAccountQuota429.Match(in.Body) {
		retrySec := cmp.Or(ra, 1800)
		return &ClassifiedFailure{
			ReasonCode:   "ACCOUNT_QUOTA_EXHAUSTED",
			NextStatus:   "rate_limited",
			StatusReason: "account_quota_exhausted: " + msg,
			HubErr: &hubcore.HubError{
				HTTPStatus:    http.StatusTooManyRequests,
				RetryAfterSec: retrySec,
				Type:          hubcore.TypeRateLimit,
				Code:          hubcore.CodeAccountQuotaExhausted,
				Message:       msg,
			},
		}
	}
	if strings.EqualFold(in.ExplicitReason, "RATE_LIMIT_EXCEEDED") || reQuotaDetails429.Match(in.Body) {
		retrySec := cmp.Or(ra, 60)
		return &ClassifiedFailure{
			ReasonCode: "MODEL_QUOTA_EXHAUSTED",
			HubErr:     hubcore.NewModelQuotaExhaustedError(in.UpstreamModel, msg, retrySec),
		}
	}
	retrySec := cmp.Or(ra, 15)
	return &ClassifiedFailure{
		ReasonCode:   "RATE_LIMITED",
		NextStatus:   "rate_limited",
		StatusReason: "rate_limited: " + msg,
		HubErr: &hubcore.HubError{
			HTTPStatus:    http.StatusTooManyRequests,
			RetryAfterSec: retrySec,
			Type:          hubcore.TypeRateLimit,
			Code:          hubcore.CodeRateLimited,
			Message:       msg,
		},
	}
}

func classifyServerFailure(status int, body []byte, reasonCode string) *ClassifiedFailure {
	if reasonCode == "RESTRICTED_NETWORK" || reasonCode == "UNSUPPORTED_LOCATION" || reasonCode == "UNKNOWN_LOCATION" {
		return classifyProxyFailure(reasonCode, extractUpstreamMessage(body), 1800)
	}
	msg := cmp.Or(extractUpstreamMessage(body), fmt.Sprintf("Upstream server error (HTTP %d) / 上游服务异常", max(status, 502)))
	if status == 529 {
		return &ClassifiedFailure{
			HubErr: &hubcore.HubError{HTTPStatus: http.StatusServiceUnavailable, RetryAfterSec: 15, Type: hubcore.TypeUpstream, Code: hubcore.CodeServerIsOverloaded, Message: msg},
		}
	}
	if status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout {
		return &ClassifiedFailure{
			HubErr: &hubcore.HubError{HTTPStatus: status, Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamUnavailable, Message: msg},
		}
	}
	return &ClassifiedFailure{
		HubErr: &hubcore.HubError{HTTPStatus: http.StatusBadGateway, Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamBadGateway, Message: msg},
	}
}
