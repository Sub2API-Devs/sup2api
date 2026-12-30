package subhubclient

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// HubProxiesTestPath is where a hub tests a proxy with its own helper.
	HubProxiesTestPath = "/api/v1/proxies/test"

	proxyTestTimeout = 25 * time.Second

	// verdictInvalidProxy says that the address breaks a rule and nothing was
	// sent; a hub also refuses such a test with it as the error code.
	verdictInvalidProxy = "invalid_proxy"
)

// ProxyTestResult is a hub's answer: what its helper found at the upstream
// through the proxy. One that does not work is a result as well.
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

var _ pluginsdk.ProxyTester = (*Client)(nil)

// TestProxy implements pluginsdk.ProxyTester: the hub tests the proxy with its
// helper against the real upstream. The core has checked who asks. A test that
// could not run is FailedPrecondition, whose message the console shows.
func (c *Client) TestProxy(ctx context.Context, in *pluginv1.TestProxyRequest) (*pluginv1.TestProxyResponse, error) {
	id := c.cfg.Identity
	base, hubKey := c.Connection()
	if base == "" || hubKey == "" {
		return nil, status.Errorf(codes.FailedPrecondition,
			"%[1]s is not configured yet; set its address and admin key in plugin settings first / 尚未配置 %[1]s 的服务地址和管理密钥，请先在插件设置中完成配置", id.HubDisplayName)
	}
	// Without a proxy the hub would reach the upstream from its own address.
	proxyURL := FormatAccountProxyURL(in.GetProxy())
	if proxyURL == "" {
		return nil, status.Error(codes.InvalidArgument, "select or enter a proxy to test / 请先选择或输入要测试的代理")
	}
	ctx, cancel := context.WithTimeout(ctx, proxyTestTimeout)
	defer cancel()
	r, err := c.Send(ctx, Request{
		Method: http.MethodPost, URL: base + HubProxiesTestPath, Bearer: hubKey, Payload: map[string]string{"proxy_url": proxyURL},
	})
	secrets := append(proxySecrets(proxyURL), hubKey)
	if err != nil || !succeeded(r) {
		return c.proxyTestFailure(r, err, secrets)
	}
	var out ProxyTestResult
	if json.Unmarshal(UnwrapData(r.GetBody()), &out) != nil || out.Verdict == "" {
		return nil, answerStatus(IncompleteAnswer(id))
	}
	return &pluginv1.TestProxyResponse{
		Ok: out.OK, Verdict: out.Verdict, Target: out.Target, Via: joinNonEmpty(" / ", cmp.Or(out.Hub, id.ServiceName()), out.Helper),
		ProxyDisplay: RedactSecrets(out.ProxyDisplay, secrets...), StatusCode: int32(out.StatusCode), LatencyMs: out.LatencyMs,
		ErrorCode: out.ErrorCode, Message: RedactSecrets(out.Message, secrets...),
	}, nil
}

// proxyTestFailure is the answer to a test the hub did not run.
func (c *Client) proxyTestFailure(r *pluginv1.ExecutionHTTPResponse, err error, secrets []string) (*pluginv1.TestProxyResponse, error) {
	id := c.cfg.Identity
	if err == nil && (r.GetStatus() == http.StatusNotFound || r.GetStatus() == http.StatusNotImplemented) {
		return nil, status.Errorf(codes.FailedPrecondition,
			"this version of %[1]s cannot test proxies; update it first / 当前版本的 %[1]s 不支持代理实测，请先升级", id.HubDisplayName)
	}
	bad := MapHTTPFailure(id, r, err, secrets...)
	if code, msg := ExtractError(bad.GetBody()); code == verdictInvalidProxy {
		return &pluginv1.TestProxyResponse{Verdict: verdictInvalidProxy, Via: id.ServiceName(), ErrorCode: code, Message: msg}, nil
	}
	return nil, answerStatus(bad)
}

// answerStatus is the message of a console answer as a gRPC error.
func answerStatus(r *pluginv1.HTTPResponse) error {
	_, msg := ExtractError(r.GetBody())
	return status.Error(codes.FailedPrecondition, msg)
}

func joinNonEmpty(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sep)
}

// proxySecrets are the forms a proxy's password may be quoted in.
func proxySecrets(proxyURL string) []string {
	out := []string{proxyURL}
	if u, err := url.Parse(proxyURL); err == nil && u.User != nil {
		password, _ := u.User.Password()
		out = append(out, password, url.PathEscape(password))
	}
	return out
}

// EnsureProxySynced refuses what is sent for an account beside its requests
// (tests, quota, models) while the hub refuses the account's proxy: the hub
// would send it through the proxy it had before, or none, and report a success
// that means nothing. Unlike CheckProxy it only reads and does not touch the
// account's state.
func (c *Client) EnsureProxySynced(ctx context.Context, accountID int64) error {
	if c == nil || c.Issues == nil || accountID <= 0 {
		return nil
	}
	issue, rejected := c.Issues.ProxyRejected(ctx, []int64{accountID})[accountID]
	if !rejected {
		return nil
	}
	detail := strings.TrimPrefix(strings.TrimPrefix(issue.Message, proxyIssueText), proxyIssueAdminKeyText)
	detail = cmp.Or(strings.TrimSpace(RedactSecrets(detail)), CodeProxySyncRejected)
	en, zh, both := strings.Cut(detail, " / ")
	if !both {
		zh = en
	}
	return status.Errorf(codes.FailedPrecondition,
		"%[1]s refused this account's proxy (%[2]s); fix or re-save the proxy before testing or refreshing quota / %[1]s 拒绝了该账号的代理变更（%[3]s），请先修复并保存代理后再测试或刷新额度",
		c.cfg.Identity.HubDisplayName, en, zh)
}
