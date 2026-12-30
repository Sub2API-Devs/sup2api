package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	oauthFlowAgyLogin = "agy_login"
	oauthSessionTTL   = acp.LoginSessionTTL
)

// OAuthStartInput describes POST /api/v1/oauth/google/start.
type OAuthStartInput struct {
	Name          string
	ProxyURL      string
	ClearProxy    bool
	AccountID     int64
	AccountAPIKey string
}

// OAuthStartResult is the payload returned by POST /api/v1/oauth/google/start. The redirect URI is the one agy uses.
type OAuthStartResult struct {
	SessionID    string `json:"session_id"`
	AuthorizeURL string `json:"authorize_url"`
	RedirectURI  string `json:"redirect_uri"`
	ExpiresIn    int    `json:"expires_in"`
}

// oauthSession is what the exchange has to know about its start. The login itself waits in the ACP pool. ProxyURL is
// the proxy that login runs through.
type oauthSession struct {
	State         string `json:"state"`
	RedirectURI   string `json:"redirect_uri"`
	Name          string `json:"name,omitempty"`
	ProxyURL      string `json:"proxy_url,omitempty"`
	ClearProxy    bool   `json:"clear_proxy,omitempty"`
	AccountID     int64  `json:"account_id,omitempty"`
	AccountAPIKey string `json:"account_api_key,omitempty"`
}

// OAuthExchangeInput describes POST /api/v1/oauth/google/exchange.
type OAuthExchangeInput struct {
	SessionID           string
	CallbackURL         string
	Name                string
	ProxyURL            string
	ClearProxy          bool
	AccountID           int64
	AccountAPIKey       string
	VerifyTargetAccount func(ctx context.Context, accountID int64) error
}

// ImportAccountInput describes POST /api/v1/accounts/import.
type ImportAccountInput struct {
	RawInput      string
	RefreshToken  string
	AccessToken   string
	Email         string
	Name          string
	ProxyURL      string
	ClearProxy    bool
	AccountID     int64
	AccountAPIKey string
}

// OnboardedAccountData contains verified credentials, profile and verification status ready for store upsert.
type OnboardedAccountData struct {
	Name          string
	AuthType      string
	Email         string
	EmailVerified bool // Google named the address; else it is what the request claims and identifies nobody
	PlanType      string
	PlanLabel     string
	ProjectID     string
	Tokens        AccountTokens
	ProxyURL      string
	ClearProxy    bool
	AccountID     int64
	AccountAPIKey string
	VerifyURL     string
	Status        string
	StatusReason  string
}

// StartGoogleOAuth starts the login of the official agy CLI and returns the Google URL it asks for. The process waits for
// the exchange.
func (e *Engine) StartGoogleOAuth(ctx context.Context, in OAuthStartInput) (*OAuthStartResult, error) {
	if e.oauthFlows == nil {
		return nil, errors.New("oauth session store is not configured")
	}
	proxyURL, err := e.admitOnboarding(ctx, in.AccountID, in.ProxyURL, in.ClearProxy)
	if err != nil {
		return nil, err
	}
	sessionID := uuid.NewString()
	prompt, err := e.acpPool.StartLoginSession(ctx, acp.LoginInput{
		SessionID: sessionID,
		AccountID: in.AccountID,
		AgyBin:    e.Settings().AgyBin,
		ProxyURL:  proxyURL,
	})
	if err != nil {
		return nil, e.onboardingError(ctx, err, proxyURL)
	}
	err = e.oauthFlows.Save(ctx, oauthFlowAgyLogin, sessionID, oauthSession{
		State:         prompt.State,
		RedirectURI:   prompt.RedirectURI,
		Name:          strings.TrimSpace(in.Name),
		ProxyURL:      proxyURL,
		ClearProxy:    in.ClearProxy,
		AccountID:     in.AccountID,
		AccountAPIKey: strings.TrimSpace(in.AccountAPIKey),
	}, oauthSessionTTL)
	if err != nil {
		e.acpPool.AbortLoginSession(sessionID)
		return nil, err
	}
	return &OAuthStartResult{
		SessionID:    sessionID,
		AuthorizeURL: prompt.AuthorizeURL,
		RedirectURI:  prompt.RedirectURI,
		ExpiresIn:    int(oauthSessionTTL.Seconds()),
	}, nil
}

