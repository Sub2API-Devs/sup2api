package account

import (
	"context"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	authFlowCodex  = "codex"
	authFlowDevice = "device"
)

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

// HandleCodexStart delegates PKCE authorization session creation to codex-hub.
func (s *Service) HandleCodexStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in HubAuthOptions
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	call, bad := s.beginAuth(ctx, req, in, map[string]any{}, subhubclient.AuthSession{})
	if bad != nil {
		return bad, nil
	}
	r, bad := call.Post(ctx, HubOAuthCodexStartPath)
	if bad != nil {
		return bad, nil
	}
	data := hubData(r.GetBody())
	sessionID := strings.TrimSpace(data.Get("session_id").Str)
	authURL := strings.TrimSpace(data.Get("authorize_url").Str)
	if sessionID == "" || authURL == "" {
		return upstreamError("upstream_error", "Codex Hub returned incomplete OAuth start response / Codex Hub 返回的授权启动信息不完整"), nil
	}
	if bad := call.SaveSession(ctx, req, authFlowCodex, sessionID, subhubclient.OAuthSessionTTL); bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(CodexStartResponse{SessionID: sessionID, AuthorizeURL: authURL}), nil
}

// HandleCodexExchange delegates OAuth callback code exchange to codex-hub and returns bound cxh_ak_... credentials.
func (s *Service) HandleCodexExchange(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in CodexExchangeRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	sessionID, callbackURL := strings.TrimSpace(in.SessionID), strings.TrimSpace(in.CallbackURL)
	cb, err := subhubclient.ParseOAuthCallback(callbackURL, false)
	if err != nil && sessionID != "" {
		return flowError("invalid_callback", err.Error()), nil
	}
	if bad := cb.Refusal(); bad != nil {
		return bad, nil
	}
	session, bad := s.auth.Session(ctx, req, authFlowCodex, sessionID, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	call, bad := s.beginAuth(ctx, req, in.HubAuthOptions, map[string]any{"session_id": sessionID, "callback_url": callbackURL}, session)
	if bad != nil {
		return bad, nil
	}
	call.Secrets = append(call.Secrets, cb.Code)
	r, bad := call.Post(ctx, HubOAuthCodexExchangePath)
	if bad != nil {
		return bad, nil
	}
	creds, bad := s.credentialsFromHubPayload(hubData(r.GetBody()))
	if bad != nil {
		return bad, nil
	}
	s.auth.End(ctx, session)
	return pluginsdk.DataResponse(CodexExchangeResponse{Credentials: creds}), nil
}
