package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// HubTestPath tests Antigravity Hub connectivity and management API key.
	HubTestPath = subhubclient.HubTestRoutePath
	// HubSettingsRoutePath reads and updates Antigravity Hub global settings.
	HubSettingsRoutePath = "/hub/settings"
	// AccountRemotePath reads live authoritative account state from Antigravity Hub.
	AccountRemotePath = "/account/remote"

	remoteSettingsCallTimeout = 10 * time.Second
)

// HubSettingsRouteResponse answers GET /hub/settings and PUT /hub/settings.
type HubSettingsRouteResponse struct {
	Configured bool                   `json:"configured"`
	Reachable  bool                   `json:"reachable"`
	Warning    string                 `json:"warning,omitempty"`
	Settings   *hubcfg.RemoteSettings `json:"settings,omitempty"`
}

// AccountRemoteRequest is the JSON body of POST /account/remote.
type AccountRemoteRequest struct {
	AccountID int64 `json:"account_id"`
}

// AccountRemoteResponse answers POST /account/remote.
type AccountRemoteResponse struct {
	Reachable bool               `json:"reachable"`
	Warning   string             `json:"warning,omitempty"`
	Account   *RemoteAccountView `json:"account,omitempty"`
}

// HandleHubTest serves POST /hub/test.
func (s *Service) HandleHubTest(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return s.hub.HandleHubTest(ctx, req, isHubHealth, isHubOverview)
}

func isHubHealth(body []byte) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	report := gjson.ParseBytes(body)
	return report.Get("status").Type == gjson.String &&
		(report.Get("bridge_healthy").IsBool() || report.Get("db_healthy").IsBool())
}

func isHubOverview(data json.RawMessage) bool {
	overview := gjson.ParseBytes(data)
	return overview.Get("total_accounts").Type == gjson.Number && overview.Get("active").Type == gjson.Number
}

func (s *Service) pullRemoteSettings(ctx context.Context) (hubcfg.RemoteSettings, error) {
	hubBase, hubKey := s.hub.Connection()
	if hubBase == "" || hubKey == "" {
		return hubcfg.RemoteSettings{}, errors.New("Antigravity Hub is not configured / 未配置 Antigravity Hub")
	}
	pctx, cancel := context.WithTimeout(ctx, remoteSettingsCallTimeout)
	defer cancel()
	r, err := s.fetchHubJSON(pctx, http.MethodGet, hubBase+subhubclient.HubSettingsPath, hubKey, nil)
	if !hubSucceeded(r, err) {
		return hubcfg.RemoteSettings{}, errors.New(describeHubFailure(r, err, hubKey))
	}
	data := hubData(r.GetBody())
	if !hubcfg.HasHubSettingsFields(data) {
		return hubcfg.RemoteSettings{}, errors.New("the answer has no Antigravity Hub settings; check the service URL / 响应中没有 Antigravity Hub 的设置，请检查服务地址")
	}
	return hubcfg.ParseRemoteSettingsFromHubData(data), nil
}

// HandleGetHubSettings serves GET /hub/settings, degrading gracefully with
// reachable=false when Antigravity Hub is unreachable.
func (s *Service) HandleGetHubSettings(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if bad := s.hub.SignedIn(req); bad != nil {
		return bad, nil
	}
	if _, _, bad := s.hub.ManagedHub(); bad != nil {
		return pluginsdk.DataResponse(HubSettingsRouteResponse{Configured: false, Reachable: false}), nil
	}
	parsed, err := s.pullRemoteSettings(ctx)
	if err != nil {
		return pluginsdk.DataResponse(HubSettingsRouteResponse{Configured: true, Reachable: false, Warning: err.Error()}), nil
	}
	cp := hubcfg.CloneRemoteSettings(parsed)
	s.remote.Store(cp)
	return pluginsdk.DataResponse(HubSettingsRouteResponse{
		Configured: true,
		Reachable:  true,
		Settings:   &cp,
	}), nil
}

