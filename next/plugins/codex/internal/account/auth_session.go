package account

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// KVAuthSessionNamespace binds pending OAuth and device-code session IDs to
	// the initiating console user and target account ID.
	KVAuthSessionNamespace = "auth_session"

	authFlowCodex        = "codex"
	authFlowDevice       = "device"
	codexAuthSessionTTL  = 30 * time.Minute
	deviceAuthSessionTTL = 15 * time.Minute
)

type reauthSkipMode uint8

const (
	reauthSkipNone reauthSkipMode = iota
	reauthSkipKeyOnly
	reauthSkipAll
)

type authSessionBinding struct {
	CallerUserID  int64 `json:"caller_user_id"`
	AccountID     int64 `json:"account_id"`
	DropReauth    bool  `json:"drop_reauth,omitempty"`
	DropReauthKey bool  `json:"drop_reauth_key,omitempty"`
}

func (b authSessionBinding) skipMode() reauthSkipMode {
	if b.DropReauth {
		return reauthSkipAll
	}
	if b.DropReauthKey {
		return reauthSkipKeyOnly
	}
	return reauthSkipNone
}

func authSessionKey(flow, sessionID string) string {
	return flow + ":" + hashAccountKey(sessionID)[:32]
}

func (s *Service) storeAuthSession(
	ctx context.Context,
	flow, sessionID string,
	callerUserID, accountID int64,
	skipMode reauthSkipMode,
	ttl time.Duration,
) *pluginv1.HTTPResponse {
	kv, err := s.kv()
	if err != nil {
		return errNotReady()
	}
	raw, _ := json.Marshal(authSessionBinding{
		CallerUserID:  callerUserID,
		AccountID:     max(accountID, 0),
		DropReauth:    skipMode == reauthSkipAll,
		DropReauthKey: skipMode == reauthSkipKeyOnly,
	})
	if err := kv.Set(ctx, KVAuthSessionNamespace, authSessionKey(flow, sessionID), raw, ttl); err != nil {
		return pluginsdk.Unavailable("save the authorization session / 保存授权会话失败: " + err.Error())
	}
	return nil
}

func (s *Service) verifyAuthSession(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	flow, sessionID string,
	accountID int64,
) (authSessionBinding, *pluginv1.HTTPResponse) {
	kv, err := s.kv()
	if err != nil {
		return authSessionBinding{}, errNotReady()
	}
	raw, found, err := kv.Get(ctx, KVAuthSessionNamespace, authSessionKey(flow, sessionID))
	if err != nil {
		return authSessionBinding{}, pluginsdk.Unavailable("read the authorization session / 读取授权会话失败: " + err.Error())
	}
	var b authSessionBinding
	if !found || len(raw) == 0 || json.Unmarshal(raw, &b) != nil || b.CallerUserID <= 0 {
		return authSessionBinding{}, pluginsdk.ErrorResponse(
			http.StatusNotFound,
			"session_expired",
			"the authorization session expired or does not exist; start again / 授权会话不存在或已过期，请重新发起授权",
		)
	}
	if b.CallerUserID != req.GetCaller().GetUserId() || b.AccountID != max(accountID, 0) {
		return authSessionBinding{}, pluginsdk.ErrorResponse(
			http.StatusForbidden,
			"forbidden",
			"the authorization session does not belong to this caller or account / 该授权会话不属于当前操作人或目标账号",
		)
	}
	return b, nil
}

func (s *Service) deleteAuthSession(ctx context.Context, flow, sessionID string) {
	s.deleteEntry(ctx, KVAuthSessionNamespace, authSessionKey(flow, sessionID))
}

func (s *Service) postHubAuthStart(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	hubBase, hubKey, path string,
	in HubAuthOptions,
) (*pluginv1.ExecutionHTTPResponse, reauthSkipMode, *pluginv1.HTTPResponse) {
	payload, autoResolved, bad := s.prepareHubAuthPayload(ctx, req, in, nil, reauthSkipNone)
	if bad != nil {
		return nil, reauthSkipNone, bad
	}
	r, err := s.fetchHubJSON(ctx, http.MethodPost, hubBase+path, hubKey, payload)
	skipMode := reauthSkipNone
	if (autoResolved || in.AccountID > 0) && err == nil && r != nil && isHubAccountNotFound(r.GetStatus(), r.GetBody()) {
		_, hadKey := payload["account_api_key"]
		_, hadRemoteID := payload["account_id"]
		if hadKey && hadRemoteID {
			delete(payload, "account_api_key")
			skipMode = reauthSkipKeyOnly
			r, err = s.fetchHubJSON(ctx, http.MethodPost, hubBase+path, hubKey, payload)
		}
		if err == nil && r != nil && isHubAccountNotFound(r.GetStatus(), r.GetBody()) {
			delete(payload, "account_api_key")
			delete(payload, "account_id")
			skipMode = reauthSkipAll
			r, err = s.fetchHubJSON(ctx, http.MethodPost, hubBase+path, hubKey, payload)
		}
	}
	if failResp := mapHubHTTPFailure(r, err, hubKey, in.ProxyURL); failResp != nil {
		return nil, reauthSkipNone, failResp
	}
	return r, skipMode, nil
}

func isHubAccountNotFound(status int32, body []byte) bool {
	if status != http.StatusNotFound {
		return false
	}
	code, _ := extractHubError(body)
	return code == "account_not_found" || code == "not_found"
}

