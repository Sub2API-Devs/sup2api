package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// proxyTestHelper is the name of the program that tests a proxy.
const proxyTestHelper = "agy"

// The verdicts of a proxy test.
const (
	ProxyReachable   = "reachable"     // Google itself answered
	ProxyEdgeBlocked = "edge_blocked"  // the proxy works, but Google or its edge refuses the exit
	ProxyFailed      = "proxy_error"   // the proxy does not lead to Google
	ProxyInvalid     = "invalid_proxy" // nothing was sent
)

// ProxyTestResult is the outcome of a proxy test. A proxy that does not work is a result, not an error.
type ProxyTestResult struct {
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

// ProxyTestInput names the proxy to test: ProxyURL, or without one the proxy AccountID has. Validate returns the
// address in its normal form and without its credentials.
type ProxyTestInput struct {
	ProxyURL  string
	AccountID int64
	Validate  func(raw string) (proxyURL, display string, err error)
}

// proxyVerdict is what a reason code of acp.Pool.TestProxy says about the proxy.
type proxyVerdict struct {
	verdict, code string
	status        int
}

var proxyVerdicts = map[string]proxyVerdict{
	acp.ReasonWAFBlocked:          {ProxyEdgeBlocked, "proxy_challenge_403", http.StatusForbidden},
	acp.ReasonUnsupportedLocation: {ProxyEdgeBlocked, "unsupported_location", http.StatusForbidden},
	acp.ReasonProxyAuthRequired:   {ProxyFailed, "proxy_auth_required", http.StatusProxyAuthRequired},
	acp.ReasonProxyTimeout:        {ProxyFailed, "proxy_timeout", 0},
}

// TestProxy has agy reach Google through a proxy, without any login: the one of in, or else the one its account has
// (CONTRACTS section 179.7). It never connects without a proxy. A proxy that does not work is a result; the error is
// that of the store, of a Hub that cannot run agy now, or of ctx.
func (e *Engine) TestProxy(ctx context.Context, in ProxyTestInput) (*ProxyTestResult, error) {
	res := &ProxyTestResult{Hub: identity.Identity.ServiceName, Helper: proxyTestHelper, Target: acp.ProxyTestTarget}
	raw := strings.TrimSpace(in.ProxyURL)
	if in.AccountID > 0 { // even when its proxy is not the one to test: an unknown account is a mistake
		acc, err := e.accounts.GetAccountRecord(ctx, in.AccountID)
		if err != nil {
			return nil, err
		}
		raw = cmp.Or(raw, strings.TrimSpace(acc.ProxyURL))
	}
	if raw == "" {
		return failProxy(res, ProxyInvalid, "missing_proxy_url", "proxy_url is empty / 未配置待测代理地址"), nil
	}
	proxyURL, display, err := in.Validate(raw)
	if err != nil {
		return failProxy(res, ProxyInvalid, "invalid_proxy_url", e.Redact(err.Error(), raw)), nil
	}
	res.ProxyDisplay = display
	if err := e.checkBridge(); err != nil {
		return nil, err
	}
	probe, err := e.acpPool.TestProxy(ctx, e.Settings().AgyBin, proxyURL)
	res.StatusCode, res.LatencyMs = probe.StatusCode, probe.LatencyMs
	if err != nil {
		return e.judgeProxyFailure(ctx, res, err, proxyURL)
	}
	res.OK, res.Verdict = true, ProxyReachable
	res.Message = fmt.Sprintf("official Google Antigravity upstream reachable via agy (HTTP %d) / 经 agy 实测 Google Antigravity 官方上游可达（HTTP %d）", res.StatusCode, res.StatusCode)
	return res, nil
}

func (e *Engine) judgeProxyFailure(ctx context.Context, res *ProxyTestResult, err error, proxyURL string) (*ProxyTestResult, error) {
	if he := abandonedCall(ctx, err); he != nil {
		return nil, he
	}
	message := e.Redact(err.Error(), proxyURL)
	var ae *acp.ACPError
	if errors.As(err, &ae) {
		message = e.Redact(ae.Message, proxyURL)
		if v, known := proxyVerdicts[ae.ReasonCode]; known {
			res.StatusCode = v.status
			return failProxy(res, v.verdict, v.code, message), nil
		}
		if ae.ProxyUnreachable {
			return failProxy(res, ProxyFailed, "proxy_connect_failed", message), nil
		}
	}
	// agy did not run, which says nothing about the proxy.
	return nil, &hubcore.HubError{HTTPStatus: http.StatusServiceUnavailable, Type: hubcore.TypeServer, Code: hubcore.CodeLocalBridgeUnavailable, Message: message}
}

func failProxy(res *ProxyTestResult, verdict, code, message string) *ProxyTestResult {
	res.OK, res.Verdict, res.ErrorCode, res.Message = false, verdict, code, message
	return res
}
