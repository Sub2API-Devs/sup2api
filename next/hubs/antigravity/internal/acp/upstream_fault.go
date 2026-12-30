package acp

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// An error of Google quotes what the caller sent: `HTTP 400 INVALID_ARGUMENT: invalid value "ACCOUNT_DISABLED"`. What
// such an error is about is therefore only read from where the upstream itself speaks: the status that comes first and
// the fields of the error document.

// upstreamFault is an error text taken apart.
type upstreamFault struct {
	status  int    // the error's own status, or 0 when it names none
	lead    string // what comes before the status, without quotations
	message string // what comes after it, or the message of the document
	google  bool   // the status goes by a name of Google's APIs, which the OAuth endpoint does not use
	reason  string // the reason field of the document
}

var (
	reQuoted    = regexp.MustCompile("\"(?:[^\"\\\\]|\\\\.)*\"|`[^`]*`")
	reOwnStatus = regexp.MustCompile(`(?i)\bHTTP(?:/\d\S*)?[\s:]+(\d{3})\b` +
		`|\b(?:status(?:[ _]?code)?|code|error)\s*[:=]?\s*\(?(\d{3})\b` +
		`|(?:^|[(:]\s*)([45]\d\d)(?:\s*:|\s+(?-i:[A-Z]))` +
		`|\b(invalid[ _]?argument|failed_?precondition|bad request|permission_?denied|unauthenticated|resource_?exhausted)\b` +
		`|\bcode\s*=\s*(unavailable|internal|unknown|deadlineexceeded|notfound|aborted|canceled)\b`)
	// reStatusWords is what may stand between a status and the message or document that belongs to it.
	reStatusWords = regexp.MustCompile(`(?i)^(?:[\s:;,.()\[\]=-]+|invalid[ _]?argument|failed_?precondition|bad request|desc\b|status\b|code\b|error\b|400\b|response\b)*`)
	reOAuthMarker = regexp.MustCompile(`(?i)\boauth2:|token (?:refresh|exchange|validation) failed`)
	reOAuthFirst  = regexp.MustCompile(`(?i)^(?:oauth2:|token (?:refresh|exchange|validation) failed)`)
	reGoogleName  = regexp.MustCompile(`(?i)invalid[ _]?argument|failed_?precondition`)
	reOwnLocation = regexp.MustCompile(`(?i)User location is not supported`)
	// For a document that is cut off. An escaped quotation mark belongs to a message.
	reDocStatus = regexp.MustCompile(`(?:^|[^\\])"(?:code|status)"\s*:\s*"?(\w+)`)
	reDocReason = regexp.MustCompile(`(?:^|[^\\])"reason"\s*:\s*"([A-Z_]+)"`)
)

var statusNames = map[string]int{
	"invalidargument": 400, "failedprecondition": 400, "badrequest": 400, "unauthenticated": 401, "permissiondenied": 403,
	"notfound": 404, "aborted": 409, "resourceexhausted": 429, "canceled": 499, "unknown": 500, "internal": 500,
	"unavailable": 503, "deadlineexceeded": 504,
}

func statusNamed(name string) int {
	if code, err := strconv.Atoi(name); err == nil && code >= 100 && code < 600 {
		return code
	}
	return statusNames[strings.NewReplacer("_", "", " ", "").Replace(strings.ToLower(name))]
}

// leadingErrorStatus returns the HTTP status an error text states as its own, or 0. A status it merely quotes does
// not count.
func leadingErrorStatus(text string) int { return readFault(text).status }

