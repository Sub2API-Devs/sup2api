package acp

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// maxLogScanBytes bounds how far back one scan of gw/acp.log goes.
const maxLogScanBytes = 1 << 20

var (
	reAttemptFailed = regexp.MustCompile(`(?i)Run:\s*attempt\s+\d+\s+failed`)
	reFirstAttempt  = regexp.MustCompile(`(?i)Run:\s*attempt\s+1\s+failed`)
	reExhausted     = regexp.MustCompile(`(?i)ResourceExhausted|RESOURCE_EXHAUSTED|\bHTTP(?:/\d\S*)?\s+429\b`)
	// reUpstreamError marks a line that reports an upstream failure rather than, say, echoing a prompt.
	reUpstreamError = regexp.MustCompile(`(?i)attempt\s+\d+\s+failed|PermissionDenied|PERMISSION_DENIED|InvalidArgument|INVALID_ARGUMENT|FAILED_PRECONDITION|PROHIBITED_CONTENT|\bHTTP(?:/\d\S*)?\s+4\d\d\b|\b40[03]\b|\berror\b|^\s*[EWF]\d{4}\s`)
	reLogHeader     = regexp.MustCompile(`^\s*[IWEF]\d{4}\s+\S+\s+(?:\d+\s+)?\S+:\d+\]\s*`)
)

// logScope is the part of an account's gw/acp.log that belongs to one call or turn. All sessions of an account write
// to the same file, so while several turns run a line only counts when it names this session.
type logScope struct {
	dir       string
	since     int64
	sessionID string

	// slot tells whether another turn of the account ran at any moment since the scope began; nil means none did.
	slot     *accountSlot
	shared   bool
	overlaps int64
}

// logSeverity orders the errors found in one scan: the most decisive line wins, not the first one.
type logSeverity int

const (
	severityNone      logSeverity = iota
	severityTransient             // an attempt agy retries by itself: explains an error banner, but is no reason to abort
	severityRateLimit
	severityAuth
	severityForbidden
	severityContent
	severityBanned
	severityProxy
)

type logFinding struct {
	err      *ACPError
	severity logSeverity
}

// InspectLogDelta reads bytes appended to gw/acp.log after sinceOffset and returns a fast-abort ACPError if detected.
func InspectLogDelta(accountDir string, sinceOffset int64) *ACPError {
	return logScope{dir: accountDir, since: sinceOffset}.failure()
}

// failure returns the error the log attributes to this scope and that ends the turn.
func (s logScope) failure() *ACPError {
	if found := s.scan(); found.severity > severityTransient {
		return found.err
	}
	return nil
}

func (s logScope) scan() logFinding {
	var best logFinding
	s.eachLine(func(line string) {
		if found := s.classifyLine(line); found.severity > best.severity {
			best = found
		}
	})
	return best
}

// concurrent reports whether other turns may have written the lines of this scope.
func (s logScope) concurrent() bool {
	return s.slot != nil && (s.shared || s.slot.overlaps.Load() != s.overlaps)
}

// eachLine visits the lines of the scope that can be attributed to its session.
func (s logScope) eachLine(visit func(line string)) {
	guarded := s.concurrent()
	if guarded && s.sessionID == "" {
		return
	}
	for _, line := range readLogLines(s.dir, s.since) {
		if !guarded || strings.Contains(line, s.sessionID) {
			visit(unescapeURLs(line))
		}
	}
}

// lineHints are fragments of which every line that classifyLine recognizes contains at least one. They spare the
// ordinary lines, nearly all of the log, the regular expressions.
var lineHints = []string{
	"attempt", "403", "permission", "invalid_grant", "revoked", "saved token", "gateway", "session ended", "exit node",
	"522", "proxy", "socks", "network error", "prohibited use", "restrictions", "filters", "submitted", "sensitive words",
}

