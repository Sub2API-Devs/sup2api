package acp

import (
	"cmp"
	"context"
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
	// A bare 401 may come from the proxy and "not logged in" from agy itself: only what Google alone says counts. The
	// name of a Google host is in the errors of a dead proxy too, as is `oauth2: cannot fetch token`.
	reGoogleAnswered = regexp.MustCompile(`(?i)oauth2:\s*\\*"[a-z_]+|invalid authentication credentials|rpc error:.*Unauthenticated` +
		`|googleapis\.com.*(?:invalid_grant|Unauthenticated)|(?:invalid_grant|Unauthenticated).*googleapis\.com`)
)

// TestProxy sends agy to Google through proxyURL with credentials that cannot work: Google refusing them proves that
// the proxy leads there. Everything else than an answer of Google counts as an unusable proxy.
func (p *Pool) TestProxy(ctx context.Context, agyBin, proxyURL string) (latencyMs int64, err error) {
	if strings.TrimSpace(proxyURL) == "" {
		return 0, &ACPError{Status: 400, Message: "proxy_url is required / 缺少代理地址"}
	}
	if !BinaryAvailable(agyBin) {
		return 0, &ACPError{Status: 503, Message: "agy CLI binary is unavailable / 未找到可执行的 agy 程序"}
	}
	home, remove, err := p.stagingHome("probe-" + uuid.NewString())
	if err != nil {
		return 0, asTurnError(ctx, err)
	}
	defer remove()
	// The access token looks valid for years, or agy would only say "authentication failed or timed out".
	expiry := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := writeOAuthTokenDoc(oauthTokenPath(home.HomeDir), "ya29.antigravity_proxy_probe", "1//antigravity_proxy_probe", "", expiry); err != nil {
		return 0, asTurnError(ctx, err)
	}
	runCtx, finish, err := p.beginRun(ctx, p.slot(0), proxyURL)
	if err != nil {
		return 0, err
	}
	defer finish()
	probeCtx, cancel := context.WithTimeout(runCtx, proxyTestTimeout)
	defer cancel()

	start := time.Now()
	out, runErr := usageCommand(probeCtx, agyBin, home, proxyURL, "UTC").CombinedOutput()
	latencyMs = max(time.Since(start).Milliseconds(), 1)
	if ended := endedByPool(runCtx); ended != nil {
		return 0, ended
	}
	if ctx.Err() != nil {
		return 0, asTurnError(ctx, ctx.Err())
	}
	if failure := classifyProxyTest(string(out), runErr); failure != nil {
		return 0, failure
	}
	return latencyMs, nil
}

func classifyProxyTest(out string, runErr error) error {
	isDocument, failure := parseUsageOutput([]byte(out))
	detail, _, _ := strings.Cut(cmp.Or(failure, strings.TrimSpace(out), errText(runErr)), "\n")
	detail = clipText(detail, 360)
	switch {
	case reProxyNetErr.MatchString(out):
		return unusableProxy(detail)
	case reRegionRefused.MatchString(out):
		return &ACPError{Status: 403, ReasonCode: "UNSUPPORTED_LOCATION", Message: "Google does not serve the region of this proxy / 代理出口地区不受 Google 支持: " + detail}
	case reHTMLPage.MatchString(out) && reHTMLForbidden.MatchString(out):
		return &ACPError{Status: 403, ReasonCode: "WAF_BLOCKED", Message: "The proxy exit is blocked before Google / 代理出口被拦截，返回了 HTML 403 页面"}
	case reGoogleAnswered.MatchString(out):
		return nil
	case runErr == nil && isDocument && failure == "":
		return nil
	}
	return unusableProxy(detail)
}

func unusableProxy(detail string) *ACPError {
	out := proxyError()
	if detail != "" {
		out.Message += ": " + detail
	}
	return out
}
