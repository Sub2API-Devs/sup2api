package acp

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	reAccountPUP      = regexp.MustCompile(`(?i)account restrictions?\s+for\s+Prohibited Use Policy|Prohibited Use Policy\s*\(PUP\)\s*violations?|blocked due to (?:the )?account restrictions`)
	reContentSafety   = regexp.MustCompile(`(?i)blocked by content safety filters|blocked by Gemini's filters|^\s*The prompt could not be submitted|Generative AI Prohibited Use policy|prompt contains sensitive words`)
	reVerifySoft      = regexp.MustCompile(`(?i)^\s*⚠?\s*Verification Required\s*$|Verify your account to continue|not eligible for antigravity`)
	reDisabledSvc     = regexp.MustCompile(`(?i)service has been disabled in this account|violation of terms of service|account has been (?:disabled|suspended)`)
	reLicenseMissing  = regexp.MustCompile(`(?i)do not have a valid license|\(#3501\)`)
	reIndividualQuota = regexp.MustCompile(`(?i)individual quota reached|upgrade your subscription to increase your limits`)
	reResetIn         = regexp.MustCompile(`(?i)resets?\s+in\s+(?:(\d+)\s*d)?\s*(?:(\d+)\s*h)?\s*(?:(\d+)\s*m)?\s*(?:(\d+)\s*s)?`)
	reProxyNetErr     = regexp.MustCompile(`(?i)Bad Gateway|session ended|exit node not found|HTTP\s+522|ProxyConnect|proxyconnect\s+tcp|socks connect|general SOCKS server failure|Proxy Authentication Required|token (?:refresh|validation) failed due to network error`)
	reInvalidGrant    = regexp.MustCompile(`(?i)oauth2:\s*"?invalid_grant"?|\binvalid_grant\b|token has been expired or revoked|saved token invalid:\s*oauth2:`)
	reLogPermDenied   = regexp.MustCompile(`(?i)Run:\s*attempt\s+\d+\s+failed[^\n]*(?:PermissionDenied|HTTP\s+403)`)
	reLogUnauth       = regexp.MustCompile(`(?i)Run:\s*attempt\s+\d+\s+failed[^\n]*(?:Unauthenticated|HTTP\s+401)`)
	reLog429Retry     = regexp.MustCompile(`(?i)Run:\s*attempt\s+[2-9]\s+failed[^\n]*(?:ResourceExhausted|HTTP\s+429)`)
	reVerifyURLInLog  = regexp.MustCompile(`https://accounts\.google\.com/[^\s"'\\<>]+`)
)

var cannedPrefixes = []string{
	"⚠",
	"the prompt could not be submitted",
	"your prompt contains sensitive words",
	"prompt contains sensitive words",
	"verification required",
	"verify your account",
	"prohibited_content",
	"request is blocked due to the account restrictions",
}

// ACPError carries classified failure metadata from `agy acp` stdio or `gw/acp.log` so engine maps it accurately.
type ACPError struct {
	Status           int
	ReasonCode       string
	Message          string
	VerifyURL        string
	RetryAfterSec    int
	ProxyUnreachable bool
	AuthRevoked      bool
	ContentBlocked   bool
}

func (e *ACPError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("acp HTTP %d (%s): %s", e.Status, e.ReasonCode, e.Message)
}

// CouldBeCanned reports whether the leading text of a turn might be a canned `agy` soft-error banner.
func CouldBeCanned(text string) bool {
	trimmed := strings.ToLower(strings.TrimLeft(text, " \t\r\n"))
	if trimmed == "" {
		return true
	}
	for _, p := range cannedPrefixes {
		if strings.HasPrefix(trimmed, p) || strings.HasPrefix(p, trimmed) {
			return true
		}
	}
	return false
}

