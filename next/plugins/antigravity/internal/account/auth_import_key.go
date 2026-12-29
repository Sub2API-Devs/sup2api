package account

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// TokenImportPath imports a Google refresh token / JSON payload via antigravity-hub.
	TokenImportPath = "/auth/token/import"
	// KeyVerifyPath verifies an existing agh_ak_... account key via antigravity-hub.
	KeyVerifyPath = "/auth/key/verify"

	hubAccountsImportPath = "/api/v1/accounts/import"
)

// TokenImportRequest is the body of POST /auth/token/import.
type TokenImportRequest struct {
	HubAuthOptions
	RawInput     string `json:"raw_input,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	AccessToken  string `json:"access_token,omitempty"`
	Email        string `json:"email,omitempty"`
}

// KeyVerifyRequest is the body of POST /auth/key/verify.
type KeyVerifyRequest struct {
	AccountAPIKey string `json:"account_api_key"`
	AccountID     int64  `json:"account_id,omitempty"`
}

// AuthCredentialsResponse answers exchange, import, and key verify routes.
type AuthCredentialsResponse struct {
	Credentials Credentials        `json:"credentials"`
	Account     *RemoteAccountView `json:"account,omitempty"`
}

// HandleTokenImport imports a refresh token or JSON credential bundle via antigravity-hub.
func (s *Service) HandleTokenImport(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	hubBase, hubKey, bad := s.requireAdminCallerAndHub(req)
	if bad != nil {
		return bad, nil
	}
	var in TokenImportRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	rawIn := strings.TrimSpace(in.RawInput)
	refTok := strings.TrimSpace(in.RefreshToken)
	accTok := strings.TrimSpace(in.AccessToken)
	if rawIn == "" && refTok == "" {
		return pluginsdk.BadRequest("raw_input", "required", "paste a refresh token (1//...) or credential JSON / 请粘贴 Refresh Token（1//...）或凭证 JSON"), nil
	}
	if email := strings.TrimSpace(in.Email); !hubcfg.IsValidHeaderValue(email) {
		return pluginsdk.BadRequest("email", "pattern", "email must not contain control characters / email 不能包含控制字符"), nil
	}
	if bad := s.resolveOuterProxyTicket(ctx, req, &in.HubAuthOptions); bad != nil {
		return bad, nil
	}
	extra := map[string]any{}
	putTrimmed(extra, "raw_input", rawIn)
	putTrimmed(extra, "refresh_token", refTok)
	putTrimmed(extra, "access_token", accTok)
	putTrimmed(extra, "email", in.Email)

	r, _, bad := s.postHubAuthWithReauthFallback(ctx, req, hubBase, hubKey, hubAccountsImportPath, in.HubAuthOptions, extra, refTok, accTok, rawIn)
	if bad != nil {
		return bad, nil
	}
	resp, bad := s.finalizeAuthAccountPayload(ctx, in.AccountID, hubData(r.GetBody()), "")
	if bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(resp), nil
}

// HandleKeyVerify verifies an existing agh_ak_... account key via subhubclient.VerifyAccountSelf.
func (s *Service) HandleKeyVerify(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	if s.host() == nil {
		return errNotReady(), nil
	}
	var in KeyVerifyRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	if in.AccountID > 0 {
		if denied := s.checkAccountUpdateScope(ctx, req, in.AccountID); denied != nil {
			return denied, nil
		}
	}
	key := strings.TrimSpace(in.AccountAPIKey)
	if key == "" || key == MaskedSecret {
		return pluginsdk.BadRequest("account_api_key", "required", "paste the full agh_ak_... account API key / 请粘贴完整的 agh_ak_... 单号密钥"), nil
	}
	if !hubcfg.IsValidSecretToken(key) {
		return pluginsdk.BadRequest("account_api_key", "pattern", "account_api_key must not contain spaces or control characters / account_api_key 不能包含空格或控制字符"), nil
	}
	hubBase, err := hubcfg.NormalizeBaseURL(s.settings().HubBaseURL)
	if err != nil || hubBase == "" {
		return flowError("hub_not_configured", "configure Antigravity Hub service URL in plugin settings first / 请先在插件设置中配置 Antigravity Hub 服务地址"), nil
	}
	self, vErr := subhubclient.VerifyAccountSelf(ctx, s.host(), hubBase, key)
	if vErr != nil {
		return mapKeyVerifyRouteError(vErr, key), nil
	}
	view := parseRemoteAccountView(gjson.ParseBytes(self.Data), self.RemoteAccountID)
	view.Email = cmp.Or(view.Email, self.Email)
	creds := credentialsFromRemoteView(view, key)
	s.recordVerifiedAccountSideEffects(ctx, in.AccountID, key, view)
	return pluginsdk.DataResponse(AuthCredentialsResponse{Credentials: creds, Account: &view}), nil
}

func mapKeyVerifyRouteError(err error, key string) *pluginv1.HTTPResponse {
	var he *subhubclient.HubError
	if errors.As(err, &he) {
		if he.Status == http.StatusUnauthorized || he.Status == http.StatusForbidden {
			return pluginsdk.ErrorResponse(
				http.StatusBadRequest,
				"invalid_account_key",
				"Antigravity Hub rejected this account API key; copy an active agh_ak_... key from Antigravity Hub / Antigravity Hub 拒绝了该单号密钥，请从 Antigravity Hub 复制有效的 agh_ak_... 密钥",
			)
		}
		if he.Status == 0 {
			return pluginsdk.ErrorResponse(http.StatusBadGateway, "hub_unreachable", subhubclient.RedactSecrets(he.Message, key))
		}
		return pluginsdk.ErrorResponse(http.StatusBadGateway, cmp.Or(he.Code, "upstream_error"), subhubclient.RedactSecrets(he.Message, key))
	}
	return pluginsdk.Unavailable("verify account key / 校验单号密钥失败: " + subhubclient.RedactSecrets(err.Error(), key))
}

func (s *Service) finalizeAuthAccountPayload(
	ctx context.Context,
	localAccountID int64,
	data gjson.Result,
	fallbackKey string,
) (AuthCredentialsResponse, *pluginv1.HTTPResponse) {
	accObj := data.Get("account")
	if !accObj.IsObject() {
		accObj = data
	}
	key := cmp.Or(
		strings.TrimSpace(data.Get("account_api_key").Str),
		strings.TrimSpace(data.Get("api_key").Str),
		strings.TrimSpace(accObj.Get("account_api_key").Str),
		strings.TrimSpace(fallbackKey),
	)
	if key == "" {
		return AuthCredentialsResponse{}, upstreamError("upstream_error", "Antigravity Hub response is missing account_api_key / Antigravity Hub 响应缺少 account_api_key")
	}
	view := parseRemoteAccountView(accObj, 0)
	creds := credentialsFromRemoteView(view, key)
	s.recordVerifiedAccountSideEffects(ctx, localAccountID, key, view)
	return AuthCredentialsResponse{Credentials: creds, Account: &view}, nil
}

func (s *Service) recordVerifiedAccountSideEffects(ctx context.Context, localID int64, key string, view RemoteAccountView) {
	if localID <= 0 {
		return
	}
	s.StoreHubBinding(ctx, localID, view.RemoteAccountID, key)
	sum := summaryFromRemoteView(view, s.now().Unix())
	if sum.known() {
		s.StoreSummary(ctx, localID, sum)
	}
	if iss, ok := issueFromRemoteSummary(sum, s.now().Unix()); ok {
		_ = s.issues.SaveIssue(ctx, localID, iss)
	}
}

func (s *Service) postHubAuthWithReauthFallback(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	hubBase, hubKey, path string,
	opts HubAuthOptions,
	extra map[string]any,
	extraSecrets ...string,
) (*pluginv1.ExecutionHTTPResponse, reauthSkipMode, *pluginv1.HTTPResponse) {
	payload, autoResolved, bad := s.prepareHubAuthPayload(ctx, req, opts, extra, reauthSkipNone)
	if bad != nil {
		return nil, reauthSkipNone, bad
	}
	r, err := s.fetchHubJSON(ctx, http.MethodPost, hubBase+path, hubKey, payload)
	skipMode := reauthSkipNone
	if (autoResolved || opts.AccountID > 0) && err == nil && r != nil && isHubAccountNotFound(r.GetStatus(), r.GetBody()) {
		skipMode, r, err = s.retryWithoutStaleTarget(ctx, hubBase+path, hubKey, payload, r, err)
	}
	secrets := append([]string{hubKey, opts.ProxyURL, opts.AccountAPIKey}, extraSecrets...)
	if failResp := hubFailure(r, err, secrets...); failResp != nil {
		return nil, reauthSkipNone, failResp
	}
	return r, skipMode, nil
}

func (s *Service) retryWithoutStaleTarget(
	ctx context.Context,
	fullURL, hubKey string,
	payload map[string]any,
	r *pluginv1.ExecutionHTTPResponse,
	err error,
) (reauthSkipMode, *pluginv1.ExecutionHTTPResponse, error) {
	skipMode := reauthSkipNone
	_, hadKey := payload["account_api_key"]
	_, hadRemoteID := payload["remote_account_id"]
	if hadKey && hadRemoteID {
		delete(payload, "account_api_key")
		skipMode = reauthSkipKeyOnly
		r, err = s.fetchHubJSON(ctx, http.MethodPost, fullURL, hubKey, payload)
	}
	if err == nil && r != nil && isHubAccountNotFound(r.GetStatus(), r.GetBody()) {
		delete(payload, "account_api_key")
		delete(payload, "remote_account_id")
		delete(payload, "account_id")
		skipMode = reauthSkipAll
		r, err = s.fetchHubJSON(ctx, http.MethodPost, fullURL, hubKey, payload)
	}
	return skipMode, r, err
}

func isHubAccountNotFound(st int32, body []byte) bool {
	if st != http.StatusNotFound {
		return false
	}
	code, _ := subhubclient.ExtractError(body)
	return code == "account_not_found" || code == "not_found"
}

func (s *Service) prepareHubAuthPayload(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	opts HubAuthOptions,
	extra map[string]any,
	skipMode reauthSkipMode,
) (map[string]any, bool, *pluginv1.HTTPResponse) {
	for _, item := range []struct{ field, val string }{
		{"proxy_url", opts.ProxyURL},
		{"name", opts.Name},
		{"redirect_uri", opts.RedirectURI},
	} {
		if !hubcfg.IsValidHeaderValue(strings.TrimSpace(item.val)) {
			return nil, false, pluginsdk.BadRequest(item.field, "pattern", item.field+" must not contain control characters / "+item.field+" 不能包含控制字符")
		}
	}
	reauthKey, remoteID, autoResolved, bad := s.resolveReauthTarget(ctx, req, opts, skipMode)
	if bad != nil {
		return nil, false, bad
	}
	if opts.AccountID <= 0 && opts.RemoteAccountID > 0 && reauthKey == "" && skipMode == reauthSkipNone {
		return nil, false, pluginsdk.ErrorResponse(
			http.StatusForbidden,
			"forbidden",
			"remote_account_id requires account_id or matching account_api_key / 未保存账号传入 remote_account_id 时必须同时提供对应的明文 account_api_key",
		)
	}
	out := make(map[string]any, 8+len(extra))
	for k, v := range extra {
		out[k] = v
	}
	putTrimmed(out, "proxy_url", opts.ProxyURL)
	putTrimmed(out, "name", opts.Name)
	putTrimmed(out, "redirect_uri", opts.RedirectURI)
	putTrimmed(out, "account_api_key", reauthKey)
	if opts.ClearProxy {
		out["clear_proxy"] = true
	}
	if remoteID > 0 {
		out["remote_account_id"] = remoteID
		out["account_id"] = remoteID
	}
	return out, autoResolved, nil
}

func (s *Service) resolveReauthTarget(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	opts HubAuthOptions,
	skipMode reauthSkipMode,
) (reauthKey string, remoteID int64, autoResolved bool, bad *pluginv1.HTTPResponse) {
	if opts.AccountID > 0 {
		if denied := s.checkAccountUpdateScope(ctx, req, opts.AccountID); denied != nil {
			return "", 0, false, denied
		}
	}
	key := strings.TrimSpace(opts.AccountAPIKey)
	if key != "" && key != MaskedSecret {
		if !hubcfg.IsValidSecretToken(key) {
			return "", 0, false, pluginsdk.BadRequest("account_api_key", "pattern", "account_api_key must not contain spaces or control characters / account_api_key 不能包含空格或控制字符")
		}
		if skipMode != reauthSkipNone {
			return "", 0, false, nil
		}
		return key, max(opts.RemoteAccountID, 0), false, nil
	}
	if opts.AccountID <= 0 || skipMode == reauthSkipAll {
		return "", 0, false, nil
	}
	acc, loadBad := s.loadLocalAccount(ctx, opts.AccountID)
	if loadBad != nil {
		return "", 0, false, loadBad
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	bind, _ := s.LoadHubBinding(ctx, opts.AccountID)
	effRemote := cmp.Or(creds.RemoteAccountID, bind.RemoteAccountID)
	if skipMode == reauthSkipKeyOnly {
		return "", effRemote, effRemote > 0, nil
	}
	cleanKey := subhubclient.CleanSecret(creds.AccountAPIKey)
	return cleanKey, effRemote, cleanKey != "" || effRemote > 0, nil
}

func (s *Service) resolveOuterProxyTicket(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	opts *HubAuthOptions,
) *pluginv1.HTTPResponse {
	if strings.TrimSpace(opts.ProxyURL) != "" {
		hasTicket := strings.TrimSpace(pluginsdk.Header(req, subhubclient.HeaderProxyTicket)) != ""
		if hasTicket || s.hostSupportsProxyTickets(ctx) {
			return pluginsdk.ErrorResponse(
				http.StatusBadRequest,
				"proxy_ticket_required",
				"raw proxy_url is not allowed; send X-Sub2API-Proxy-Ticket / 不允许直接传入明文 proxy_url，请通过代理票据请求头 X-Sub2API-Proxy-Ticket 传递",
			)
		}
		return nil
	}
	proxyURL, bad := subhubclient.ResolveProxyTicket(ctx, req)
	opts.ProxyURL = proxyURL
	return bad
}

func (s *Service) hostSupportsProxyTickets(ctx context.Context) bool {
	if s.host() == nil || s.host().Client() == nil {
		return false
	}
	_, err := pluginsdk.ResolveProxyTicket(ctx, "_")
	return status.Code(err) != codes.Unimplemented
}

func putTrimmed(m map[string]any, key, val string) {
	if v := strings.TrimSpace(val); v != "" {
		m[key] = v
	}
}