func readFault(text string) upstreamFault {
	plain := reQuoted.ReplaceAllStringFunc(text, func(q string) string { return strings.Repeat(" ", len(q)) })
	at := strings.IndexByte(plain, '{')
	head := plain
	if at >= 0 {
		head = plain[:at]
	}
	hit := reOwnStatus.FindStringSubmatchIndex(head)
	if hit == nil {
		if at < 0 {
			return upstreamFault{}
		}
		return readDocument(text[at:])
	}
	fault := upstreamFault{lead: head[:hit[0]]}
	end := hit[1]
	for i := 2; i < len(hit); i += 2 {
		if hit[i] >= 0 {
			fault.status, end = statusNamed(head[hit[i]:hit[i+1]]), hit[i+1]
		}
	}
	if reProxyNetErr.MatchString(fault.lead) { // `proxyconnect tcp: Bad Request` is the proxy speaking
		return upstreamFault{}
	}
	end += len(reStatusWords.FindString(text[end:]))
	fault.message, fault.google = plain[end:], reGoogleName.MatchString(text[hit[0]:end])
	if !strings.HasPrefix(text[end:], "{") { // a document further on is part of a message, which may quote the caller
		return fault
	}
	if doc := readDocument(text[end:]); doc.status == 0 || doc.status == fault.status { // else it is a quotation itself
		fault.message, fault.reason = doc.message, doc.reason
	}
	return fault
}

// readDocument reads the JSON error text begins with. In logs its quotation marks may be escaped once more.
func readDocument(text string) upstreamFault {
	if strings.HasPrefix(strings.TrimLeft(text[1:], " \t\r\n"), `\`) {
		text = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\n`, " ").Replace(text)
	}
	var doc map[string]any
	if json.NewDecoder(strings.NewReader(text)).Decode(&doc) != nil {
		var out upstreamFault
		if hit := reDocStatus.FindStringSubmatch(text); hit != nil {
			out.status = statusNamed(hit[1])
		}
		if hit := reDocReason.FindStringSubmatch(text); hit != nil {
			out.reason = hit[1]
		}
		return out
	}
	if inner, ok := doc["error"].(map[string]any); ok {
		doc = inner
	}
	out := upstreamFault{status: documentStatus(doc), reason: documentReason(doc)}
	for _, key := range []string{"message", "details", "detail", "error"} {
		wrapped, _ := doc[key].(string)
		if out.status == 0 && wrapped != "" { // {"details": "rpc error: code = InvalidArgument desc = ..."}
			out = readFault(wrapped)
		} else if out.message == "" {
			out.message = reQuoted.ReplaceAllString(wrapped, " ")
		}
	}
	return out
}

func documentStatus(doc map[string]any) int {
	for _, key := range []string{"code", "status"} {
		switch v := doc[key].(type) {
		case float64:
			if v >= 100 && v < 600 {
				return int(v)
			}
		case string:
			if status := statusNamed(v); status != 0 {
				return status
			}
		}
	}
	return 0
}

func documentReason(doc map[string]any) string {
	if reason, _ := doc["reason"].(string); reason != "" {
		return reason
	}
	details, _ := doc["details"].([]any)
	for _, item := range details {
		detail, _ := item.(map[string]any)
		if reason, _ := detail["reason"].(string); reason != "" {
			return reason
		}
	}
	return ""
}

// classifyOwn400 maps text whose own status is 400, and returns nil for every other. Nothing but a reason field, a
// refused OAuth grant or Google's answer to an unsupported location says anything about the account or its proxy.
func classifyOwn400(text string, scope logScope) *ACPError {
	fault := readFault(text)
	if fault.status != http.StatusBadRequest {
		return nil
	}
	message := clipText(text, 360)
	switch {
	case reInvalidGrant.MatchString(text) && (reOAuthMarker.MatchString(fault.lead) || (!fault.google && reOAuthFirst.MatchString(fault.message))):
		return &ACPError{Status: 401, ReasonCode: "AUTH_EXPIRED", Message: message, AuthRevoked: true}
	case fault.reason != "UNKNOWN" && slices.Contains(reasonCodes, fault.reason):
		return forbiddenFor(fault.reason, text, scope)
	case reOwnLocation.MatchString(fault.message):
		return forbiddenFor("UNSUPPORTED_LOCATION", text, scope)
	case reContentSafety.MatchString(text):
		return &ACPError{Status: 400, Message: message, ContentBlocked: true}
	default:
		return &ACPError{Status: 400, Message: message}
	}
}
