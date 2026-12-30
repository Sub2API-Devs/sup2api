package account

import (
	"context"
	"encoding/json"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// HubTestPath is the admin route testing Codex Hub connectivity and optional management API key.
	HubTestPath = subhubclient.HubTestRoutePath
	// DefaultAgentPath is the admin route returning the effective default User-Agent and Originator.
	DefaultAgentPath = "/agent/default"
)

// DefaultAgent answers GET /agent/default.
type DefaultAgent struct {
	UserAgent  string `json:"user_agent"`
	Originator string `json:"originator"`
}

// HandleDefaultAgent returns the effective default (User-Agent, Originator) pair resolved from
// authoritative remote codex-hub settings and built-in 0.180.0 defaults.
func (s *Service) HandleDefaultAgent(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req != nil && (req.GetCaller() != nil || req.GetPath() != "") && req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	s.refreshRemoteSettingsIfStale(ctx)
	ag := s.EffectiveRemoteSettings().ResolveDefaultAgent()
	return pluginsdk.DataResponse(DefaultAgent{
		UserAgent:  ag.UserAgent,
		Originator: ag.Originator,
	}), nil
}

// HubTestResponse answers POST /hub/test.
type HubTestResponse = subhubclient.ConnectionTestResult

// HandleHubTest checks that codex-hub answers at the address and, given a management key, accepts
// it. It changes nothing.
func (s *Service) HandleHubTest(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return s.hub.HandleHubTest(ctx, req, isHubHealth, isHubOverview)
}

// HandleProxyTest has codex-hub test the proxy of the call's ticket, or the one of a saved account,
// with its own helper.
func (s *Service) HandleProxyTest(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return s.hub.HandleProxyTest(ctx, req)
}

// EnsureProxySynced refuses a test or usage query of an account while codex-hub refuses its proxy.
func (s *Service) EnsureProxySynced(ctx context.Context, accountID int64) error {
	return s.hub.EnsureProxySynced(ctx, accountID)
}

// HandleIssueSummary answers which accounts are banned, wait for a verification or have a proxy
// the hub refused.
func (s *Service) HandleIssueSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return s.hub.HandleIssueSummary(ctx, req, nil)
}

// isHubHealth recognizes codex-hub's /healthz report. {"status":"ok"} alone is what
// many services answer; every hub also reports its transport bridge.
func isHubHealth(body []byte) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	report := gjson.ParseBytes(body)
	return report.Get("status").Type == gjson.String && report.Get("bridge_healthy").IsBool()
}

// isHubOverview recognizes the account counts every codex-hub overview has.
func isHubOverview(data json.RawMessage) bool {
	overview := gjson.ParseBytes(data)
	return overview.Get("total_accounts").Type == gjson.Number && overview.Get("active").Type == gjson.Number
}
