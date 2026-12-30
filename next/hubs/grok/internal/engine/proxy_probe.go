package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const proxyProbeTimeout = 15 * time.Second

// The verdicts of a proxy test.
const (
	ProxyReachable     = "reachable"      // xAI itself answered
	ProxyEdgeBlocked   = "edge_blocked"   // the proxy works, but xAI's edge refuses its exit
	ProxyFailed        = "proxy_error"    // the proxy does not lead to xAI
	ProxyUpstreamError = "upstream_error" // something answered, but not as xAI does when it works
	ProxyInvalid       = "invalid_proxy"  // nothing was sent
)

// ProxyProbeInput names the proxy to test: ProxyURL, or without one the proxy AccountID has.
type ProxyProbeInput struct {
	ProxyURL  string
	AccountID int64
}

// ProxyProbeResult is the outcome of a proxy test. A proxy that does not work is a result, not an error.
type ProxyProbeResult struct {
	OK           bool   `json:"ok"`
	Verdict      string `json:"verdict"`
	Hub          string `json:"hub"`
	Helper       string `json:"helper"`
	Target       string `json:"target"`
	ProxyDisplay string `json:"proxy_display"`
	StatusCode   int    `json:"status_code"`
	LatencyMs    int64  `json:"latency_ms"`
	ErrorCode    string `json:"error_code"`
	Message      string `json:"message"`
}

func (r *ProxyProbeResult) fail(verdict, code, msg string) *ProxyProbeResult {
	r.OK, r.Verdict, r.ErrorCode, r.Message = false, verdict, code, msg
	return r
}

// TestProxy asks xAI for its models through a proxy, with the same helper as every other call but without any login: an
// unknown proxy gets no token to see. It never connects without a proxy. The error is that of the store, of a Hub that
// cannot send anything now, or of ctx.
func (e *Engine) TestProxy(ctx context.Context, in ProxyProbeInput) (*ProxyProbeResult, error) {
	res := &ProxyProbeResult{Hub: identity.GrokIdentity.ServiceName, Helper: identity.GrokIdentity.CLIBinaryName}
	raw := strings.TrimSpace(in.ProxyURL)
	var client store.ClientOverrides
	if in.AccountID > 0 {
		acc, err := e.cfg.Store.GetAccountRuntime(ctx, in.AccountID)
		if err != nil {
			return nil, err
		}
		client, raw = acc.ClientOverrides, cmp.Or(raw, acc.ProxyURL)
	}
	res.Target = e.baseURLOf(client, grok.KindModels) + "/models"
	if raw == "" {
		return res.fail(ProxyInvalid, "missing_proxy_url", "proxy_url is empty / 未配置待测代理地址"), nil
	}
	proxyURL, display, err := crypto.ValidateAndMaskProxyURL(raw)
	if err == nil {
		err = crypto.ValidateProxyURLPolicy(proxyURL, e.cfg.AllowPrivateProxy)
	}
	if err != nil {
		return res.fail(ProxyInvalid, "invalid_proxy_url", redactProxy(err, raw)), nil
	}
	res.ProxyDisplay = display
	return e.probeProxy(ctx, res, proxyURL, client)
}

func (e *Engine) probeProxy(ctx context.Context, res *ProxyProbeResult, proxyURL string, client store.ClientOverrides) (*ProxyProbeResult, error) {
	probeCtx, cancel := context.WithTimeout(ctx, proxyProbeTimeout)
	defer cancel()
	started := e.cfg.Now()
	resp, err := e.cfg.Bridge.DoHTTP(probeCtx, bridge.CallSpec{
		ProxyURL: proxyURL, Method: http.MethodGet, URL: res.Target, Ephemeral: true,
		HeaderPairs: e.cfg.Endpoints.APIHeaders(grok.APICall{Kind: grok.KindModels, Target: res.Target, Client: e.clientOf(client)}),
	})
	var body []byte
	if err == nil {
		defer resp.Body.Close()
		res.StatusCode = resp.StatusCode
		body, err = io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	}
	res.LatencyMs = e.cfg.Now().Sub(started).Milliseconds()
	switch {
	case err == nil:
		return res.judge(resp, body), nil
	case ctx.Err() != nil:
		return nil, context.Cause(ctx)
	case errors.Is(err, bridge.ErrLocalTransport): // says nothing about the proxy
		hub, _ := describeTransport(err)
		return nil, hub
	}
	return res.unconnected(err, proxyURL), nil
}

