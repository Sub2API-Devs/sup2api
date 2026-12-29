package account

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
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

// HandleHubTest serves POST /hub/test via subhubclient.ConnectionTest.
func (s *Service) HandleHubTest(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	test := subhubclient.ConnectionTest{
		Identity:     hubcfg.HubIdentity,
		Host:         s.host,
		Saved:        s.connection,
		IsAuthAnswer: isHubOverview,
		IsHealth:     isHubHealth,
	}
	if s.testsManagementKey(req) {
		test.IsHealth = func([]byte) bool { return true }
	}
	return test.HandleTestConnection(ctx, req)
}

func (s *Service) testsManagementKey(req *pluginv1.HTTPRequest) bool {
	var in subhubclient.ConnectionTestRequest
	_ = decodeOptionalJSON(req, &in)
	if in.HubAPIKey != nil && strings.TrimSpace(*in.HubAPIKey) != MaskedSecret {
		return strings.TrimSpace(*in.HubAPIKey) != ""
	}
	return subhubclient.CleanSecret(s.settings().HubAPIKey) != ""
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
	hubBase, hubKey, ok := validHubAdminConfig(s.settings())
	if !ok {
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
	hubBase, hubKey, bad := s.requireAdminCallerAndHub(req)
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
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	h := s.host()
	if h == nil {
		return errNotReady(), nil
	}
	var in AccountRemoteRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	if in.AccountID <= 0 {
		return pluginsdk.BadRequest("account_id", "required", "account_id is required / 缺少 account_id"), nil
	}
	if denied := s.checkAccountReadScope(ctx, req, in.AccountID); denied != nil {
		return denied, nil
	}
	acc, bad := s.loadLocalAccount(ctx, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	return s.fetchAndCacheRemoteAccount(ctx, in.AccountID, acc), nil
}

func (s *Service) loadLocalAccount(ctx context.Context, accountID int64) (*pluginv1.Account, *pluginv1.HTTPResponse) {
	acc, err := s.host().Account(ctx, accountID)
	if status.Code(err) == codes.NotFound {
		return nil, pluginsdk.ErrorResponse(http.StatusNotFound, "account_not_found", "no such Google Antigravity account / 找不到该 Google Antigravity 账号")
	}
	if err != nil {
		return nil, pluginsdk.Unavailable("read the account / 读取账号失败: " + err.Error())
	}
	if !KnownAccountType(acc.GetType()) {
		return nil, pluginsdk.BadRequest("account_id", "account_type", "not a Google Antigravity account / 不是 Google Antigravity 账号")
	}
	return acc, nil
}

func (s *Service) fetchAndCacheRemoteAccount(ctx context.Context, localID int64, acc *pluginv1.Account) *pluginv1.HTTPResponse {
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	bind, _ := s.LoadHubBinding(ctx, localID)
	remoteID := cmp.Or(creds.RemoteAccountID, bind.RemoteAccountID)
	acctKey := subhubclient.CleanSecret(creds.AccountAPIKey)
	st := s.settings()
	hubBase, urlErr := hubcfg.NormalizeBaseURL(st.HubBaseURL)
	hubKey := subhubclient.CleanSecret(st.HubAPIKey)

	if urlErr != nil || hubBase == "" {
		return pluginsdk.DataResponse(AccountRemoteResponse{
			Reachable: false,
			Warning:   "Antigravity Hub service URL is not configured / 未配置 Antigravity Hub 服务地址",
		})
	}
	if acctKey == "" && (remoteID <= 0 || hubKey == "") {
		return pluginsdk.DataResponse(AccountRemoteResponse{
			Reachable: false,
			Warning:   "account has no bound Antigravity Hub key or remote ID / 账号尚未绑定 Antigravity Hub 密钥或远端 ID",
		})
	}
	r, fErr := s.fetchLiveAccountFromHub(ctx, hubBase, hubKey, remoteID, acctKey, bind.KeyHash)
	if !hubSucceeded(r, fErr) {
		return pluginsdk.DataResponse(AccountRemoteResponse{
			Reachable: false,
			Warning:   describeHubFailure(r, fErr, hubKey, acctKey),
		})
	}
	accObj := unwrapHubAccountObject(r.GetBody())
	view := parseRemoteAccountView(accObj, remoteID)
	if view.RemoteAccountID > 0 || acctKey != "" {
		s.StoreHubBinding(ctx, localID, view.RemoteAccountID, acctKey)
	}
	sum := summaryFromRemoteView(view, s.now().Unix())
	if sum.known() {
		s.StoreSummary(ctx, localID, sum)
	}
	return pluginsdk.DataResponse(AccountRemoteResponse{
		Reachable: true,
		Account:   &view,
	})
}

func (s *Service) fetchLiveAccountFromHub(
	ctx context.Context,
	hubBase, hubKey string,
	remoteID int64,
	acctKey, bindKeyHash string,
) (*pluginv1.ExecutionHTTPResponse, error) {
	if remoteID > 0 && hubKey != "" {
		urlStr := hubBase + subhubclient.HubAccountsPrefix + strconv.FormatInt(remoteID, 10)
		r, err := s.sendHub(ctx, subhubclient.Request{
			Method:  http.MethodGet,
			URL:     urlStr,
			Bearer:  hubKey,
			Headers: subhubclient.VerifyKeyHashHeaders(hubcfg.HubIdentity, acctKey, bindKeyHash),
		})
		if err == nil && r != nil && r.GetStatus() == http.StatusNotFound && acctKey != "" {
			return s.fetchHubJSON(ctx, http.MethodGet, hubBase+subhubclient.HubAccountInfoPath, acctKey, nil)
		}
		return r, err
	}
	return s.fetchHubJSON(ctx, http.MethodGet, hubBase+subhubclient.HubAccountInfoPath, acctKey, nil)
}

func unwrapHubAccountObject(body []byte) gjson.Result {
	data := hubData(body)
	if accObj := data.Get("account"); accObj.IsObject() {
		return accObj
	}
	return data
}