// ExchangeGoogleOAuth hands the authorization code to the waiting agy, which trades it for tokens through the proxy the
// login was started with, and reads back what it found out about the account.
func (e *Engine) ExchangeGoogleOAuth(ctx context.Context, in OAuthExchangeInput) (*OnboardedAccountData, error) {
	// What was pasted is read first: a mistake there should not use up the session.
	code, state, err := parseCallbackCodeAndState(in.CallbackURL)
	if err != nil {
		return nil, err
	}
	sessionID := strings.TrimSpace(in.SessionID)
	sess, err := e.consumeOAuthSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	defer e.acpPool.AbortLoginSession(sessionID) // whatever stops the exchange below ends the waiting agy too
	targetID, err := e.checkExchange(ctx, in, sess, state)
	if err != nil {
		return nil, err
	}
	found, err := e.acpPool.CompleteLoginSession(ctx, sessionID, code)
	return e.finalizeOnboardedAccount(ctx, onboardBuildArgs{
		accountID:     targetID,
		accountAPIKey: cmp.Or(strings.TrimSpace(in.AccountAPIKey), sess.AccountAPIKey),
		name:          cmp.Or(strings.TrimSpace(in.Name), sess.Name),
		proxyURL:      sess.ProxyURL,
		clearProxy:    sess.ClearProxy,
	}, found, err)
}

// checkExchange decides whether the exchange belongs to the login that was started, and returns the account it is for.
func (e *Engine) checkExchange(ctx context.Context, in OAuthExchangeInput, sess *oauthSession, state string) (int64, error) {
	if state != sess.State {
		return 0, invalidRequest("OAuth callback state mismatch / OAuth 回调 state 不匹配")
	}
	if in.AccountID > 0 && sess.AccountID > 0 && in.AccountID != sess.AccountID {
		return 0, &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Code:       "account_mismatch",
			Message:    "The authorization was started for another account / 本次授权是为另一个账号发起的",
		}
	}
	targetID := cmp.Or(in.AccountID, sess.AccountID)
	if targetID > 0 && in.VerifyTargetAccount != nil {
		if err := in.VerifyTargetAccount(ctx, targetID); err != nil {
			return 0, err
		}
	}
	if proxyURL := strings.TrimSpace(in.ProxyURL); (proxyURL != "" && proxyURL != sess.ProxyURL) || in.ClearProxy != sess.ClearProxy {
		return 0, invalidRequest("OAuth proxy cannot be changed after start; start a new OAuth session / OAuth 会话启动后不能中途更换代理，请重新发起授权")
	}
	// The policies may have changed since the start.
	if err := checkRequiredProxy(sess.ProxyURL, e.Settings()); err != nil {
		return 0, err
	}
	return targetID, e.checkOnboardingProxy(ctx, targetID, sess.ProxyURL)
}

func (e *Engine) consumeOAuthSession(ctx context.Context, sessionID string) (*oauthSession, error) {
	if sessionID == "" {
		return nil, invalidRequest("session_id is required / 缺少 session_id")
	}
	if e.oauthFlows == nil {
		return nil, errors.New("oauth session store is not configured")
	}
	var sess oauthSession
	err := e.oauthFlows.Take(ctx, oauthFlowAgyLogin, sessionID, &sess)
	if errors.Is(err, valkey.ErrNotFound) {
		return nil, oauthSessionGone()
	}
	if err != nil {
		return nil, &hubcore.HubError{HTTPStatus: http.StatusServiceUnavailable, Type: hubcore.TypeServer, Code: hubcore.CodeServiceUnavailable, Message: "Session store unavailable / 会话存储不可用"}
	}
	return &sess, nil
}

func oauthSessionGone() *hubcore.HubError {
	return &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: "invalid_oauth_session", Message: "OAuth session expired or not found / OAuth 会话不存在或已过期"}
}

