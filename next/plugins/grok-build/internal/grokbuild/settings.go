package grokbuild

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// Connection is all the plugin stores as its settings: where grok-hub is and
// the management key for it.
type Connection struct {
	HubBaseURL string `json:"hub_base_url,omitempty"`
	HubAPIKey  string `json:"hub_api_key,omitempty"`
}

const (
	maxSessionPoolSize   = 64
	minSessionTTLMinutes = 5
	maxSessionTTLMinutes = 1440
)

var connectionRules = fieldcheck.Fields{
	"hub_base_url": fieldcheck.String(),
	"hub_api_key":  fieldcheck.String(),
}

// remoteRules are the settings grok-hub owns. Plugin settings stored before
// 0.4.0 hold some of them.
var remoteRules = fieldcheck.Fields{
	"default_base_url":          fieldcheck.String(),
	"client_version":            fieldcheck.String(),
	"client_identifier":         fieldcheck.String(),
	"user_agent":                fieldcheck.String(),
	"session_pool_size":         fieldcheck.Integer().Range(0, maxSessionPoolSize),
	"session_ttl_minutes":       fieldcheck.Integer().Range(minSessionTTLMinutes, maxSessionTTLMinutes),
	"proactive_refresh_enabled": fieldcheck.Bool(),
}

var settingsRules = func() fieldcheck.Fields {
	all := maps.Clone(connectionRules)
	maps.Copy(all, remoteRules)
	return all
}()

// parseSettings reads submitted or stored settings: the connection, and the
// settings of grok-hub among them (nil without any).
func parseSettings(cfg pluginsdk.Config) (*Connection, map[string]any, error) {
	c := &Connection{}
	if err := fieldcheck.DecodeSettings(cfg, settingsRules, c); err != nil {
		return nil, nil, err
	}
	base, err := subhubclient.NormalizeBaseURL(c.HubBaseURL)
	if err != nil {
		return nil, nil, pluginsdk.FieldErrors{}.Add("hub_base_url", "invalid_url", err.Error()).Err()
	}
	c.HubBaseURL, c.HubAPIKey = base, strings.TrimSpace(c.HubAPIKey)
	if code, msg := checkKey(c.HubAPIKey, HubIdentity.AccountKeyPrefix); msg != "" {
		return nil, nil, pluginsdk.FieldErrors{}.Add("hub_api_key", code, "hub_api_key "+msg).Err()
	}
	var values map[string]any
	_ = cfg.Decode(&values) // DecodeSettings read it
	remote, err := remoteFields(values)
	return c, remote, err
}

// checkKey reports what is wrong with a key of grok-hub; one that starts with
// other is the hub's other kind of key.
func checkKey(key, other string) (code, msg string) {
	switch {
	case strings.ContainsAny(key, " \t\r\n") || !paramoverride.ValidHeaderValue(key):
		return "pattern", "must not contain spaces or control characters / 不能包含空格或控制字符"
	case strings.HasPrefix(key, other):
		return "wrong_key_kind", "must not be a " + other + "... key: Grok Hub uses it for something else / 不能填写 " + other + "... 密钥，它在 Grok Hub 中另有用途"
	}
	return "", ""
}

// remoteFields are the settings grok-hub owns among values, with their
// strings trimmed.
func remoteFields(values map[string]any) (map[string]any, error) {
	var out map[string]any
	for _, k := range slices.Sorted(maps.Keys(remoteRules)) {
		v, ok := values[k]
		if !ok || v == nil {
			continue
		}
		s, isText := v.(string)
		if isText && !paramoverride.ValidHeaderValue(s) {
			return nil, pluginsdk.FieldErrors{}.Add(k, "pattern", k+" must not contain control characters / 不能包含控制字符").Err()
		}
		if isText {
			v = strings.TrimSpace(s)
		}
		if k == "default_base_url" {
			base, err := subhubclient.NormalizeBaseURL(v.(string))
			if err != nil {
				return nil, pluginsdk.FieldErrors{}.Add(k, "invalid_url", err.Error()).Err()
			}
			v = base
		}
		if out == nil {
			out = map[string]any{}
		}
		out[k] = v
	}
	return out, nil
}

// Configure implements pluginsdk.Configurer. It only reads: settings of
// grok-hub that are still stored here never overwrite the hub's.
func (p *Plugin) Configure(_ context.Context, cfg pluginsdk.Config) error {
	c, _, err := parseSettings(cfg)
	if err != nil {
		return err
	}
	p.connection.Store(c)
	p.remote.Reset()
	return nil
}

// ValidateSettings implements pluginsdk.SettingsValidator. Settings grok-hub
// owns go to the hub; what is stored here is the connection alone.
func (p *Plugin) ValidateSettings(ctx context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	c, remote, err := parseSettings(cfg)
	if err != nil {
		return nil, err
	}
	if len(remote) > 0 && c.HubBaseURL != "" && c.HubAPIKey != "" && p.host() != nil {
		if _, r, err := p.pushRemoteSettings(ctx, *c, remote); err != nil || !succeeded(r) {
			return nil, settingsPushError(c, r, err)
		}
	}
	return json.Marshal(c)
}

func settingsPushError(c *Connection, r *pluginv1.ExecutionHTTPResponse, err error) error {
	if subhubclient.IsUnsavedHostError(err) {
		return pluginsdk.FieldErrors{}.Add("hub_base_url", "hub_url_not_saved",
			"save the new Grok Hub address first, then change the hub's settings / 请先单独保存新的 Grok Hub 服务地址，再修改 Hub 设置").Err()
	}
	return pluginsdk.FieldErrors{}.Add("hub_base_url", "hub_sync_failed",
		"cannot save the settings on Grok Hub / 无法将设置保存到 Grok Hub: "+subhubclient.DescribeFailure(HubIdentity, r, err, c.HubAPIKey)).Err()
}

func (p *Plugin) saved() Connection { return *p.connection.Load() }

func (p *Plugin) savedConnection() (base, key string) {
	c := p.saved()
	return c.HubBaseURL, c.HubAPIKey
}

// hubAddress is grok-hub's address for a request the core sends.
func (p *Plugin) hubAddress() (string, error) {
	if base := p.saved().HubBaseURL; base != "" {
		return base, nil
	}
	return "", status.Error(codes.FailedPrecondition, "the Grok Hub address is not configured in the plugin settings / 未在插件设置中配置 Grok Hub 服务地址")
}

// managedHub is the connection for a route that needs the management key.
func (p *Plugin) managedHub() (Connection, *pluginv1.HTTPResponse) {
	c := p.saved()
	if c.HubBaseURL == "" || c.HubAPIKey == "" {
		return c, notConfigured()
	}
	return c, nil
}

func notConfigured() *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadRequest, "hub_not_configured",
		"enter the Grok Hub address and management key in the plugin settings first / 请先在插件设置中填写 Grok Hub 服务地址与管理密钥")
}

func succeeded(r *pluginv1.ExecutionHTTPResponse) bool {
	return r.GetStatus() >= 200 && r.GetStatus() <= 299
}

// decodeBody reads the body of a route into v; an empty one leaves v alone.
func decodeBody(req *pluginv1.HTTPRequest, v any) *pluginv1.HTTPResponse {
	if len(strings.TrimSpace(string(req.GetBody()))) == 0 || json.Unmarshal(req.GetBody(), v) == nil {
		return nil
	}
	return pluginsdk.BadRequest("body", "invalid_json", "the request body is not valid JSON / 请求体不是合法 JSON")
}
