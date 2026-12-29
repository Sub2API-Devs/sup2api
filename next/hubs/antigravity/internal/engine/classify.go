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

var knownReasonSet = map[string]bool{
	"GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT": true,
	"PUP_ACCOUNT_RESTRICTED":             true,
	"RESTRICTED_DASHER_USER":             true,
	"UNSUPPORTED_LOCATION":               true,
	"VALIDATION_REQUIRED":                true,
	"RESTRICTED_NETWORK":                 true,
	"CONSUMER_SUSPENDED":                 true,
	"INELIGIBLE_ACCOUNT":                 true,
	"UNSUPPORTED_CLIENT":                 true,
	"PROXY_UNREACHABLE":                  true,
	"ACCOUNT_DISABLED":                   true,
	"SERVICE_DISABLED":                   true,
	"UNKNOWN_LOCATION":                   true,
	"NON_USER_ACCOUNT":                   true,
	"RESTRICTED_AGE":                     true,
	"TOS_VIOLATION":                      true,
	"DASHER_USER":                        true,
	"BYOID_USER":                         true,
	"UNKNOWN":                            true,
}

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
	reCapacity429       = regexp.MustCompile(`(?i)MODEL_CAPACITY_EXHAUSTED|\boverloaded\b|No capacity available`)
	reQuotaDetails429   = regexp.MustCompile(`(?i)QuotaFailure|quotaReset|retryDelay|quotaExceeded|RATE_LIMIT_EXCEEDED|quota_?metric`)
	reAccountQuota429   = regexp.MustCompile(`(?i)ACCOUNT_QUOTA_EXHAUSTED|individual quota reached|upgrade your subscription|weekly[ _-]*quota|weekly limit`)
	reRetryDelay        = regexp.MustCompile(`(?i)"(?:quotaResetDelay|retryDelay)"\s*:\s*"([^"]{1,64})"`)
	reQuotaResetTime    = regexp.MustCompile(`(?i)"quotaResetTimeStamp"\s*:\s*"([^"]{1,64})"`)
	reLocationMessage   = regexp.MustCompile(`(?i)User location is not supported`)
	reAPINotEnabled     = regexp.MustCompile(`(?i)has not been used in project|API has not been enabled`)
)

// defaultTOSAppealURL is where a disabled Google account is appealed when the upstream names no page.
const defaultTOSAppealURL = "https://forms.gle/hGzM9MEUv2azZsrb9"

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
	ExplicitAppeal   string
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

// ClassifyFailure maps a failure of Google Cloud Code / Antigravity to the standard error contract and to what it
// means for the account.
func ClassifyFailure(in FailureInput) *ClassifiedFailure {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	// A page or challenge of a proxy on the way: nothing written in it is a verdict on the account.
	fromProxy := hubcore.IsProxyHTML403(in.Status, in.ContentType, in.Body) || hubcore.IsProxyChallenge403(in.Status, in.Headers, in.Body)
	if in.ExplicitReason == "" && fromProxy {
		return &ClassifiedFailure{
			ReasonCode: "PROXY_HTML_403",
			HubErr:     hubcore.NewProxyHTML403Error("", max(in.RetryAfterHint, 60)),
		}
	}
	reasonCode := cmp.Or(strings.ToUpper(strings.TrimSpace(in.ExplicitReason)), ExtractReasonCode(in.Status, in.Body))
	if in.ProxyUnreachable || reasonCode == "PROXY_UNREACHABLE" {
		return classifyProxyFailure("PROXY_UNREACHABLE", extractUpstreamMessage(in.Body), max(in.RetryAfterHint, 120))
	}
	// PUP restrictions can arrive on 400 or 403. On a 400 only the reason field counts: the message may quote the request.
	if reasonCode == "PUP_ACCOUNT_RESTRICTED" ||
		(in.Status == http.StatusForbidden && reAccountPUPText.MatchString(extractUpstreamMessage(in.Body))) {
		return classifyBannedAccount("PUP_ACCOUNT_RESTRICTED", in)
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
	case in.Status > http.StatusBadRequest && in.Status < http.StatusInternalServerError:
		msg := cmp.Or(extractUpstreamMessage(in.Body), "Invalid upstream request / 上游请求参数无效")
		return &ClassifiedFailure{
			HubErr:        &hubcore.HubError{HTTPStatus: in.Status, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeInvalidRequest, Message: msg},
			IsClientFault: hubcore.IsClientFaultStatus(in.Status),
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
		apiNotEnabled := reasonCode == "SERVICE_DISABLED" && reAPINotEnabled.MatchString(extractUpstreamMessage(in.Body))
		if BanReasonCodes[reasonCode] && !apiNotEnabled {
			return classifyBannedAccount(reasonCode, in)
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

func classifyBannedAccount(banCode string, in FailureInput) *ClassifiedFailure {
	appealURL, _, upMsg := ExtractBanAndVerifyDetails(in.Body)
	cleanAppeal := cmp.Or(SanitizeHTTPSURL(in.ExplicitAppeal), appealURL)
	if cleanAppeal == "" && banCode == "TOS_VIOLATION" {
		cleanAppeal = defaultTOSAppealURL
	}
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
	if reLocationMessage.MatchString(msg) {
		return classifyProxyFailure("UNSUPPORTED_LOCATION", msg, 1800)
	}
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
	if bodyRA := parseBodyRetrySeconds(in.Body, now); bodyRA > ra {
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
	// A model without free capacity is congestion on Google's side, though it comes with the same details as a quota.
	congested := reCapacity429.Match(in.Body)
	if !congested && (strings.EqualFold(in.ExplicitReason, "RATE_LIMIT_EXCEEDED") || reQuotaDetails429.Match(in.Body)) {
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