// ParseRefreshTokenInput extracts refresh_token, optional access_token, and optional email from text or JSON.
func ParseRefreshTokenInput(rawInput, explicitRT, explicitAT, explicitEmail string) (rt, at, email string, err error) {
	rt = strings.TrimSpace(explicitRT)
	at = strings.TrimSpace(explicitAT)
	email = strings.ToLower(strings.TrimSpace(explicitEmail))
	trimmed := strings.TrimSpace(rawInput)
	if trimmed != "" {
		pRT, pAT, pEmail := parseFlexibleCredentialBlob(trimmed)
		rt = cmp.Or(rt, pRT)
		at = cmp.Or(at, pAT)
		email = cmp.Or(email, pEmail)
	}
	if rt == "" && at == "" {
		return "", "", "", &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Code:       hubcore.CodeInvalidRequest,
			Message:    "No Google refresh_token (1//...) or access_token found in input / 未在输入中找到有效的 Google refresh_token",
		}
	}
	return rt, at, email, nil
}

func parseFlexibleCredentialBlob(trimmed string) (rt, at, email string) {
	if strings.HasPrefix(trimmed, "{") {
		var m map[string]any
		if json.Unmarshal([]byte(trimmed), &m) == nil {
			return extractCredFieldsFromMap(m)
		}
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []map[string]any
		if json.Unmarshal([]byte(trimmed), &arr) == nil && len(arr) > 0 {
			return extractCredFieldsFromMap(arr[0])
		}
	}
	if hit := googleRefreshTokenRE.FindString(trimmed); hit != "" {
		return hit, "", ""
	}
	if !strings.ContainsAny(trimmed, " \t\r\n") && len(trimmed) >= 16 {
		return trimmed, "", ""
	}
	return "", "", ""
}

func extractCredFieldsFromMap(m map[string]any) (rt, at, email string) {
	if m == nil {
		return "", "", ""
	}
	rt = firstString(m, "refresh_token", "refreshToken")
	at = firstString(m, "access_token", "accessToken")
	email = strings.ToLower(firstString(m, "email", "id_token_email"))
	if sub, ok := m["token"].(map[string]any); ok {
		rt = cmp.Or(rt, firstString(sub, "refresh_token", "refreshToken"))
		at = cmp.Or(at, firstString(sub, "access_token", "accessToken"))
	}
	return rt, at, email
}

// ImportAccount lets agy sign in with an imported token through the account's proxy and reads back what it found out.
func (e *Engine) ImportAccount(ctx context.Context, in ImportAccountInput) (*OnboardedAccountData, error) {
	rt, at, hintEmail, err := ParseRefreshTokenInput(in.RawInput, in.RefreshToken, in.AccessToken, in.Email)
	if err != nil {
		return nil, err
	}
	accountID, proxyURL := in.AccountID, in.ProxyURL
	hinted, err := e.hintedProxyAccount(ctx, in, hintEmail)
	if err != nil {
		return nil, err
	}
	if hinted != nil {
		accountID, proxyURL = hinted.ID, hinted.ProxyURL
	}
	proxyURL, err = e.admitOnboarding(ctx, accountID, proxyURL, in.ClearProxy)
	if err != nil {
		return nil, err
	}
	settings := e.Settings()
	found, err := e.acpPool.DiscoverAccount(ctx, acp.DiscoverInput{
		AccountID:    accountID,
		AgyBin:       settings.AgyBin,
		ProxyURL:     proxyURL,
		RequireProxy: settings.RequireProxy,
		RefreshToken: rt,
		AccessToken:  at,
	})
	return e.finalizeOnboardedAccount(ctx, onboardBuildArgs{
		accountID:     in.AccountID,
		accountAPIKey: strings.TrimSpace(in.AccountAPIKey),
		name:          strings.TrimSpace(in.Name),
		proxyURL:      proxyURL,
		clearProxy:    in.ClearProxy,
		hintEmail:     hintEmail,
		hinted:        hinted,
	}, found, err)
}
