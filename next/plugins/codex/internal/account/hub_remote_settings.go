package account

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// HubSettingsRoutePath is the admin route proxying authoritative codex-hub global settings.
	HubSettingsRoutePath = "/hub/settings"

	settingsPullTimeout = 5 * time.Second
)

type pendingSettingsPush struct {
	hubBase  string
	hubKey   string
	raw      []byte // as submitted
	settings *persona.Settings
}

// HubRemoteSettingsView represents the authoritative global settings stored in codex-hub.
type HubRemoteSettingsView struct {
	UserAgent               string  `json:"user_agent"`
	Originator              string  `json:"originator"`
	SessionPoolSize         int     `json:"session_pool_size"`
	SessionTTLMinutes       int     `json:"session_ttl_minutes"`
	TurnPoolSize            int     `json:"turn_pool_size"`
	TurnTTLMinutes          int     `json:"turn_ttl_minutes"`
	NativeWebSocketEnabled  bool    `json:"native_websocket_enabled"`
	WSMaxConnections        int     `json:"ws_max_connections"`
	TelemetryEnabled        bool    `json:"telemetry_enabled"`
	EncryptedRectifyEnabled bool    `json:"encrypted_rectify_enabled"`
	AutoResetEnabled        bool    `json:"auto_reset_enabled"`
	AutoResetThresholdDir   string  `json:"auto_reset_threshold_dir"`
	AutoResetDays           float64 `json:"auto_reset_days"`
	AutoCreditsEnabled      bool    `json:"auto_credits_enabled"`
	RequireProxy            *bool   `json:"require_proxy,omitempty"` // nil: codex-hub does not have it
	Timezone                string  `json:"timezone,omitempty"`      // "": codex-hub does not have it
}

// HubSettingsRouteResponse answers GET /hub/settings and PUT /hub/settings.
type HubSettingsRouteResponse struct {
	Configured bool                   `json:"configured"`
	Reachable  bool                   `json:"reachable"`
	Warning    string                 `json:"warning,omitempty"`
	Settings   *HubRemoteSettingsView `json:"settings,omitempty"`
	// ServerTimezone is the zone the time zone setting "server" stands for.
	ServerTimezone string `json:"server_timezone,omitempty"`
}

// hubSettingsAnswer answers with the settings codex-hub has.
func hubSettingsAnswer(st *persona.Settings) *pluginv1.HTTPResponse {
	view := toHubRemoteSettingsView(st)
	return pluginsdk.DataResponse(HubSettingsRouteResponse{
		Configured: true, Reachable: true, Settings: &view, ServerTimezone: st.ServerTimezone,
	})
}

// StoreRemoteSettings caches an authoritative remote settings snapshot in memory.
func (s *Service) StoreRemoteSettings(st *persona.Settings) {
	s.remote.Store(clonePersonaSettings(st))
}

// EffectiveRemoteSettings returns cached remote codex-hub settings merged with local connection
// credentials, falling back to local defaults before codex-hub has been reached. It is called for
// every request and never waits for the hub: expired settings stay in use while they are read
// again in the background.
func (s *Service) EffectiveRemoteSettings() *persona.Settings {
	local := s.settings()
	known, ok := s.remote.Peek()
	if !ok {
		return local
	}
	cp := clonePersonaSettings(known)
	cp.HubBaseURL = local.HubBaseURL
	cp.HubAPIKey = local.HubAPIKey
	return cp
}

func (s *Service) refreshRemoteSettingsIfStale(ctx context.Context) {
	if _, _, ok := validHubAdminConfig(s.settings()); ok && s.host() != nil {
		_, _, _ = s.remote.Get(ctx)
	}
}

// pullRemoteSettings reads the settings from codex-hub.
func (s *Service) pullRemoteSettings(ctx context.Context) (*persona.Settings, error) {
	hubBase, hubKey, ok := validHubAdminConfig(s.settings())
	if !ok {
		return nil, errors.New("Codex Hub is not configured / 未配置 Codex Hub")
	}
	return s.readRemoteSettings(ctx, hubBase, hubKey)
}

func (s *Service) readRemoteSettings(ctx context.Context, hubBase, hubKey string) (*persona.Settings, error) {
	pctx, cancel := context.WithTimeout(ctx, settingsPullTimeout)
	defer cancel()
	r, err := s.fetchHubJSON(pctx, http.MethodGet, hubBase+subhubclient.HubSettingsPath, hubKey, nil)
	if subhubclient.IsUnsavedHostError(err) {
		return nil, err
	}
	if !hubSucceeded(r, err) {
		return nil, errors.New(describeHubFailure(r, err, hubKey))
	}
	data := hubData(r.GetBody())
	if !hasHubSettingsFields(data) {
		// Another service answered: its defaults-filled form must not be taken for the hub's settings.
		return nil, errors.New("the answer has no Codex Hub settings; check the service URL / 响应中没有 Codex Hub 的设置，请检查服务地址")
	}
	return parseRemoteSettingsFromHubData(data), nil
}

// completeSettings is st, parsed from raw, with the fields raw leaves out as codex-hub has them.
// Without this they would be sent as defaults and reset the hub's settings.
func (s *Service) completeSettings(ctx context.Context, hubBase, hubKey string, raw []byte, st *persona.Settings) (*persona.Settings, error) {
	if persona.HasAllRemoteOwnedSettingsKeys(raw) {
		known, _ := s.remote.Peek()
		return withoutUnknownSettings(st, known), nil
	}
	current, err := s.readRemoteSettings(ctx, hubBase, hubKey)
	if err != nil {
		return nil, err
	}
	merged, err := persona.MergeSettings(current, raw)
	return withoutUnknownSettings(merged, current), err
}

