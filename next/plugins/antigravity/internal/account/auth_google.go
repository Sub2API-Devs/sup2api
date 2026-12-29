package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// GoogleStartPath initiates a Google OAuth authorization via antigravity-hub.
	GoogleStartPath = "/auth/google/start"
	// GoogleExchangePath completes a Google OAuth authorization via antigravity-hub.
	GoogleExchangePath = "/auth/google/exchange"

	hubOAuthGoogleStartPath    = "/api/v1/oauth/google/start"
	hubOAuthGoogleExchangePath = "/api/v1/oauth/google/exchange"

	authFlowGoogle = "google_oauth"
)

type reauthSkipMode uint8

const (
	reauthSkipNone reauthSkipMode = iota
	reauthSkipKeyOnly
	reauthSkipAll
)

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

// HubAuthOptions holds common metadata forwarded to antigravity-hub OAuth and import endpoints.
type HubAuthOptions struct {
	AccountID       int64  `json:"account_id,omitempty"`
	RemoteAccountID int64  `json:"remote_account_id,omitempty"`
	AccountAPIKey   string `json:"account_api_key,omitempty"`
	ProxyURL        string `json:"proxy_url,omitempty"`
	ClearProxy      bool   `json:"clear_proxy,omitempty"`
	Name            string `json:"name,omitempty"`
	RedirectURI     string `json:"redirect_uri,omitempty"`
}

// GoogleStartResponse answers POST /auth/google/start.
type GoogleStartResponse struct {
	SessionID    string `json:"session_id"`
	AuthorizeURL string `json:"authorize_url"`
	RedirectURI  string `json:"redirect_uri,omitempty"`
	ExpiresIn    int    `json:"expires_in,omitempty"`
}

// GoogleExchangeRequest is the body of POST /auth/google/exchange.
type GoogleExchangeRequest struct {
	HubAuthOptions
	SessionID   string `json:"session_id"`
	CallbackURL string `json:"callback_url"`
}

// CallbackParams holds extracted OAuth callback parameters or a bare authorization code.
type CallbackParams struct {
	Code             string
	State            string
	Error            string
	ErrorDescription string
}

// ParseGoogleCallback extracts code/state/error from a full callback URL,
// query string, fragment, or bare authorization code.
func ParseGoogleCallback(raw string) (CallbackParams, error) {
	s := strings.Trim(strings.TrimSpace(raw), "\"'<>` \t\r\n")
	s = strings.ReplaceAll(s, "&amp;", "&")
	if s == "" {
		return CallbackParams{}, errors.New("the callback URL or code is empty / 回调网址或授权码为空")
	}
	if !looksLikeURLOrQuery(s) {
		if strings.ContainsAny(s, " \t\r\n") {
			return CallbackParams{}, errors.New("the authorization code must not contain spaces / 授权码不能包含空格")
		}
		return CallbackParams{Code: s}, nil
	}
	return parseURLCallbackParams(s)
}

func looksLikeURLOrQuery(s string) bool {
	return strings.Contains(s, "://") ||
		strings.HasPrefix(s, "/") ||
		strings.Contains(s, "?") ||
		strings.Contains(s, "code=") ||
		strings.Contains(s, "error=") ||
		strings.Contains(s, "state=")
}

func parseURLCallbackParams(s string) (CallbackParams, error) {
	var query, fragment string
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s, fragment = s[:i], s[i+1:]
	}
	switch i := strings.IndexByte(s, '?'); {
	case i >= 0:
		query = s[i+1:]
	case strings.Contains(s, "://") || (!strings.Contains(s, "=") && strings.Contains(s, "/")):
		query = ""
	default:
		query = s
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return CallbackParams{}, fmt.Errorf("cannot read the callback address / 无法解析回调网址: %w", err)
	}
	if values.Get("code") == "" && values.Get("error") == "" && fragment != "" {
		if fv, ferr := url.ParseQuery(fragment); ferr == nil {
			values = fv
		}
	}
	cb := CallbackParams{
		Code:             strings.TrimSpace(values.Get("code")),
		State:            strings.TrimSpace(values.Get("state")),
		Error:            strings.TrimSpace(values.Get("error")),
		ErrorDescription: strings.TrimSpace(values.Get("error_description")),
	}
	if cb.Code == "" && cb.Error == "" {
		return cb, errors.New("the callback address has no code: paste the full callback URL or authorization code / 回调网址中没有 code：请粘贴完整的回调地址或授权码")
	}
	return cb, nil
}