func (s *Service) resolveReauthTarget(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	rawKey string,
	accountID int64,
	skipMode reauthSkipMode,
) (reauthKey string, remoteAccountID int64, autoResolved bool, bad *pluginv1.HTTPResponse) {
	h := s.host()
	if accountID > 0 {
		if h == nil {
			return "", 0, false, errNotReady()
		}
		if denied := s.checkAccountUpdateScope(ctx, h, req, accountID); denied != nil {
			return "", 0, false, denied
		}
	}
	key := strings.TrimSpace(rawKey)
	if key != "" && key != MaskedSecret {
		if !codexprim.IsValidHeaderValue(key) || strings.ContainsAny(key, " \t\r\n") {
			return "", 0, false, pluginsdk.BadRequest("account_api_key", "pattern", "account_api_key must not contain spaces or control characters / account_api_key 不能包含空格或控制字符")
		}
		if skipMode != reauthSkipNone {
			return "", 0, false, nil
		}
		return key, 0, false, nil
	}
	if accountID <= 0 || skipMode == reauthSkipAll {
		return "", 0, false, nil
	}
	acc, err := h.Account(ctx, accountID)
	if status.Code(err) == codes.NotFound {
		return "", 0, false, pluginsdk.ErrorResponse(http.StatusNotFound, "account_not_found", "no such ChatGPT (Codex) account / 找不到该 ChatGPT（Codex）账号")
	}
	if err != nil {
		return "", 0, false, pluginsdk.Unavailable("read the account / 读取账号失败: " + err.Error())
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	if skipMode == reauthSkipKeyOnly {
		return "", creds.RemoteAccountID, creds.RemoteAccountID > 0, nil
	}
	return creds.AccountAPIKey, creds.RemoteAccountID, creds.AccountAPIKey != "" || creds.RemoteAccountID > 0, nil
}

func (s *Service) checkAccountUpdateScope(ctx context.Context, h pluginsdk.Host, req *pluginv1.HTTPRequest, accountID int64) *pluginv1.HTTPResponse {
	if h == nil || h.Client() == nil {
		return nil
	}
	resp := pluginsdk.RequireAccounts(ctx, h, req, manifest.AccountsUpdate, accountID)
	if resp == nil || resp.GetStatus() != http.StatusServiceUnavailable {
		return resp
	}
	if _, err := pluginsdk.ResolveAccountScope(ctx, h, req, manifest.AccountsUpdate, accountID); status.Code(err) == codes.Unimplemented {
		return nil
	}
	return resp
}

// FormatAccountProxyURL formats a host-provided AccountProxy into scheme://[user:pass@]host:port.
func FormatAccountProxyURL(p *pluginv1.AccountProxy) string {
	if p == nil {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(p.GetProtocol()))
	host := strings.TrimSpace(p.GetHost())
	port := int(p.GetPort())
	if scheme == "" || host == "" || port <= 0 {
		return ""
	}
	u := &url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
	}
	if p.GetUsername() != "" || p.GetPassword() != "" {
		u.User = url.UserPassword(p.GetUsername(), p.GetPassword())
	}
	return u.String()
}

func (s *Service) resolveOuterProxyTicket(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	opts *HubAuthOptions,
) *pluginv1.HTTPResponse {
	if opts == nil {
		return nil
	}
	ticket := lookupHTTPRequestHeaderCI(req.GetHeaders(), HeaderProxyTicket)
	if strings.TrimSpace(opts.ProxyURL) != "" {
		if ticket != "" || s.hostSupportsProxyTickets(ctx) {
			return pluginsdk.ErrorResponse(
				http.StatusBadRequest,
				"proxy_ticket_required",
				"raw proxy_url is not allowed; issue a proxy ticket and send X-Sub2API-Proxy-Ticket / 不允许直接传入明文 proxy_url，请通过代理票据请求头 X-Sub2API-Proxy-Ticket 传递",
			)
		}
		return nil
	}
	if ticket == "" {
		return nil
	}
	proxy, err := pluginsdk.ResolveProxyTicket(ctx, ticket)
	if err != nil {
		return mapProxyTicketError(err)
	}
	if formatted := FormatAccountProxyURL(proxy); formatted != "" {
		opts.ProxyURL = formatted
	}
	return nil
}

func (s *Service) hostSupportsProxyTickets(ctx context.Context) bool {
	if s.host() == nil || s.host().Client() == nil {
		return false
	}
	_, err := pluginsdk.ResolveProxyTicket(ctx, "_")
	return status.Code(err) != codes.Unimplemented
}

func mapProxyTicketError(err error) *pluginv1.HTTPResponse {
	code := status.Code(err)
	msg := status.Convert(err).Message()
	if code == codes.InvalidArgument || code == codes.NotFound || code == codes.PermissionDenied {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_proxy_ticket", "invalid proxy ticket / 代理票据无效: "+msg)
	}
	return pluginsdk.Unavailable("resolve proxy ticket / 解析代理票据失败: " + msg)
}

func lookupHTTPRequestHeaderCI(headers map[string]*pluginv1.HeaderValues, name string) string {
	for k, hv := range headers {
		if strings.EqualFold(k, name) {
			return firstTrimmedHeaderVal(hv)
		}
	}
	return ""
}

func firstTrimmedHeaderVal(hv *pluginv1.HeaderValues) string {
	for _, v := range hv.GetValues() {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
