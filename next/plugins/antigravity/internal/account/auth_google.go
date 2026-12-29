package account

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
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

// HubAuthOptions holds common metadata forwarded to antigravity-hub OAuth and import endpoints.
type HubAuthOptions struct {
	subhubclient.AuthTarget
	Name        string `json:"name,omitempty"`
	RedirectURI string `json:"redirect_uri,omitempty"`
}

// beginAuth prepares a call that authorizes an account with extra.
func (s *Service) beginAuth(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	opts HubAuthOptions,
	extra map[string]string,
	session subhubclient.AuthSession,
) (*subhubclient.AuthCall, *pluginv1.HTTPResponse) {
	payload := map[string]any{}
	for field, val := range map[string]string{"name": opts.Name, "redirect_uri": opts.RedirectURI} {
		if !hubcfg.IsValidHeaderValue(strings.TrimSpace(val)) {
			return nil, pluginsdk.BadRequest(field, "pattern", field+" must not contain control characters / "+field+" 不能包含控制字符")
		}
		putTrimmed(payload, field, val)
	}
	for field, val := range extra {
		putTrimmed(payload, field, val)
	}
	return s.auth.Begin(ctx, req, opts.AuthTarget, payload, session)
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

// HandleGoogleStart delegates Google OAuth session creation to antigravity-hub.
func (s *Service) HandleGoogleStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in HubAuthOptions
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	call, bad := s.beginAuth(ctx, req, in, nil, subhubclient.AuthSession{})
	if bad != nil {
		return bad, nil
	}
	r, bad := call.Post(ctx, hubOAuthGoogleStartPath)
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
	if bad := call.SaveSession(ctx, req, authFlowGoogle, sessionID, ttl); bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(GoogleStartResponse{
		SessionID:    sessionID,
		AuthorizeURL: authURL,
		RedirectURI:  strings.TrimSpace(data.Get("redirect_uri").Str),
		ExpiresIn:    int(data.Get("expires_in").Int()),
	}), nil
}

// HandleGoogleExchange exchanges a Google OAuth callback URL via antigravity-hub, which requires its code and state.
func (s *Service) HandleGoogleExchange(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in GoogleExchangeRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	in.SessionID = strings.TrimSpace(in.SessionID)
	session, bad := s.auth.Session(ctx, req, authFlowGoogle, in.SessionID, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	cb, err := subhubclient.ParseOAuthCallback(in.CallbackURL)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_callback", err.Error()), nil
	}
	if bad := cb.Refusal(); bad != nil {
		return bad, nil
	}
	call, bad := s.beginAuth(ctx, req, in.HubAuthOptions, map[string]string{"session_id": in.SessionID, "callback_url": in.CallbackURL}, session)
	if bad != nil {
		return bad, nil
	}
	call.Secrets = append(call.Secrets, cb.Code)
	r, bad := call.Post(ctx, hubOAuthGoogleExchangePath)
	if bad != nil {
		return bad, nil
	}
	resp, bad := s.finalizeAuthAccountPayload(ctx, in.AccountID, hubData(r.GetBody()))
	if bad != nil {
		return bad, nil
	}
	s.auth.End(ctx, session)
	return pluginsdk.DataResponse(resp), nil
}