// DetectSoftError inspects the leading text of an ACP turn for canned soft errors before HTTP 200 is committed.
func DetectSoftError(text, accountDir string, sinceOffset int64) *ACPError {
	head := text
	if len(head) > 600 {
		head = head[:600]
	}
	if strings.TrimSpace(head) == "" {
		return nil
	}
	if reAccountPUP.MatchString(head) {
		return &ACPError{Status: 403, ReasonCode: "PUP_ACCOUNT_RESTRICTED", Message: clipText(head, 260)}
	}
	if reContentSafety.MatchString(head) {
		return &ACPError{Status: 400, Message: clipText(head, 220), ContentBlocked: true}
	}
	if reVerifySoft.MatchString(head) {
		return &ACPError{
			Status:     403,
			ReasonCode: "VALIDATION_REQUIRED",
			Message:    clipText(head, 200),
			VerifyURL:  ExtractVerifyURLFromLog(accountDir, head, sinceOffset),
		}
	}
	if reIndividualQuota.MatchString(head) {
		return &ACPError{
			Status:        429,
			ReasonCode:    "ACCOUNT_QUOTA_EXHAUSTED",
			Message:       clipText(head, 240),
			RetryAfterSec: max(parseResetSeconds(head), 1800),
		}
	}
	if strings.HasPrefix(strings.TrimSpace(head), "⚠") {
		return ClassifyACPTextError(clipText(head, 260), accountDir, sinceOffset)
	}
	return nil
}

// ClassifyACPTextError maps an ACP JSON-RPC error or `⚠ API error` banner into a typed ACPError,
// consulting gw/acp.log bytes written at or after sinceOffset when rawMsg is generic.
func ClassifyACPTextError(rawMsg, accountDir string, sinceOffset int64) *ACPError {
	msg := clipText(strings.TrimSpace(rawMsg), 360)
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "flags provided but not defined") || strings.Contains(lower, "unknown flag"):
		return &ACPError{Status: 502, Message: msg}
	case reAccountPUP.MatchString(msg):
		return &ACPError{Status: 403, ReasonCode: "PUP_ACCOUNT_RESTRICTED", Message: msg}
	case reVerifySoft.MatchString(msg) || strings.Contains(lower, "verification required") || strings.Contains(lower, "verify your account"):
		return &ACPError{Status: 403, ReasonCode: "VALIDATION_REQUIRED", Message: msg, VerifyURL: ExtractVerifyURLFromLog(accountDir, msg, sinceOffset)}
	case reDisabledSvc.MatchString(msg):
		return &ACPError{Status: 403, ReasonCode: "TOS_VIOLATION", Message: msg}
	case reLicenseMissing.MatchString(msg):
		return &ACPError{Status: 403, ReasonCode: "INELIGIBLE_ACCOUNT", Message: msg}
	case strings.Contains(lower, "location is not supported") || strings.Contains(lower, "unsupported_location"):
		return &ACPError{Status: 403, ReasonCode: "UNSUPPORTED_LOCATION", Message: msg}
	case reContentSafety.MatchString(msg):
		return &ACPError{Status: 400, Message: msg, ContentBlocked: true}
	case strings.Contains(lower, "unknown model") || strings.Contains(lower, "model not found") || strings.Contains(lower, "unsupported model"):
		return &ACPError{Status: 404, Message: msg}
	case strings.Contains(lower, "invalid_grant") || strings.Contains(lower, "unauthenticated") || strings.Contains(lower, "not logged in") || strings.Contains(lower, "authentication expired"):
		return &ACPError{Status: 401, ReasonCode: "AUTH_EXPIRED", Message: msg, AuthRevoked: reInvalidGrant.MatchString(msg)}
	case strings.Contains(lower, "individual quota") || strings.Contains(lower, "quota") || strings.Contains(lower, "resource_exhausted"):
		return &ACPError{Status: 429, ReasonCode: "RATE_LIMIT_EXCEEDED", Message: msg, RetryAfterSec: max(parseResetSeconds(msg), 60)}
	case strings.Contains(lower, "429") || strings.Contains(lower, "rate limit") || strings.Contains(lower, "capacity"):
		return &ACPError{Status: 429, Message: msg, RetryAfterSec: 30}
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline"):
		return &ACPError{Status: 504, Message: msg}
	default:
		if logErr := InspectLogDelta(accountDir, sinceOffset); logErr != nil {
			return logErr
		}
		return &ACPError{Status: 502, Message: msg}
	}
}

