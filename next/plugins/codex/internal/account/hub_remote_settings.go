package account

import (
	"cmp"
	"context"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

const (
	// HubSettingsRoutePath is the admin route proxying authoritative codex-hub global settings.
	HubSettingsRoutePath = "/hub/settings"

	remoteSettingsTTL      = l1CacheTTL
	remoteSettingsRetryTTL = 5 * time.Second
	settingsPullTimeout    = 5 * time.Second
)

type pendingSettingsPush struct {
	hubBase  string
	hubKey   string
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
}

// HubSettingsRouteResponse answers GET /hub/settings and PUT /hub/settings.
type HubSettingsRouteResponse struct {
	Configured bool                   `json:"configured"`
	Reachable  bool                   `json:"reachable"`
	Warning    string                 `json:"warning,omitempty"`
	Settings   *HubRemoteSettingsView `json:"settings,omitempty"`
}

// StoreRemoteSettings caches an authoritative remote settings snapshot in memory.
func (s *Service) StoreRemoteSettings(st *persona.Settings) {
	if s == nil || st == nil {
		return
	}
	cp := clonePersonaSettings(st)
	exp := s.now().Add(remoteSettingsTTL)
	s.remoteMu.Lock()
	s.remoteSettings = cp
	s.remoteSettingsExpiresAt = exp
	s.remoteMu.Unlock()
}

func (s *Service) resetRemoteSettingsCache() {
	if s == nil {
		return
	}
	s.remoteMu.Lock()
	s.remoteSettings = nil
	s.remoteSettingsExpiresAt = time.Time{}
	s.remoteMu.Unlock()
}

func (s *Service) markRemoteSettingsRetryBackoff() {
	if s == nil {
		return
	}
	retryAt := s.now().Add(remoteSettingsRetryTTL)
	s.remoteMu.Lock()
	s.remoteSettingsExpiresAt = retryAt
	s.remoteMu.Unlock()
}

// EffectiveRemoteSettings returns cached remote codex-hub settings merged with local connection
// credentials, falling back to local defaults before codex-hub has been reached.
func (s *Service) EffectiveRemoteSettings() *persona.Settings {
	local := s.settings()
	if s == nil {
		return local
	}
	now := s.now()
	s.remoteMu.RLock()
	rem := s.remoteSettings
	exp := s.remoteSettingsExpiresAt
	s.remoteMu.RUnlock()
	if rem == nil {
		return local
	}
	if !now.Before(exp) {
		s.triggerRemoteSettingsRefreshAsync()
	}
	cp := clonePersonaSettings(rem)
	cp.HubBaseURL = local.HubBaseURL
	cp.HubAPIKey = local.HubAPIKey
	return cp
}

func (s *Service) triggerRemoteSettingsRefreshAsync() {
	if s == nil || s.host() == nil {
		return
	}
	if _, _, ok := validHubAdminConfig(s.settings()); !ok {
		return
	}
	if !s.remoteRefreshInflight.CompareAndSwap(false, true) {
		return
	}
	started := s.goBackground(func(bctx context.Context) {
		defer s.remoteRefreshInflight.Store(false)
		_, _, _ = s.fetchAndCacheRemoteSettings(bctx)
	})
	if !started {
		s.remoteRefreshInflight.Store(false)
	}
}

func (s *Service) refreshRemoteSettingsIfStale(ctx context.Context) {
	if s == nil || s.host() == nil {
		return
	}
	if _, _, ok := validHubAdminConfig(s.settings()); !ok {
		return
	}
	now := s.now()
	s.remoteMu.RLock()
	fresh := now.Before(s.remoteSettingsExpiresAt)
	s.remoteMu.RUnlock()
	if fresh {
		return
	}
	_, _, _ = s.fetchAndCacheRemoteSettings(ctx)
}

func (s *Service) fetchAndCacheRemoteSettings(ctx context.Context) (*persona.Settings, string, bool) {
	hubBase, hubKey, ok := validHubAdminConfig(s.settings())
	h := s.host()
	if !ok || h == nil {
		return nil, "", false
	}
	pctx, cancel := context.WithTimeout(ctx, settingsPullTimeout)
	defer cancel()
	r, err := sendHubJSONWithHost(pctx, h, http.MethodGet, hubBase+HubSettingsPath, hubKey, nil, false)
	if status.Code(err) == codes.Unimplemented {
		return nil, "", false
	}
	if err != nil || r == nil || r.GetStatus() < 200 || r.GetStatus() > 299 {
		s.markRemoteSettingsRetryBackoff()
		return nil, formatHubWarning(r, err, hubKey), false
	}
	data := unwrapHubData(r.GetBody())
	if !hasHubSettingsFields(data) {
		// Another service answered: its defaults-filled form must not be taken for the hub's settings.
		s.markRemoteSettingsRetryBackoff()
		return nil, "the answer has no Codex Hub settings; check the service URL / 响应中没有 Codex Hub 的设置，请检查服务地址", false
	}
	parsed := parseRemoteSettingsFromHubData(data)
	s.StoreRemoteSettings(parsed)
	return parsed, "", true
}

// ValidateAndPushRemoteSettings pushes explicit remote-owned settings submitted through
// ValidateSettings to codex-hub when Hub connection credentials are configured. When the submitted
// hub_base_url is a brand-new host not yet saved in core's ui.settings.upstreamFields allowlist,
// it stashes a one-shot pending push flushed by the immediately following Configure call.
func (s *Service) ValidateAndPushRemoteSettings(ctx context.Context, st *persona.Settings) error {
	if s == nil || st == nil || s.host() == nil {
		return nil
	}
	hubBase, hubKey, ok := validHubAdminConfig(st)
	if !ok {
		return nil
	}
	err := s.PushSettingsToHub(ctx, hubBase, hubKey, st)
	if status.Code(err) == codes.Unimplemented {
		s.clearPendingRemotePush()
		s.StoreRemoteSettings(st)
		return nil
	}
	if isUnsavedUpstreamHostError(err) {
		s.setPendingRemotePush(hubBase, hubKey, st)
		return nil
	}
	if err != nil {
		msg := "cannot sync settings to Codex Hub / 无法向 Codex Hub 同步设置: " + RedactSecrets(err.Error(), hubKey)
		return fieldcheck.Check(nil).Add("hub_base_url", "hub_sync_failed", msg).Err()
	}
	s.clearPendingRemotePush()
	s.StoreRemoteSettings(st)
	return nil
}

func isUnsavedUpstreamHostError(err error) bool {
	if status.Code(err) != codes.PermissionDenied {
		return false
	}
	msg := status.Convert(err).Message()
	return strings.Contains(msg, "ui.settings.upstreamFields") ||
		strings.Contains(msg, "neither one of the manifest's externalServices")
}

func (s *Service) setPendingRemotePush(hubBase, hubKey string, st *persona.Settings) {
	if s == nil || st == nil {
		return
	}
	cp := clonePersonaSettings(st)
	s.remoteMu.Lock()
	s.pendingRemotePush = &pendingSettingsPush{hubBase: hubBase, hubKey: hubKey, settings: cp}
	s.remoteMu.Unlock()
}

func (s *Service) clearPendingRemotePush() {
	if s == nil {
		return
	}
	s.remoteMu.Lock()
	s.pendingRemotePush = nil
	s.remoteMu.Unlock()
}

func (s *Service) takePendingRemotePush(hubBase, hubKey string) *persona.Settings {
	if s == nil {
		return nil
	}
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	p := s.pendingRemotePush
	s.pendingRemotePush = nil
	if p == nil || p.hubBase != hubBase || p.hubKey != hubKey {
		return nil
	}
	return p.settings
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
	parsed, warn, ok := s.fetchAndCacheRemoteSettings(ctx)
	if !ok {
		return pluginsdk.DataResponse(HubSettingsRouteResponse{
			Configured: true,
			Reachable:  false,
			Warning:    cmp.Or(warn, "cannot reach Codex Hub / 无法连接 Codex Hub"),
		}), nil
	}
	view := toHubRemoteSettingsView(parsed)
	return pluginsdk.DataResponse(HubSettingsRouteResponse{
		Configured: true,
		Reachable:  true,
		Settings:   &view,
	}), nil
}

// HandlePutHubSettings validates and writes global runtime settings directly to PUT <hub>/api/v1/settings.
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
	st, _, err := persona.ParseAndValidateSettings(req.GetBody())
	if err != nil {
		if fe, okFE := pluginsdk.AsFieldErrors(err); okFE {
			return pluginsdk.FieldErrorResponse("invalid request / 请求参数不正确", fe), nil
		}
		return pluginsdk.BadRequest("", "invalid_settings", err.Error()), nil
	}
	pctx, cancel := context.WithTimeout(ctx, settingsPushTimeout)
	defer cancel()
	r, pErr := sendHubJSONWithHost(pctx, s.host(), http.MethodPut, hubBase+HubSettingsPath, hubKey, st.HubSettingsPayload(), false)
	if failResp := mapHubHTTPFailure(r, pErr, hubKey); failResp != nil {
		return failResp, nil
	}
	eff := st
	if data := unwrapHubData(r.GetBody()); hasHubSettingsFields(data) {
		eff = parseRemoteSettingsFromHubData(data)
	}
	s.StoreRemoteSettings(eff)
	view := toHubRemoteSettingsView(eff)
	return pluginsdk.DataResponse(HubSettingsRouteResponse{
		Configured: true,
		Reachable:  true,
		Settings:   &view,
	}), nil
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
	return &cp
}