// HandlePutHubSettings validates the submitted settings and passes just those
// on to PUT <hub>/api/v1/settings, which merges them: a field left out keeps the
// value it has on the hub.
func (s *Service) HandlePutHubSettings(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if bad := s.hub.SignedIn(req); bad != nil {
		return bad, nil
	}
	hubBase, hubKey, bad := s.hub.ManagedHub()
	if bad != nil {
		return bad, nil
	}
	patch, err := hubcfg.ParseRemoteSettingsPatch(req.GetBody())
	if err != nil {
		if fe, okFE := pluginsdk.AsFieldErrors(err); okFE {
			return pluginsdk.FieldErrorResponse("invalid request / 请求参数不正确", fe), nil
		}
		return pluginsdk.BadRequest("", "invalid_settings", err.Error()), nil
	}
	pctx, cancel := context.WithTimeout(ctx, remoteSettingsCallTimeout)
	defer cancel()
	r, pErr := s.fetchHubJSON(pctx, http.MethodPut, hubBase+subhubclient.HubSettingsPath, hubKey, patch)
	if failResp := hubFailure(r, pErr, hubKey); failResp != nil {
		return failResp, nil
	}
	data := hubData(r.GetBody())
	if !hubcfg.HasHubSettingsFields(data) {
		return upstreamError("upstream_error", "the answer has no Antigravity Hub settings; check the service URL / 响应中没有 Antigravity Hub 的设置，请检查服务地址"), nil
	}
	cp := hubcfg.CloneRemoteSettings(hubcfg.ParseRemoteSettingsFromHubData(data))
	s.remote.Store(cp)
	return pluginsdk.DataResponse(HubSettingsRouteResponse{
		Configured: true,
		Reachable:  true,
		Settings:   &cp,
	}), nil
}

// HandleAccountRemote fetches live account state from Antigravity Hub
// (preferring admin GET /api/v1/accounts/:id and falling back to GET /api/v1/account/info).
func (s *Service) HandleAccountRemote(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if bad := s.hub.SignedIn(req); bad != nil {
		return bad, nil
	}
	var in AccountRemoteRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	acc, bad := s.hub.FetchAccount(ctx, req, manifest.AccountsRead, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	return s.fetchAndCacheRemoteAccount(ctx, in.AccountID, acc), nil
}

func (s *Service) fetchAndCacheRemoteAccount(ctx context.Context, localID int64, acc *pluginv1.Account) *pluginv1.HTTPResponse {
	hubBase, hubKey := s.hub.Connection()
	if hubBase == "" {
		return unreachableRemote("Antigravity Hub service URL is not configured / 未配置 Antigravity Hub 服务地址")
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	acctKey := subhubclient.CleanSecret(creds.AccountAPIKey)
	r, asked, err := s.hub.RemoteAccount(ctx, acc)
	if !asked {
		return unreachableRemote("account has no bound Antigravity Hub key or remote ID / 账号尚未绑定 Antigravity Hub 密钥或远端 ID")
	}
	if !hubSucceeded(r, err) {
		return unreachableRemote(describeHubFailure(r, err, hubKey, acctKey))
	}
	view := parseRemoteAccountView(unwrapHubAccountObject(r.GetBody()), creds.RemoteAccountID)
	s.StoreHubBinding(ctx, localID, view.RemoteAccountID, acctKey)
	sum := summaryFromRemoteView(view, s.now().Unix())
	if sum.known() {
		s.StoreSummary(ctx, localID, sum)
	}
	return pluginsdk.DataResponse(AccountRemoteResponse{Reachable: true, Account: &view})
}

func unreachableRemote(warning string) *pluginv1.HTTPResponse {
	return pluginsdk.DataResponse(AccountRemoteResponse{Warning: warning})
}

func unwrapHubAccountObject(body []byte) gjson.Result {
	data := hubData(body)
	if accObj := data.Get("account"); accObj.IsObject() {
		return accObj
	}
	return data
}
