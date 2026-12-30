package subhubclient

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// ProxyTestRoutePath is the console route HandleProxyTest serves. The
	// console tests the proxies of a plugin's accounts there when the
	// manifest declares it.
	ProxyTestRoutePath = "/proxy/test"
	// HubProxiesTestPath is where a hub tests a proxy with its own helper.
	HubProxiesTestPath = "/api/v1/proxies/test"

	proxyTestTimeout = 25 * time.Second
)

// ProxyTestRequest is the body of the route HandleProxyTest serves.
type ProxyTestRequest struct {
	// AccountID is a saved account whose proxy is tested when the call
	// carries no proxy ticket.
	AccountID int64 `json:"account_id,omitempty"`

	// Refused, see AuthTarget.
	ProxyURL    string `json:"proxy_url,omitempty"`
	ProxyTicket string `json:"proxy_ticket,omitempty"`
}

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

// HandleProxyTest has the hub test the proxy of the call's ticket, or else the
// one of a saved account, against the real upstream.
func (c *Client) HandleProxyTest(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if bad := c.SignedIn(req); bad != nil {
		return bad, nil
	}
	base, hubKey, bad := c.ManagedHub()
	if bad != nil {
		return bad, nil
	}
	proxyURL, bad := c.proxyToTest(ctx, req)
	if bad != nil {
		return bad, nil
	}
	ctx, cancel := context.WithTimeout(ctx, proxyTestTimeout)
	defer cancel()
	r, err := c.Send(ctx, Request{
		Method: http.MethodPost, URL: base + HubProxiesTestPath, Bearer: hubKey, Payload: map[string]string{"proxy_url": proxyURL},
	})
	id := c.cfg.Identity
	if err == nil && r.GetStatus() == http.StatusNotFound {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "proxy_test_not_supported", fmt.Sprintf(
			"this version of %[1]s cannot test proxies; update it first / 当前版本的 %[1]s 不支持代理实测，请先升级", id.HubDisplayName)), nil
	}
	secrets := append(proxySecrets(proxyURL), hubKey)
	if bad := MapHTTPFailure(id, r, err, secrets...); bad != nil {
		return bad, nil
	}
	var out ProxyTestResult
	if json.Unmarshal(UnwrapData(r.GetBody()), &out) != nil || out.Verdict == "" {
		return IncompleteAnswer(id), nil
	}
	out.Hub = cmp.Or(out.Hub, id.ServiceName())
	out.Message = RedactSecrets(out.Message, secrets...)
	out.ProxyDisplay = RedactSecrets(out.ProxyDisplay, secrets...)
	return pluginsdk.DataResponse(out), nil
}

// proxyToTest is the address of the proxy a call names. Without one the hub
// would reach the upstream from its own address.
func (c *Client) proxyToTest(ctx context.Context, req *pluginv1.HTTPRequest) (proxyURL string, bad *pluginv1.HTTPResponse) {
	var in ProxyTestRequest
	if bad := decodeOptionalJSON(req, &in); bad != nil {
		return "", bad
	}
	if strings.TrimSpace(in.ProxyURL) != "" || strings.TrimSpace(in.ProxyTicket) != "" {
		return "", pluginsdk.ErrorResponse(http.StatusBadRequest, "proxy_ticket_required",
			"send X-Sub2API-Proxy-Ticket header instead of proxy_url / 请通过 X-Sub2API-Proxy-Ticket 请求头传递代理票据")
	}
	switch {
	case strings.TrimSpace(pluginsdk.Header(req, HeaderProxyTicket)) != "":
		proxyURL, bad = ResolveProxyTicket(ctx, req)
	case in.AccountID > 0:
		proxyURL, bad = c.accountProxyURL(ctx, req, in.AccountID)
	}
	if bad == nil && proxyURL == "" {
		bad = pluginsdk.ErrorResponse(http.StatusBadRequest, "missing_proxy_url", "select or enter a proxy to test / 请先选择或输入要测试的代理")
	}
	return proxyURL, bad
}

func (c *Client) accountProxyURL(ctx context.Context, req *pluginv1.HTTPRequest, accountID int64) (string, *pluginv1.HTTPResponse) {
	acc, bad := c.FetchAccount(ctx, req, manifest.AccountsRead, accountID)
	if bad != nil {
		return "", bad
	}
	proxyURL := FormatAccountProxyURL(acc.GetProxy())
	if acc.GetProxy() != nil && proxyURL == "" {
		return "", pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_proxy", "the proxy of the account is incomplete / 该账号的代理信息不完整")
	}
	return proxyURL, nil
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
