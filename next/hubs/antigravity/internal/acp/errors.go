package acp

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ACPError carries classified failure metadata from `agy acp` stdio or `gw/acp.log` so engine maps it accurately.
type ACPError struct {
	Status           int
	ReasonCode       string
	Message          string
	VerifyURL        string
	AppealURL        string
	RetryAfterSec    int
	ProxyUnreachable bool
	AuthRevoked      bool
	ContentBlocked   bool
	AccountState            // what agy found out before the turn failed
	RefusedWorker    uint64 // the worker whose credentials Google refused, for TurnInput.RefusedWorker

	cause error
}

func (e *ACPError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("acp HTTP %d (%s): %s", e.Status, e.ReasonCode, e.Message)
}

func (e *ACPError) Unwrap() error { return e.cause }

// reasonCodes lists the official reason codes, longest first so that DASHER_USER never shadows RESTRICTED_DASHER_USER.
var reasonCodes = []string{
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

var (
	reAccountPUP      = regexp.MustCompile(`(?i)account restrictions?\s+for\s+Prohibited Use Policy|Prohibited Use Policy\s*\(PUP\)\s*violations?|blocked due to (?:the )?account restrictions`)
	reContentSafety   = regexp.MustCompile(`(?i)blocked by content safety filters|blocked by Gemini's filters|^\s*⚠?\s*The prompt could not be submitted|Generative AI Prohibited Use policy|prompt contains sensitive words`)
	reVerify          = regexp.MustCompile(`(?i)verification required|verify your account|not eligible for antigravity`)
	reDisabledSvc     = regexp.MustCompile(`(?i)service has been disabled in this account|violation of (?:the )?terms of service|account has been (?:disabled|suspended)`)
	reLicenseMissing  = regexp.MustCompile(`(?i)do not have a valid license|#3501\b`)
	reLocation        = regexp.MustCompile(`(?i)location is not supported`)
	reIndividualQuota = regexp.MustCompile(`(?i)individual quota|upgrade your subscription to increase your limits`)
	reModelQuota      = regexp.MustCompile(`(?i)quota_?reset|quota will reset|RATE_LIMIT_EXCEEDED`)
	reCapacity        = regexp.MustCompile(`(?i)capacity|overloaded`)
	reProxyNetErr     = regexp.MustCompile(`(?i)Bad Gateway|session ended|exit node not found|HTTP\s+522|proxyconnect|socks connect|general SOCKS server failure|Proxy Authentication Required|token (?:refresh|validation) failed due to network error`)
	reInvalidGrant    = regexp.MustCompile(`(?i)\binvalid_grant\b|token has been expired or revoked|saved token invalid:\s*oauth2:`)
	reForbidden       = regexp.MustCompile(`(?i)PermissionDenied|PERMISSION_DENIED|\bHTTP(?:/\d\S*)?\s+403\b|"(?:code|status)":\s*403\b`)
	reTooMany         = regexp.MustCompile(`\b429\b`)
	reBareForbidden   = regexp.MustCompile(`\b403\b`)
	reUnauthenticated = regexp.MustCompile(`(?i)Unauthenticated|\bHTTP(?:/\d\S*)?\s+401\b`)
	reBadRequest      = regexp.MustCompile(`(?i)invalid[ _]argument|bad request|\(code 400\)`)
	reVerifyURL       = regexp.MustCompile(`https://accounts\.google\.com/[^\s"'\\<>]+`)
	reAppealURL       = regexp.MustCompile(`https://(?:forms\.gle/[A-Za-z0-9_-]+|support\.google\.com/[^\s"'\\<>]+|docs\.google\.com/forms/[^\s"'\\<>]+)`)
	reUnicodeEscape   = regexp.MustCompile(`\\+u00(26|3[dD]|3[fF]|2[fF])`)

	reResetPhrase = regexp.MustCompile(`(?i)(?:resets?\s+(?:in|after)|(?:quotaResetDelay|retryDelay)\\*"?\s*[:=]\s*\\*"?)\s*((?:\d+(?:\.\d+)?\s*(?:milliseconds?|ms|days?|hours?|hrs?|minutes?|mins?|seconds?|secs?|[dhms])\s*)+)`)
	reDuration    = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(milliseconds?|ms|[dhms])`)
)

// ClassifyACPTextError maps an ACP JSON-RPC error or `⚠ API error` banner into a typed ACPError,
// consulting gw/acp.log bytes written at or after sinceOffset when rawMsg is generic.
func ClassifyACPTextError(rawMsg, accountDir string, sinceOffset int64) *ACPError {
	return classifyText(rawMsg, logScope{dir: accountDir, since: sinceOffset})
}

// classifyFailure classifies a failed call. The log knows the upstream error that agy condenses in its reply.
func classifyFailure(rawMsg string, scope logScope) *ACPError {
	if found := scope.failure(); found != nil {
		return found
	}
	return classifyText(rawMsg, scope)
}

func classifyText(rawMsg string, scope logScope) *ACPError {
	full := unescapeURLs(strings.TrimSpace(rawMsg))
	msg, lower := clipText(full, 360), strings.ToLower(full)
	if own := classifyOwn400(full, scope); own != nil {
		return own
	}
	switch {
	case containsAny(lower, "flags provided but not defined", "unknown flag", "usage of agy:"):
		return &ACPError{Status: 502, Message: msg}
	case reForbidden.MatchString(full) || reasonCodeIn(full) != "":
		return forbiddenError(full, scope)
	case reAccountPUP.MatchString(full), reVerify.MatchString(full), reDisabledSvc.MatchString(full),
		reLicenseMissing.MatchString(full), reLocation.MatchString(full):
		return forbiddenError(full, scope)
	case reContentSafety.MatchString(full):
		return &ACPError{Status: 400, Message: msg, ContentBlocked: true}
	case containsAny(lower, "unknown model", "model not found", "unsupported model"):
		return &ACPError{Status: 404, Message: msg}
	case reInvalidGrant.MatchString(full) || containsAny(lower, "unauthenticated", "not logged in", "authentication expired", "authentication required"):
		return &ACPError{Status: 401, ReasonCode: "AUTH_EXPIRED", Message: msg, AuthRevoked: reInvalidGrant.MatchString(full)}
	case reTooMany.MatchString(full) || containsAny(lower, "quota", "resource_exhausted", "resourceexhausted", "rate limit", "rate_limit", "capacity", "overloaded"):
		return rateLimitError(full, containsAny(lower, "quota", "resource_exhausted"))
	case reBadRequest.MatchString(full):
		return &ACPError{Status: 400, Message: msg}
	case reProxyNetErr.MatchString(full):
		return proxyError()
	case containsAny(lower, "timeout", "deadline"):
		return &ACPError{Status: 504, Message: msg}
	}
	if found := scope.failure(); found != nil {
		return found
	}
	return &ACPError{Status: 502, Message: msg}
}

// forbiddenError maps text known to describe a 403. Only a reason that is actually named blames the account.
func forbiddenError(text string, scope logScope) *ACPError {
	if reHTMLPage.MatchString(text) { // a page of something on the way: Google answers in JSON
		return proxyError()
	}
	reason := reasonCodeIn(text)
	if reason == "" || reason == "UNKNOWN" {
		reason = reasonFromPhrase(text)
	}
	return forbiddenFor(reason, text, scope)
}

func forbiddenFor(reason, text string, scope logScope) *ACPError {
	out := &ACPError{Status: 403, ReasonCode: reason, Message: clipText(text, 260)}
	switch out.ReasonCode {
	case "":
		out.Status, out.ReasonCode = 502, "UNKNOWN"
	case "PROXY_UNREACHABLE":
		return proxyError()
	case "VALIDATION_REQUIRED":
		out.VerifyURL = cmp.Or(firstURL(reVerifyURL, text), scope.findURL(reVerifyURL))
	default:
		out.AppealURL = cmp.Or(firstURL(reAppealURL, text), scope.findURL(reAppealURL))
	}
	return out
}

func reasonFromPhrase(text string) string {
	switch {
	case reAccountPUP.MatchString(text):
		return "PUP_ACCOUNT_RESTRICTED"
	case reVerify.MatchString(text):
		return "VALIDATION_REQUIRED"
	case reDisabledSvc.MatchString(text):
		return "TOS_VIOLATION"
	case reLicenseMissing.MatchString(text):
		return "INELIGIBLE_ACCOUNT"
	case reLocation.MatchString(text):
		return "UNSUPPORTED_LOCATION"
	default:
		return ""
	}
}

// reasonCodeIn returns the official reason code named in text as a whole word.
func reasonCodeIn(text string) string {
	for _, code := range reasonCodes {
		if containsWord(text, code) {
			return code
		}
	}
	return ""
}

func containsWord(text, word string) bool {
	for from := 0; ; {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(word)
		if (start == 0 || !isCodeByte(text[start-1])) && (end == len(text) || !isCodeByte(text[end])) {
			return true
		}
		from = end
	}
}

func isCodeByte(b byte) bool {
	return b == '_' || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

// rateLimitError tells an exhausted account, an exhausted model and a busy upstream apart. quota says that text
// without a more specific hint still describes a quota.
func rateLimitError(text string, quota bool) *ACPError {
	out := &ACPError{Status: 429, Message: clipText(text, 360)}
	reset := parseResetSeconds(text)
	switch {
	case reIndividualQuota.MatchString(text):
		out.ReasonCode, out.RetryAfterSec = "ACCOUNT_QUOTA_EXHAUSTED", cmp.Or(reset, 1800)
	case reModelQuota.MatchString(text): // "exhausted your capacity on this model. Your quota will reset after 1h"
		out.ReasonCode, out.RetryAfterSec = "RATE_LIMIT_EXCEEDED", cmp.Or(reset, 60)
	case reCapacity.MatchString(text):
		out.RetryAfterSec = 30
	case quota:
		out.ReasonCode, out.RetryAfterSec = "RATE_LIMIT_EXCEEDED", cmp.Or(reset, 60)
	default:
		out.RetryAfterSec = cmp.Or(reset, 30)
	}
	return out
}

func proxyError() *ACPError {
	return &ACPError{
		Status:           502,
		ReasonCode:       "PROXY_UNREACHABLE",
		Message:          "Proxy gateway unreachable or timed out during ACP call / 代理连接不可达或超时",
		RetryAfterSec:    120,
		ProxyUnreachable: true,
	}
}

// parseResetSeconds reads "resets in 4 h 5 m", "reset after 4h32m10s" or `"retryDelay": "30s"`, plus a small margin.
func parseResetSeconds(text string) int {
	phrase := reResetPhrase.FindStringSubmatch(text)
	if phrase == nil {
		return 0
	}
	units := map[string]time.Duration{"d": 24 * time.Hour, "h": time.Hour, "m": time.Minute, "s": time.Second}
	var total time.Duration
	for _, m := range reDuration.FindAllStringSubmatch(phrase[1], -1) {
		value, _ := strconv.ParseFloat(m[1], 64)
		unit := time.Millisecond
		if len(m[2]) == 1 {
			unit = units[strings.ToLower(m[2])]
		}
		total += time.Duration(value * float64(unit))
	}
	if total <= 0 {
		return 0
	}
	return int(total/time.Second) + 5
}

// unescapeURLs restores the characters that JSON logging escapes inside URLs (\u0026 is &).
func unescapeURLs(text string) string {
	if !strings.Contains(text, `u00`) {
		return text
	}
	return reUnicodeEscape.ReplaceAllStringFunc(text, func(esc string) string {
		code, _ := strconv.ParseUint(esc[len(esc)-2:], 16, 8)
		return string(rune(code))
	})
}

func containsAny(text string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(text, n) {
			return true
		}
	}
	return false
}

// clipText shortens s to at most limit bytes without cutting a character in half.
func clipText(s string, limit int) string {
	if len(s) > limit {
		for limit > 0 && !utf8.RuneStart(s[limit]) {
			limit--
		}
		s = s[:limit]
	}
	return strings.ToValidUTF8(s, "")
}