// unconnected explains why no whole answer arrived.
func (r *ProxyProbeResult) unconnected(err error, proxyURL string) *ProxyProbeResult {
	text := redactProxy(err, proxyURL)
	lower := strings.ToLower(text)
	switch {
	// How the helper reports a 407 to its CONNECT, which is how an HTTP proxy refuses a login for an https target.
	case strings.Contains(lower, "proxy authorization required"), strings.Contains(lower, "proxy authentication required"):
		return r.authRequired()
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(lower, "timed out"), strings.Contains(lower, "timeout"):
		return r.fail(ProxyFailed, "proxy_timeout", "no answer through the proxy in time / 经代理连接超时: "+text)
	}
	return r.fail(ProxyFailed, "proxy_connect_failed", "cannot reach xAI through the proxy / 无法经代理连接 xAI: "+text)
}

func (r *ProxyProbeResult) authRequired() *ProxyProbeResult {
	r.StatusCode = http.StatusProxyAuthRequired
	return r.fail(ProxyFailed, "proxy_auth_required", "proxy authentication required (HTTP 407) / 代理需要认证或账号密码错误（HTTP 407）")
}

// judge tells an answer of xAI, which is a JSON object even when it refuses, from one somebody on the way gave.
func (r *ProxyProbeResult) judge(resp *http.Response, body []byte) *ProxyProbeResult {
	status := resp.StatusCode
	isObject := gjson.ValidBytes(body) && gjson.ParseBytes(body).IsObject()
	switch {
	case status == http.StatusProxyAuthRequired:
		return r.authRequired()
	case edgeChallenge(resp, body):
		return r.fail(ProxyEdgeBlocked, "proxy_challenge_403", fmt.Sprintf(
			"proxy connected, but exit IP was blocked by Cloudflare/WAF challenge (HTTP %d) / 代理已连通，但出口 IP 被上游 Cloudflare/WAF 质询拦截（HTTP %d）", status, status))
	case grok.RestrictedNetwork(body):
		return r.fail(ProxyEdgeBlocked, "restricted_network", fmt.Sprintf(
			"proxy connected, but xAI does not serve the network of the exit IP (HTTP %d) / 代理已连通，但 xAI 拒绝该出口 IP 所在的网络（HTTP %d）", status, status))
	case status/100 == 3:
		return r.fail(ProxyFailed, "unexpected_proxy_redirect", fmt.Sprintf(
			"unexpected redirect (HTTP %d), possibly to a captive portal / 收到意外的重定向（HTTP %d），疑似认证门户", status, status))
	case status >= 500:
		return r.fail(ProxyUpstreamError, "upstream_5xx", fmt.Sprintf("the upstream answered HTTP %d / 上游返回 HTTP %d", status, status))
	case !isObject:
		return r.fail(ProxyFailed, "unexpected_proxy_response",
			"proxy returned non-JSON response (possible captive portal or middlebox) / 代理返回非 JSON 响应（疑似认证门户或中间人拦截）")
	case status/100 == 2, status == http.StatusUnauthorized, status == http.StatusForbidden:
		r.OK, r.Verdict = true, ProxyReachable
		r.Message = fmt.Sprintf("official xAI upstream reachable via %s (HTTP %d) / 经 %s 实测 xAI 官方上游可达（HTTP %d）", r.Helper, status, r.Helper, status)
		return r
	}
	return r.fail(ProxyUpstreamError, "unexpected_status", fmt.Sprintf("the upstream answered HTTP %d / 上游返回 HTTP %d", status, status))
}

// edgeChallenge is hubcore.IsProxyChallenge403, also for the 429 some challenges come with.
func edgeChallenge(resp *http.Response, body []byte) bool {
	status := resp.StatusCode
	if status == http.StatusTooManyRequests {
		status = http.StatusForbidden
	}
	return hubcore.IsProxyChallenge403(status, resp.Header, body)
}

func redactProxy(err error, proxyURL string) string {
	return redactor.Redact(hubcore.ScrubURLCredentials(hubcore.RedactSecrets(err.Error(), proxyURL), proxyURL))
}
