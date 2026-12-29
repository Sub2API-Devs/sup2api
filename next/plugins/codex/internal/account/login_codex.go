package account

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// CodexStartRequest is the body of POST /auth/codex/start.
type CodexStartRequest struct {
	HubAuthOptions
}

// CodexStartResponse answers POST /auth/codex/start.
type CodexStartResponse struct {
	SessionID    string `json:"session_id"`
	AuthorizeURL string `json:"authorize_url"`
}

// CodexExchangeRequest is the body of POST /auth/codex/exchange.
type CodexExchangeRequest struct {
	HubAuthOptions
	SessionID   string `json:"session_id"`
	CallbackURL string `json:"callback_url"`
}

// CodexExchangeResponse answers POST /auth/codex/exchange.
type CodexExchangeResponse struct {
	Credentials Credentials `json:"credentials"`
}

// CallbackParams holds the parsed OAuth callback parameters pasted by the operator.
type CallbackParams struct {
	Code             string
	State            string
	Error            string
	ErrorDescription string
}

// ParseCallback extracts code/state/error from a pasted callback URL, query string, or fragment.
func ParseCallback(raw string) (CallbackParams, error) {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "\"'<>` \t\r\n")
	s = strings.ReplaceAll(s, "&amp;", "&")
	if s == "" {
		return CallbackParams{}, errors.New("the callback address is empty / 回调网址为空")
	}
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
		return cb, errors.New("the callback address has no code: paste the whole address of the page that failed to open / 回调网址中没有 code：请粘贴打不开的那个页面的完整地址")
	}
	return cb, nil
}

// HandleCodexStart delegates PKCE authorization session creation to codex-hub.
func (s *Service) HandleCodexStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	hubBase, hubKey, bad := s.requireAdminCallerAndHub(req)
	if bad != nil {
		return bad, nil
	}
	var in CodexStartRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	if bad := s.resolveOuterProxyTicket(ctx, req, &in.HubAuthOptions); bad != nil {
		return bad, nil
	}
	r, skipMode, bad := s.postHubAuthStart(ctx, req, hubBase, hubKey, HubOAuthCodexStartPath, in.HubAuthOptions)
	if bad != nil {
		return bad, nil
	}
	data := hubData(r.GetBody())
	sessionID := strings.TrimSpace(data.Get("session_id").Str)
	authURL := strings.TrimSpace(data.Get("authorize_url").Str)
	if sessionID == "" || authURL == "" {
		return upstreamError("upstream_error", "Codex Hub returned incomplete OAuth start response / Codex Hub 返回的授权启动信息不完整"), nil
	}
	if bad := s.storeAuthSession(ctx, req, authFlowCodex, sessionID, in.AccountID, skipMode, subhubclient.OAuthSessionTTL); bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(CodexStartResponse{
		SessionID:    sessionID,
		AuthorizeURL: authURL,
	}), nil
}

// HandleCodexExchange delegates OAuth callback code exchange to codex-hub and returns bound cxh_ak_... credentials.
func (s *Service) HandleCodexExchange(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	hubBase, hubKey, bad := s.requireAdminCallerAndHub(req)
	if bad != nil {
		return bad, nil
	}
	var in CodexExchangeRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	sessionID := strings.TrimSpace(in.SessionID)
	if sessionID == "" {
		return errNoSession(), nil
	}
	cb, err := ParseCallback(in.CallbackURL)
	if err != nil {
		return flowError("invalid_callback", err.Error()), nil
	}
	if cb.Error != "" {
		return callbackErrorResponse(cb), nil
	}
	skipMode, bad := s.verifyAuthSession(ctx, req, authFlowCodex, sessionID, in.AccountID)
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
	r, err := s.fetchHubJSON(ctx, "POST", hubBase+HubOAuthCodexExchangePath, hubKey, payload)
	if failResp := hubFailure(r, err, hubKey, in.ProxyURL, cb.Code); failResp != nil {
		return failResp, nil
	}
	data := hubData(r.GetBody())
	creds, bad := s.credentialsFromHubPayload(data, "")
	if bad != nil {
		return bad, nil
	}
	s.deleteAuthSession(ctx, authFlowCodex, sessionID)
	return pluginsdk.DataResponse(CodexExchangeResponse{Credentials: creds}), nil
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
