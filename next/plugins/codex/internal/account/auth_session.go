package account

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	authFlowCodex  = "codex"
	authFlowDevice = "device"
)

type reauthSkipMode uint8

const (
	reauthSkipNone reauthSkipMode = iota
	reauthSkipKeyOnly
	reauthSkipAll
)

// authSessionData is what finishing an authorization needs to know of its start.
type authSessionData struct {
	DropReauth    bool `json:"drop_reauth,omitempty"`
	DropReauthKey bool `json:"drop_reauth_key,omitempty"`
}

func (d authSessionData) skipMode() reauthSkipMode {
	if d.DropReauth {
		return reauthSkipAll
	}
	if d.DropReauthKey {
		return reauthSkipKeyOnly
	}
	return reauthSkipNone
}

func (s *Service) storeAuthSession(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	flow, sessionID string,
	accountID int64,
	skipMode reauthSkipMode,
	ttl time.Duration,
) *pluginv1.HTTPResponse {
	data, _ := json.Marshal(authSessionData{
		DropReauth:    skipMode == reauthSkipAll,
		DropReauthKey: skipMode == reauthSkipKeyOnly,
	})
	return subhubclient.AuthSessionErrorResponse(s.authSessions.Save(ctx, subhubclient.AuthSession{
		Flow: flow, SessionID: sessionID, UserID: req.GetCaller().GetUserId(), AccountID: accountID, Data: data,
	}, ttl))
}

// verifyAuthSession returns how the session's start resolved the account to authorize again.
func (s *Service) verifyAuthSession(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	flow, sessionID string,
	accountID int64,
) (reauthSkipMode, *pluginv1.HTTPResponse) {
	session, err := s.authSessions.Verify(ctx, flow, sessionID, req.GetCaller().GetUserId(), accountID)
	if err != nil {
		return reauthSkipNone, subhubclient.AuthSessionErrorResponse(err)
	}
	var data authSessionData
	_ = json.Unmarshal(session.Data, &data)
	return data.skipMode(), nil
}

func (s *Service) deleteAuthSession(ctx context.Context, flow, sessionID string) {
	if err := s.authSessions.Delete(ctx, flow, sessionID); err != nil {
		s.log().Warn("codex: delete the authorization session", "flow", flow, "error", err.Error())
	}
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
	if failResp := hubFailure(r, err, hubKey, in.ProxyURL); failResp != nil {
		return nil, reauthSkipNone, failResp
	}
	return r, skipMode, nil
}

func isHubAccountNotFound(status int32, body []byte) bool {
	if status != http.StatusNotFound {
		return false
	}
	code, _ := subhubclient.ExtractError(body)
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

// resolveOuterProxyTicket sets the proxy of the request's ticket. A raw proxy address is refused
// where the core can issue tickets: it would put the proxy's password into the browser.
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
				"raw proxy_url is not allowed; issue a proxy ticket and send X-Sub2API-Proxy-Ticket / 不允许直接传入明文 proxy_url，请通过代理票据请求头 X-Sub2API-Proxy-Ticket 传递",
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
