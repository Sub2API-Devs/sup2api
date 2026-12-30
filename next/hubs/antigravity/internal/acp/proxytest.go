package acp

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

const proxyTestTimeout = 20 * time.Second

// ProxyTestTarget is the upstream a proxy test has to reach.
const ProxyTestTarget = "https://daily-cloudcode-pa.googleapis.com"

var (
	reHTMLPage      = regexp.MustCompile(`(?i)<html|<!doctype html`)
	reHTMLForbidden = regexp.MustCompile(`(?i)\b403\b|access denied|forbidden`)
	reRegionRefused = regexp.MustCompile(`(?i)UNSUPPORTED_LOCATION|RESTRICTED_NETWORK|location is not supported`)
	reProxyLogin    = regexp.MustCompile(`(?i)Proxy Auth(?:entication|orization) Required`)
	reTimedOut      = regexp.MustCompile(`(?i)timed out|timeout|deadline exceeded`)
	// A bare 401 may come from the proxy and "not logged in" from agy itself: only what Google alone says counts. The
	// name of a Google host is in the errors of a dead proxy too, as is `oauth2: cannot fetch token`.
	reGoogleAnswered = regexp.MustCompile(`(?i)oauth2:\s*\\*"[a-z_]+|invalid authentication credentials|rpc error:.*Unauthenticated` +
		`|googleapis\.com.*(?:invalid_grant|Unauthenticated)|(?:invalid_grant|Unauthenticated).*googleapis\.com`)
)

// The reason codes of a failed proxy test, besides PROXY_UNREACHABLE.
const (
	ReasonProxyAuthRequired   = "PROXY_AUTH_REQUIRED"
	ReasonProxyTimeout        = "PROXY_TIMEOUT"
	ReasonWAFBlocked          = "WAF_BLOCKED"
	ReasonUnsupportedLocation = "UNSUPPORTED_LOCATION"
)

// ProxyProbe is how agy fared on its way through a proxy.
type ProxyProbe struct {
	StatusCode int   // of Google's answer, 0 without one
	LatencyMs  int64 // 0 when agy did not run to its end
}

// TestProxy sends agy to Google through proxyURL with credentials that cannot work: Google refusing them proves that
// the proxy leads there. Everything else than an answer of Google counts as an unusable proxy. An error that is
// neither ProxyUnreachable nor a 403 says nothing about the proxy.
func (p *Pool) TestProxy(ctx context.Context, agyBin, proxyURL string) (probe ProxyProbe, err error) {
	if strings.TrimSpace(proxyURL) == "" {
		return probe, &ACPError{Status: 400, Message: "proxy_url is required / 缺少代理地址"}
	}
	if !BinaryAvailable(agyBin) {
		return probe, &ACPError{Status: 503, Message: "agy CLI binary is unavailable / 未找到可执行的 agy 程序"}
	}
	home, remove, err := p.stagingHome("probe-" + uuid.NewString())
	if err != nil {
		return probe, asTurnError(ctx, err)
	}
	defer remove()
	// The access token looks valid for years, or agy would only say "authentication failed or timed out".
	expiry := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := writeOAuthTokenDoc(oauthTokenPath(home.HomeDir), "ya29.antigravity_proxy_probe", "1//antigravity_proxy_probe", "", expiry); err != nil {
		return probe, asTurnError(ctx, err)
	}
	runCtx, finish, err := p.beginRun(ctx, p.slot(0), proxyURL)
	if err != nil {
		return probe, err
	}
	defer finish()
	probeCtx, cancel := context.WithTimeout(runCtx, proxyTestTimeout)
	defer cancel()

	start := time.Now()
	cmd := usageCommand(probeCtx, agyBin, home, proxyURL, "UTC")
	out, runErr := cmd.CombinedOutput()
	latencyMs := max(time.Since(start).Milliseconds(), 1)
	if ended := endedByPool(runCtx); ended != nil {
		return probe, ended
	}
	if ctx.Err() != nil {
		return probe, asTurnError(ctx, ctx.Err())
	}
	if runErr != nil && cmd.ProcessState == nil { // it never ran
		return probe, &ACPError{Status: http.StatusServiceUnavailable, Message: "agy CLI could not be started / agy 程序无法启动: " + clipText(runErr.Error(), 360), cause: runErr}
	}
	if probeCtx.Err() != nil { // else it would read "signal: killed"
		runErr = probeCtx.Err()
	}
	probe.LatencyMs = latencyMs
	if failure := classifyProxyTest(string(out), runErr); failure != nil {
		return probe, failure
	}
	probe.StatusCode = http.StatusOK
	if reUnauthenticated.Match(out) {
		probe.StatusCode = http.StatusUnauthorized
	}
	return probe, nil
}

func classifyProxyTest(out string, runErr error) error {
	isDocument, failure := parseUsageOutput([]byte(out))
	detail, _, _ := strings.Cut(cmp.Or(failure, strings.TrimSpace(out), errText(runErr)), "\n")
	detail = clipText(detail, 360)
	switch {
	case reProxyNetErr.MatchString(out):
		return unusableProxy(out, detail, runErr)
	case reRegionRefused.MatchString(out):
		return &ACPError{Status: 403, ReasonCode: ReasonUnsupportedLocation, Message: "Google does not serve the region of this proxy / 代理出口地区不受 Google 支持: " + detail}
	case reHTMLPage.MatchString(out) && reHTMLForbidden.MatchString(out):
		return &ACPError{Status: 403, ReasonCode: ReasonWAFBlocked, Message: "The proxy exit is blocked before Google / 代理出口被拦截，返回了 HTML 403 页面"}
	case reGoogleAnswered.MatchString(out):
		return nil
	case runErr == nil && isDocument && failure == "":
		return nil
	}
	return unusableProxy(out, detail, runErr)
}

// unusableProxy explains why nothing came back from Google.
func unusableProxy(out, detail string, runErr error) *ACPError {
	failure := proxyError()
	failure.Message = "Cannot reach Google through the proxy / 无法经代理连接 Google"
	switch {
	case reProxyLogin.MatchString(out): // how agy reports a 407 to its CONNECT
		failure.ReasonCode = ReasonProxyAuthRequired
		failure.Message = "Proxy authentication required (HTTP 407) / 代理需要认证或账号密码错误（HTTP 407）"
	case errors.Is(runErr, context.DeadlineExceeded), reTimedOut.MatchString(out):
		failure.ReasonCode = ReasonProxyTimeout
		failure.Message = "No answer through the proxy in time / 经代理连接超时"
	}
	if detail != "" {
		failure.Message += ": " + detail
	}
	return failure
}
