package account

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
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
	test := subhubclient.ConnectionTest{
		Identity:     persona.HubIdentity,
		Host:         s.host,
		Saved:        s.connection,
		IsAuthAnswer: isHubOverview,
		IsHealth:     isHubHealth,
	}
	if s.testsManagementKey(req) {
		// The overview tells a hub apart, also behind a proxy that answers /healthz itself.
		test.IsHealth = func([]byte) bool { return true }
	}
	return test.HandleTestConnection(ctx, req)
}

// testsManagementKey reports whether the connection test will use a management key: the one
// submitted, or the saved one.
func (s *Service) testsManagementKey(req *pluginv1.HTTPRequest) bool {
	var in subhubclient.ConnectionTestRequest
	_ = decodeOptionalJSON(req, &in)
	if in.HubAPIKey != nil && strings.TrimSpace(*in.HubAPIKey) != MaskedSecret {
		return strings.TrimSpace(*in.HubAPIKey) != ""
	}
	return subhubclient.CleanSecret(s.settings().HubAPIKey) != ""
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
