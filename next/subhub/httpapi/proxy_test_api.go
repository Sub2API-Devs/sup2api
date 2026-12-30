package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// What a proxy test found out.
const (
	ProxyTestVerdictReachable     = "reachable"      // the upstream itself answered
	ProxyTestVerdictEdgeBlocked   = "edge_blocked"   // the proxy works, the upstream's WAF challenged its exit IP
	ProxyTestVerdictProxyError    = "proxy_error"    // the proxy cannot be reached or refused to connect
	ProxyTestVerdictUpstreamError = "upstream_error" // the proxy works, the upstream gave no usable answer
	ProxyTestVerdictInvalidProxy  = "invalid_proxy"  // the address breaks a rule, nothing was sent
)

// ProxyTestInput names the proxy to test: a candidate address, or else the proxy of a saved account.
type ProxyTestInput struct {
	ProxyURL  string `json:"proxy_url,omitempty"`
	AccountID int64  `json:"account_id,omitempty"`
}

// ProxyTestResult is what a test that ran found out. A proxy that does not work is a result too, not an error.
type ProxyTestResult struct {
	OK           bool   `json:"ok"`
	Verdict      string `json:"verdict"`
	Hub          string `json:"hub,omitempty"`
	Helper       string `json:"helper,omitempty"`
	Target       string `json:"target,omitempty"`
	ProxyDisplay string `json:"proxy_display,omitempty"`
	StatusCode   int    `json:"status_code,omitempty"`
	LatencyMs    int64  `json:"latency_ms"`
	ErrorCode    string `json:"error_code,omitempty"`
	Message      string `json:"message,omitempty"`
}

func (a *API) testProxy(c *gin.Context) {
	if a.TestProxy == nil {
		RespondError(c, http.StatusNotImplemented, "proxy_test_not_configured", "proxy test is not configured on this hub / 当前 Hub 未配置子程序代理实测")
		return
	}
	in, ok := bindProxyTest(c)
	if !ok {
		return
	}
	res, err := a.TestProxy(c.Request.Context(), in)
	if err == nil && res == nil {
		err = errors.New("the proxy test returned no result / 代理测试没有返回结果")
	}
	if err != nil {
		failProxyTest(c, err, in.ProxyURL)
		return
	}
	out := *res
	out.Message = scrubProxySecrets(out.Message, in.ProxyURL)
	out.ProxyDisplay = maskProxyDisplay(out.ProxyDisplay, in.ProxyURL)
	RespondData(c, http.StatusOK, out)
}

// bindProxyTest reads the proxy to test and answers the request when there is none. Without one the probe would reach
// the upstream from the Hub's own address.
func bindProxyTest(c *gin.Context) (in ProxyTestInput, ok bool) {
	raw, ok := ReadControlBody(c)
	if !ok {
		return in, false
	}
	if raw = bytes.TrimSpace(raw); len(raw) > 0 && !decodeStrict(raw, &in) {
		RespondError(c, http.StatusBadRequest, hubcore.CodeInvalidRequest, "Invalid JSON body, field name or field type / JSON 格式、字段名或字段类型错误")
		return in, false
	}
	in.ProxyURL = strings.TrimSpace(in.ProxyURL)
	switch {
	case in.AccountID < 0:
		RespondError(c, http.StatusBadRequest, hubcore.CodeInvalidRequest, "account_id must be positive / 账号 ID 必须为正数")
		return in, false
	case in.ProxyURL == "" && in.AccountID == 0:
		RespondError(c, http.StatusBadRequest, "missing_proxy_url", "proxy_url or account_id is required / 请提供待测代理地址或账号 ID")
		return in, false
	}
	return in, true
}

// decodeStrict decodes the one JSON object raw, whose fields dst must all have.
func decodeStrict(raw []byte, dst any) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return raw[0] == '{' && dec.Decode(dst) == nil && errors.Is(dec.Decode(&struct{}{}), io.EOF)
}

// failProxyTest answers a test that could not run. It does not use Console.RespondError: that one does not know the
// proxy's password, which the error may quote.
func failProxyTest(c *gin.Context, err error, proxyURL string) {
	var hub *hubcore.HubError
	switch {
	case errors.As(err, &hub):
		scrubbed := *hub
		scrubbed.Message = scrubProxySecrets(hub.Message, proxyURL)
		WriteHubError(c, &scrubbed)
	case errors.Is(err, store.ErrNotFound):
		RespondError(c, http.StatusNotFound, "not_found", "Account not found / 账号不存在")
	default:
		RespondError(c, http.StatusInternalServerError, "internal_error", EnsureBilingual(scrubProxySecrets(err.Error(), proxyURL), "代理测试失败"))
	}
}

// scrubProxySecrets removes the credentials of proxyURL from msg, and those of every URL in it: the proxy of a saved
// account is not known here.
func scrubProxySecrets(msg, proxyURL string) string {
	if msg == "" {
		return ""
	}
	msg = hubcore.ScrubURLCredentials(msg, proxyURL)
	if u, err := url.Parse(proxyURL); err == nil && u.User != nil {
		password, _ := u.User.Password()
		msg = hubcore.RedactSecrets(msg, password, url.PathEscape(password))
	}
	return (*hubcore.Redactor)(nil).Redact(msg)
}

// maskProxyDisplay returns display in the form that shows a proxy without its credentials. One already in that form
// stays as it is.
func maskProxyDisplay(display, proxyURL string) string {
	if _, masked, err := crypto.ValidateAndMaskProxyURL(display); err == nil {
		return masked
	}
	return scrubProxySecrets(display, proxyURL)
}
