package acp

import (
	"regexp"
	"strings"
)

// softErrorHead is how much of an answer is held back while it still looks like one of agy's error banners.
const softErrorHead = 400

// cannedPrefixes start the banners agy prints as if they were the model's answer.
var cannedPrefixes = []string{
	"⚠",
	"the prompt could not be submitted",
	"your prompt contains sensitive words",
	"prompt contains sensitive words",
	"verification required",
	"verify your account",
	"prohibited_content",
	"request is blocked due to the account restrictions",
	"service has been disabled in this account",
	"this service has been disabled in this account",
	"individual quota reached",
}

var reAPIErrorBanner = regexp.MustCompile(`(?i)API error|execution terminated|quota|exhausted|\b429\b`)

// CouldBeCanned reports whether the leading text of a turn might be a canned `agy` soft-error banner.
func CouldBeCanned(text string) bool {
	trimmed := strings.ToLower(strings.TrimLeft(text, " \t\r\n"))
	for _, p := range cannedPrefixes {
		if strings.HasPrefix(trimmed, p) || strings.HasPrefix(p, trimmed) {
			return true
		}
	}
	return false
}

// DetectSoftError inspects the leading text of an ACP turn for canned soft errors before HTTP 200 is committed.
func DetectSoftError(text, accountDir string, sinceOffset int64) *ACPError {
	return detectSoftError(text, logScope{dir: accountDir, since: sinceOffset})
}

// detectSoftError never trusts the answer alone: a prompt can make the model print any banner, and a verdict on the
// account would then let one caller disable the whole pool. The log has to show the upstream error behind it.
func detectSoftError(text string, scope logScope) *ACPError {
	head := unescapeURLs(clipText(strings.TrimSpace(text), 600))
	if !isBanner(head) {
		return nil
	}
	if reContentSafety.MatchString(head) && !reAccountPUP.MatchString(head) {
		return &ACPError{Status: 400, Message: clipText(head, 220), ContentBlocked: true} // rejects this request only
	}
	evidence := scope.scan()
	if evidence.severity == severityNone || (evidence.severity == severityTransient && !reAPIErrorBanner.MatchString(head)) {
		return nil
	}
	found, phrase := evidence.err, reasonFromPhrase(head)
	switch {
	case phrase != "" && found.Status == 502 && found.ReasonCode == "UNKNOWN":
		return forbiddenError(head, scope) // the log proves the 403, the banner names its reason
	case phrase != "" && found.Status != 403 && found.Status != 401 && !found.ProxyUnreachable:
		return nil
	case found.Status == 429 && reIndividualQuota.MatchString(head):
		return rateLimitError(head, true)
	default:
		return found
	}
}

func isBanner(head string) bool {
	lower := strings.ToLower(head)
	for _, p := range cannedPrefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}