// HandleGoogleStart delegates Google OAuth session creation to antigravity-hub.
func (s *Service) HandleGoogleStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	hubBase, hubKey, bad := s.requireAdminCallerAndHub(req)
	if bad != nil {
		return bad, nil
	}
	var in HubAuthOptions
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	if bad := s.resolveOuterProxyTicket(ctx, req, &in); bad != nil {
		return bad, nil
	}
	r, skipMode, bad := s.postHubAuthWithReauthFallback(ctx, req, hubBase, hubKey, hubOAuthGoogleStartPath, in, nil)
	if bad != nil {
		return bad, nil
	}
	data := hubData(r.GetBody())
	sessionID := strings.TrimSpace(data.Get("session_id").Str)
	authURL := strings.TrimSpace(data.Get("authorize_url").Str)
	if sessionID == "" || authURL == "" {
		return upstreamError("upstream_error", "Antigravity Hub returned incomplete OAuth start response / Antigravity Hub 返回的授权启动信息不完整"), nil
	}
	ttl := subhubclient.OAuthSessionTTL
	if exp := int(data.Get("expires_in").Int()); exp >= 30 && time.Duration(exp)*time.Second < ttl {
		ttl = time.Duration(exp)*time.Second + 2*time.Minute
	}
	if bad := s.storeAuthSession(ctx, req, sessionID, in.AccountID, skipMode, ttl); bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(GoogleStartResponse{
		SessionID:    sessionID,
		AuthorizeURL: authURL,
		RedirectURI:  strings.TrimSpace(data.Get("redirect_uri").Str),
		ExpiresIn:    int(data.Get("expires_in").Int()),
	}), nil
}

// HandleGoogleExchange exchanges a Google OAuth callback URL or bare code via antigravity-hub.
func (s *Service) HandleGoogleExchange(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	hubBase, hubKey, bad := s.requireAdminCallerAndHub(req)
	if bad != nil {
		return bad, nil
	}
	var in GoogleExchangeRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	sessionID := strings.TrimSpace(in.SessionID)
	if sessionID == "" {
		return pluginsdk.BadRequest("session_id", "required", "session_id is required / 缺少 session_id"), nil
	}
	cb, err := ParseGoogleCallback(in.CallbackURL)
	if err != nil {
		return flowError("invalid_callback", err.Error()), nil
	}
	if cb.Error != "" {
		return callbackErrorResponse(cb), nil
	}
	skipMode, bad := s.verifyAuthSession(ctx, req, sessionID, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	if bad := s.resolveOuterProxyTicket(ctx, req, &in.HubAuthOptions); bad != nil {
		return bad, nil
	}
	payload, _, bad := s.prepareHubAuthPayload(ctx, req, in.HubAuthOptions, map[string]any{
		"session_id":   sessionID,
		"callback_url": strings.TrimSpace(in.CallbackURL),
	}, skipMode)
	if bad != nil {
		return bad, nil
	}
	r, rErr := s.fetchHubJSON(ctx, http.MethodPost, hubBase+hubOAuthGoogleExchangePath, hubKey, payload)
	if failResp := hubFailure(r, rErr, hubKey, in.ProxyURL, cb.Code); failResp != nil {
		return failResp, nil
	}
	resp, bad := s.finalizeAuthAccountPayload(ctx, in.AccountID, hubData(r.GetBody()), "")
	if bad != nil {
		return bad, nil
	}
	if dErr := s.authSessions.Delete(ctx, authFlowGoogle, sessionID); dErr != nil {
		s.log().Warn("antigravity: delete auth session", "error", dErr.Error())
	}
	return pluginsdk.DataResponse(resp), nil
}

func (s *Service) storeAuthSession(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	sessionID string,
	accountID int64,
	skipMode reauthSkipMode,
	ttl time.Duration,
) *pluginv1.HTTPResponse {
	data, _ := json.Marshal(authSessionData{
		DropReauth:    skipMode == reauthSkipAll,
		DropReauthKey: skipMode == reauthSkipKeyOnly,
	})
	return subhubclient.AuthSessionErrorResponse(s.authSessions.Save(ctx, subhubclient.AuthSession{
		Flow:      authFlowGoogle,
		SessionID: sessionID,
		UserID:    req.GetCaller().GetUserId(),
		AccountID: accountID,
		Data:      data,
	}, ttl))
}

func (s *Service) verifyAuthSession(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	sessionID string,
	accountID int64,
) (reauthSkipMode, *pluginv1.HTTPResponse) {
	sess, err := s.authSessions.Verify(ctx, authFlowGoogle, sessionID, req.GetCaller().GetUserId(), accountID)
	if err != nil {
		return reauthSkipNone, subhubclient.AuthSessionErrorResponse(err)
	}
	var data authSessionData
	_ = json.Unmarshal(sess.Data, &data)
	return data.skipMode(), nil
}

func callbackErrorResponse(cb CallbackParams) *pluginv1.HTTPResponse {
	msg := cb.Error
	if cb.ErrorDescription != "" {
		msg += ": " + cb.ErrorDescription
	}
	msg = subhubclient.RedactSecrets(msg, cb.Code)
	if cb.Error == "access_denied" {
		return flowError("access_denied", "authorization was denied / 授权被拒绝 ("+msg+")")
	}
	return flowError("authorization_failed", "authorization failed / 授权失败 ("+msg+")")
}