// InspectLogDelta reads bytes appended to gw/acp.log after sinceOffset and returns a fast-abort ACPError if detected.
func InspectLogDelta(accountDir string, sinceOffset int64) *ACPError {
	delta := readLogTailSince(accountDir, sinceOffset)
	if delta == "" {
		return nil
	}
	if reProxyNetErr.MatchString(delta) && !reInvalidGrant.MatchString(delta) {
		return &ACPError{
			Status:           502,
			ReasonCode:       "PROXY_UNREACHABLE",
			Message:          "Proxy gateway unreachable or timed out during ACP call / 代理连接不可达或超时",
			RetryAfterSec:    120,
			ProxyUnreachable: true,
		}
	}
	if reAccountPUP.MatchString(delta) {
		return &ACPError{Status: 403, ReasonCode: "PUP_ACCOUNT_RESTRICTED", Message: clipText(delta, 260)}
	}
	if reContentSafety.MatchString(delta) {
		return &ACPError{Status: 400, Message: clipText(delta, 240), ContentBlocked: true}
	}
	if reLogPermDenied.MatchString(delta) || strings.Contains(delta, `"VALIDATION_REQUIRED"`) {
		lower := strings.ToLower(delta)
		if strings.Contains(lower, "verify") || strings.Contains(lower, "validation_required") {
			return &ACPError{
				Status:     403,
				ReasonCode: "VALIDATION_REQUIRED",
				Message:    "Verify your account to continue.",
				VerifyURL:  ExtractVerifyURLFromLog(accountDir, delta, sinceOffset),
			}
		}
		if strings.Contains(lower, "tos_violation") || strings.Contains(lower, "terms of service") || strings.Contains(lower, "disabled") {
			return &ACPError{Status: 403, ReasonCode: "TOS_VIOLATION", Message: clipText(delta, 260)}
		}
		return &ACPError{Status: 403, ReasonCode: "INELIGIBLE_ACCOUNT", Message: clipText(delta, 260)}
	}
	if reLogUnauth.MatchString(delta) || reInvalidGrant.MatchString(delta) {
		return &ACPError{Status: 401, ReasonCode: "AUTH_EXPIRED", Message: clipText(delta, 240), AuthRevoked: true}
	}
	if reLog429Retry.MatchString(delta) {
		code := ""
		if strings.Contains(strings.ToLower(delta), "quotareset") || strings.Contains(strings.ToLower(delta), "rate_limit_exceeded") {
			code = "RATE_LIMIT_EXCEEDED"
		}
		return &ACPError{Status: 429, ReasonCode: code, Message: "Upstream HTTP 429 RESOURCE_EXHAUSTED", RetryAfterSec: 60}
	}
	return nil
}

// CurrentLogSize returns the current byte size of <accountDir>/gw/acp.log (0 when absent).
func CurrentLogSize(accountDir string) int64 {
	if accountDir == "" {
		return 0
	}
	st, err := os.Stat(filepath.Join(accountDir, "gw", "acp.log"))
	if err != nil {
		return 0
	}
	return st.Size()
}

// LogFileSize is an alias for CurrentLogSize.
func LogFileSize(accountDir string) int64 {
	return CurrentLogSize(accountDir)
}

// TruncateLogFile truncates <accountDir>/gw/acp.log in place so stale error banners never resurface.
func TruncateLogFile(accountDir string) {
	if strings.TrimSpace(accountDir) == "" {
		return
	}
	_ = os.Truncate(filepath.Join(accountDir, "gw", "acp.log"), 0)
}

// ExtractVerifyURLFromLog extracts the latest https://accounts.google.com/... URL from fallbackText or gw/acp.log after sinceOffset.
func ExtractVerifyURLFromLog(accountDir, fallbackText string, sinceOffset int64) string {
	if m := reVerifyURLInLog.FindString(fallbackText); m != "" {
		return strings.ReplaceAll(m, `\u0026`, "&")
	}
	tail := readLogTailSince(accountDir, sinceOffset)
	matches := reVerifyURLInLog.FindAllString(tail, -1)
	if len(matches) == 0 {
		return ""
	}
	return strings.ReplaceAll(matches[len(matches)-1], `\u0026`, "&")
}

func readLogTailSince(accountDir string, sinceOffset int64) string {
	if accountDir == "" {
		return ""
	}
	f, err := os.Open(filepath.Join(accountDir, "gw", "acp.log"))
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= sinceOffset {
		return ""
	}
	readLen := min(st.Size()-sinceOffset, 32768)
	buf := make([]byte, readLen)
	n, _ := f.ReadAt(buf, st.Size()-readLen)
	return string(buf[:max(n, 0)])
}

func parseResetSeconds(text string) int {
	m := reResetIn.FindStringSubmatch(text)
	if len(m) != 5 {
		return 0
	}
	d, _ := strconv.Atoi(m[1])
	h, _ := strconv.Atoi(m[2])
	mi, _ := strconv.Atoi(m[3])
	s, _ := strconv.Atoi(m[4])
	tot := d*86400 + h*3600 + mi*60 + s
	if tot > 0 {
		return tot + 5
	}
	return 0
}

func clipText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit]
}