// withoutUnknownSettings is st without a require_proxy that is off when codex-hub, whose settings
// are current, does not have it yet: it would refuse all of them. One that is on is sent, and
// refused: the hub could not keep to it.
func withoutUnknownSettings(st, current *persona.Settings) *persona.Settings {
	if st == nil || current == nil || current.RequireProxy != nil || st.RequireProxy == nil || *st.RequireProxy {
		return st
	}
	out := clonePersonaSettings(st)
	out.RequireProxy = nil
	return out
}

// pushSubmittedSettings sends the settings raw names to codex-hub and returns those now in force.
func (s *Service) pushSubmittedSettings(ctx context.Context, hubBase, hubKey string, raw []byte, st *persona.Settings) (*persona.Settings, error) {
	full, err := s.completeSettings(ctx, hubBase, hubKey, raw, st)
	if err != nil {
		return nil, err
	}
	return full, s.PushSettingsToHub(ctx, hubBase, hubKey, full)
}

// ValidateAndPushRemoteSettings pushes explicit remote-owned settings submitted through
// ValidateSettings to codex-hub when Hub connection credentials are configured. When the submitted
// hub_base_url is a brand-new host not yet saved in core's ui.settings.upstreamFields allowlist,
// it stashes a one-shot pending push flushed by the immediately following Configure call.
func (s *Service) ValidateAndPushRemoteSettings(ctx context.Context, raw []byte, st *persona.Settings) error {
	if st == nil || s.host() == nil {
		return nil
	}
	hubBase, hubKey, ok := validHubAdminConfig(st)
	if !ok {
		return nil
	}
	full, err := s.pushSubmittedSettings(ctx, hubBase, hubKey, raw, st)
	if subhubclient.IsUnsavedHostError(err) {
		s.pendingRemotePush.Store(&pendingSettingsPush{hubBase: hubBase, hubKey: hubKey, raw: bytes.Clone(raw), settings: clonePersonaSettings(st)})
		return nil
	}
	if err != nil {
		msg := "cannot sync settings to Codex Hub / 无法向 Codex Hub 同步设置: " + subhubclient.RedactSecrets(err.Error(), hubKey)
		return fieldcheck.Check(nil).Add("hub_base_url", "hub_sync_failed", msg).Err()
	}
	s.pendingRemotePush.Store(nil)
	s.StoreRemoteSettings(full)
	return nil
}

// HandleGetHubSettings serves GET /hub/settings, degrading cleanly with reachable=false when Hub is down.
func (s *Service) HandleGetHubSettings(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	if s.host() == nil {
		return errNotReady(), nil
	}
	if _, _, ok := validHubAdminConfig(s.settings()); !ok {
		return pluginsdk.DataResponse(HubSettingsRouteResponse{Configured: false, Reachable: false}), nil
	}
	parsed, err := s.pullRemoteSettings(ctx)
	if err != nil {
		return pluginsdk.DataResponse(HubSettingsRouteResponse{Configured: true, Reachable: false, Warning: err.Error()}), nil
	}
	s.StoreRemoteSettings(parsed)
	return hubSettingsAnswer(parsed), nil
}

// HandlePutHubSettings validates and writes global runtime settings directly to PUT <hub>/api/v1/settings.
// Settings the request leaves out keep their value.
func (s *Service) HandlePutHubSettings(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	if s.host() == nil {
		return errNotReady(), nil
	}
	hubBase, hubKey, ok := validHubAdminConfig(s.settings())
	if !ok {
		return flowError(
			"hub_not_configured",
			"configure Codex Hub service URL and management API key in plugin settings first / 请先在 Codex 插件设置中配置 Codex Hub 服务地址与管理密钥",
		), nil
	}
	st, _, err := persona.ParseSubmittedSettings(req.GetBody())
	if err != nil {
		if fe, okFE := pluginsdk.AsFieldErrors(err); okFE {
			return pluginsdk.FieldErrorResponse("invalid request / 请求参数不正确", fe), nil
		}
		return pluginsdk.BadRequest("", "invalid_settings", err.Error()), nil
	}
	if st, err = s.completeSettings(ctx, hubBase, hubKey, req.GetBody(), st); err != nil {
		return upstreamError("upstream_error", err.Error()), nil
	}
	pctx, cancel := context.WithTimeout(ctx, settingsPushTimeout)
	defer cancel()
	r, pErr := s.fetchHubJSON(pctx, http.MethodPut, hubBase+subhubclient.HubSettingsPath, hubKey, st.HubSettingsPayload())
	if failResp := hubFailure(r, pErr, hubKey); failResp != nil {
		return failResp, nil
	}
	eff := st
	if data := hubData(r.GetBody()); hasHubSettingsFields(data) {
		eff = parseRemoteSettingsFromHubData(data)
	}
	s.StoreRemoteSettings(eff)
	return hubSettingsAnswer(eff), nil
}

func clonePersonaSettings(st *persona.Settings) *persona.Settings {
	if st == nil {
		return persona.DefaultSettings()
	}
	cp := *st
	if st.NativeWebSocketEnabled != nil {
		ws := *st.NativeWebSocketEnabled
		cp.NativeWebSocketEnabled = &ws
	}
	if st.RequireProxy != nil {
		cp.RequireProxy = new(*st.RequireProxy)
	}
	return &cp
}
