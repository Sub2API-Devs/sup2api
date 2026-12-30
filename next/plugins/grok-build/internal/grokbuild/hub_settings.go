package grokbuild

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	hubSettingsRoute = "/hub/settings"
	// settingsReadTimeout is how long the settings page waits for the hub.
	settingsReadTimeout = 5 * time.Second
)

// RemoteSettings are the global settings of grok-hub, which alone owns them.
type RemoteSettings struct {
	DefaultBaseURL          string `json:"default_base_url"`
	ClientVersion           string `json:"client_version"`
	ClientIdentifier        string `json:"client_identifier"`
	UserAgent               string `json:"user_agent"`
	SessionPoolSize         int    `json:"session_pool_size"`
	SessionTTLMinutes       int    `json:"session_ttl_minutes"`
	ProactiveRefreshEnabled bool   `json:"proactive_refresh_enabled"`
	RequireProxy            bool   `json:"require_proxy"`
	WebSSOEnabled           bool   `json:"web_sso_enabled"`
}

func (s RemoteSettings) fields() map[string]any {
	return map[string]any{
		"default_base_url": s.DefaultBaseURL, "client_version": s.ClientVersion, "client_identifier": s.ClientIdentifier,
		"user_agent": s.UserAgent, "session_pool_size": s.SessionPoolSize, "session_ttl_minutes": s.SessionTTLMinutes,
		"proactive_refresh_enabled": s.ProactiveRefreshEnabled, "require_proxy": s.RequireProxy, "web_sso_enabled": s.WebSSOEnabled,
	}
}

// hubSettingsAnswer answers GET and PUT /hub/settings.
type hubSettingsAnswer struct {
	Configured bool            `json:"configured"`
	Reachable  bool            `json:"reachable"`
	Warning    string          `json:"warning,omitempty"`
	Settings   *RemoteSettings `json:"settings,omitempty"`
}

var errNotHubSettings = errors.New("the answer has no Grok Hub settings; check the service URL / 响应中没有 Grok Hub 的设置，请检查服务地址")

// readRemoteSettings reads the settings of an answer; another service's
// answer must not pass for a hub with empty settings.
func readRemoteSettings(body []byte) (RemoteSettings, error) {
	data := subhubclient.UnwrapData(body)
	var s RemoteSettings
	if !gjson.GetBytes(data, "session_pool_size").Exists() || !gjson.GetBytes(data, "session_ttl_minutes").Exists() {
		return s, errNotHubSettings
	}
	if json.Unmarshal(data, &s) != nil {
		return RemoteSettings{}, errNotHubSettings
	}
	// grok-hub answers the identity in effect and, as configured_*, the one an
	// administrator set. Only the latter may be sent back: the defaults would
	// otherwise be saved as fixed values and miss the next official version.
	for name, field := range map[string]*string{
		"client_version": &s.ClientVersion, "client_identifier": &s.ClientIdentifier, "user_agent": &s.UserAgent,
	} {
		if v := gjson.GetBytes(data, "configured_"+name); v.Exists() {
			*field = v.String()
		}
	}
	return s, nil
}

// showRemoteSettings reads the hub's settings for the settings page, which
// always shows what the hub has now.
func (p *Plugin) showRemoteSettings(ctx context.Context, c Connection) (RemoteSettings, error) {
	ctx, cancel := context.WithTimeout(ctx, settingsReadTimeout)
	defer cancel()
	s, r, err := p.getRemoteSettings(ctx, c)
	if err == nil && !succeeded(r) || r == nil {
		err = errors.New(subhubclient.DescribeFailure(HubIdentity, r, err, c.HubAPIKey))
	}
	return s, err
}