func (s logScope) classifyLine(line string) logFinding {
	if !containsAny(strings.ToLower(line), lineHints...) {
		return logFinding{}
	}
	message := reLogHeader.ReplaceAllString(line, "")
	if own := classifyOwn400(message, s); own != nil {
		return own400Finding(own, line)
	}
	switch {
	case reInvalidGrant.MatchString(line):
		return logFinding{&ACPError{Status: 401, ReasonCode: "AUTH_EXPIRED", Message: clipText(message, 240), AuthRevoked: true}, severityAuth}
	case reProxyNetErr.MatchString(line):
		return logFinding{proxyError(), severityProxy}
	case reAccountPUP.MatchString(line) && reUpstreamError.MatchString(line):
		return logFinding{forbiddenError(message, s), severityBanned}
	case reContentSafety.MatchString(line) && reUpstreamError.MatchString(line):
		return logFinding{&ACPError{Status: 400, Message: clipText(message, 240), ContentBlocked: true}, severityContent}
	case reForbidden.MatchString(line) || (reBareForbidden.MatchString(line) && reasonCodeIn(line) != ""):
		return logFinding{forbiddenError(message, s), severityForbidden}
	case reAttemptFailed.MatchString(line) && reUnauthenticated.MatchString(line):
		return logFinding{&ACPError{Status: 401, ReasonCode: "AUTH_EXPIRED", Message: clipText(message, 240)}, severityAuth}
	case reAttemptFailed.MatchString(line) && reExhausted.MatchString(line):
		severity := severityRateLimit
		if reFirstAttempt.MatchString(line) {
			severity = severityTransient
		}
		return logFinding{rateLimitError(message, false), severity}
	case reAttemptFailed.MatchString(line):
		return logFinding{&ACPError{Status: 502, Message: clipText(message, 240)}, severityTransient}
	default:
		return logFinding{}
	}
}

// own400Finding weighs a 400. It is the fault of the request unless Google said otherwise, and at most explains agy's
// error banner.
func own400Finding(err *ACPError, line string) logFinding {
	err.Message = clipText(err.Message, 240)
	switch {
	case err.ProxyUnreachable:
		return logFinding{err, severityProxy}
	case err.AuthRevoked:
		return logFinding{err, severityAuth}
	case err.Status == 403:
		return logFinding{err, severityForbidden}
	case err.ContentBlocked && reUpstreamError.MatchString(line):
		return logFinding{err, severityContent}
	case reAttemptFailed.MatchString(line):
		return logFinding{err, severityTransient}
	default:
		return logFinding{}
	}
}

// findURL returns the latest URL in the scope that matches re.
func (s logScope) findURL(re *regexp.Regexp) string {
	found := ""
	s.eachLine(func(line string) {
		if all := re.FindAllString(line, -1); len(all) > 0 {
			found = strings.TrimRight(all[len(all)-1], urlTrailers)
		}
	})
	return found
}

// urlTrailers is punctuation that follows a URL in prose.
const urlTrailers = ".,;)]}"

func firstURL(re *regexp.Regexp, text string) string {
	return strings.TrimRight(re.FindString(text), urlTrailers)
}

// ExtractVerifyURLFromLog extracts the latest https://accounts.google.com/... URL from fallbackText or gw/acp.log after sinceOffset.
func ExtractVerifyURLFromLog(accountDir, fallbackText string, sinceOffset int64) string {
	if m := firstURL(reVerifyURL, unescapeURLs(fallbackText)); m != "" {
		return m
	}
	return logScope{dir: accountDir, since: sinceOffset}.findURL(reVerifyURL)
}

func acpLogPath(accountDir string) string { return filepath.Join(accountDir, "gw", "acp.log") }

// CurrentLogSize returns the current byte size of <accountDir>/gw/acp.log (0 when absent).
func CurrentLogSize(accountDir string) int64 {
	if accountDir == "" {
		return 0
	}
	st, err := os.Stat(acpLogPath(accountDir))
	if err != nil {
		return 0
	}
	return st.Size()
}

// TruncateLogFile truncates <accountDir>/gw/acp.log in place so stale error banners never resurface.
func TruncateLogFile(accountDir string) {
	if strings.TrimSpace(accountDir) == "" {
		return
	}
	_ = os.Truncate(acpLogPath(accountDir), 0)
}

func readLogLines(accountDir string, since int64) []string {
	if accountDir == "" {
		return nil
	}
	f, err := os.Open(acpLogPath(accountDir))
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= since {
		return nil
	}
	start := max(since, st.Size()-maxLogScanBytes)
	br := bufio.NewReader(io.NewSectionReader(f, start, st.Size()-start))
	var lines []string
	for {
		line, err := br.ReadString('\n')
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
		if err != nil {
			return lines
		}
	}
}