// getRemoteSettings reads the hub's settings. r is nil when the call was not
// made.
func (p *Plugin) getRemoteSettings(ctx context.Context, c Connection) (RemoteSettings, *pluginv1.ExecutionHTTPResponse, error) {
	r, err := subhubclient.SendJSON(ctx, p.host(), subhubclient.Request{
		Method: http.MethodGet, URL: c.HubBaseURL + subhubclient.HubSettingsPath, Bearer: c.HubAPIKey,
	})
	if err != nil || !succeeded(r) {
		return RemoteSettings{}, r, err
	}
	s, err := readRemoteSettings(r.GetBody())
	return s, r, err
}

// pushRemoteSettings changes the settings in fields on the hub and returns
// what it has now. The others are read first and sent unchanged.
func (p *Plugin) pushRemoteSettings(ctx context.Context, c Connection, fields map[string]any) (RemoteSettings, *pluginv1.ExecutionHTTPResponse, error) {
	all := fields
	if len(fields) < len(remoteRules) {
		current, r, err := p.getRemoteSettings(ctx, c)
		if err != nil || !succeeded(r) {
			return current, r, err
		}
		all = current.fields()
		maps.Copy(all, fields)
	}
	r, err := subhubclient.SendJSON(ctx, p.host(), subhubclient.Request{
		Method: http.MethodPut, URL: c.HubBaseURL + subhubclient.HubSettingsPath, Bearer: c.HubAPIKey, Payload: all,
	})
	if err != nil || !succeeded(r) {
		return RemoteSettings{}, r, err
	}
	s, readErr := readRemoteSettings(r.GetBody())
	if readErr != nil {
		// Saved, but the answer does not repeat them.
		raw, _ := json.Marshal(all)
		_ = json.Unmarshal(raw, &s)
	}
	return s, r, nil
}

// GET /hub/settings
func (p *Plugin) handleGetHubSettings(ctx context.Context, _ *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	c, bad := p.managedHub()
	if bad != nil {
		return pluginsdk.DataResponse(hubSettingsAnswer{}), nil
	}
	s, err := p.showRemoteSettings(ctx, c)
	if err != nil {
		return pluginsdk.DataResponse(hubSettingsAnswer{Configured: true, Warning: err.Error()}), nil
	}
	return pluginsdk.DataResponse(hubSettingsAnswer{Configured: true, Reachable: true, Settings: &s}), nil
}

// PUT /hub/settings
func (p *Plugin) handlePutHubSettings(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	c, bad := p.managedHub()
	if bad != nil {
		return bad, nil
	}
	var values map[string]any
	if bad := decodeBody(req, &values); bad != nil {
		return bad, nil
	}
	err := fieldcheck.Check(remoteRules, values).Err()
	var fields map[string]any
	if err == nil {
		fields, err = remoteFields(values)
	}
	if fe, ok := pluginsdk.AsFieldErrors(err); ok {
		return pluginsdk.FieldErrorResponse("invalid settings / 设置不正确", fe), nil
	}
	if len(fields) == 0 {
		return pluginsdk.BadRequest("body", "required", "no setting to change / 没有要修改的设置"), nil
	}
	s, r, err := p.pushRemoteSettings(ctx, c, fields)
	if errors.Is(err, errNotHubSettings) {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "not_a_hub", err.Error()), nil
	}
	if bad := subhubclient.MapHTTPFailure(HubIdentity, r, err, c.HubAPIKey); bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(hubSettingsAnswer{Configured: true, Reachable: true, Settings: &s}), nil
}

// POST /hub/test
func (p *Plugin) handleHubTest(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return p.hub.HandleHubTest(ctx, req, isHubHealth, isHubOverview)
}

// isHubHealth: {"status":"ok"} alone is what many services answer; a hub also
// reports its transport bridge.
func isHubHealth(body []byte) bool {
	return gjson.GetBytes(body, "status").Type == gjson.String && gjson.GetBytes(body, "bridge_healthy").IsBool()
}

func isHubOverview(data json.RawMessage) bool {
	return gjson.GetBytes(data, "total_accounts").Type == gjson.Number || gjson.GetBytes(data, "active_sessions").Type == gjson.Number
}
