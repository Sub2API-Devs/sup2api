package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	DefaultOAuthAuthorizeURL = "https://accounts.google.com/o/oauth2/v2/auth"
	DefaultOAuthTokenURL     = "https://oauth2.googleapis.com/token"
	DefaultOAuthUserInfoURL  = "https://www.googleapis.com/oauth2/v2/userinfo"
	DefaultOAuthRedirectURI  = "http://localhost:8085/callback"

	GoogleOAuthClientID     = "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"
	GoogleOAuthClientSecret = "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"
	AntigravityIDEType      = "ANTIGRAVITY"

	OAuthFlowGooglePKCE = "google_pkce"
	OAuthSessionTTL     = 10 * time.Minute
)

var GoogleOAuthScopes = strings.Join([]string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/userinfo.email",
	"https://www.googleapis.com/auth/userinfo.profile",
	"https://www.googleapis.com/auth/cclog",
	"https://www.googleapis.com/auth/experimentsandconfigs",
}, " ")

// OAuthStartInput describes POST /api/v1/oauth/google/start.
type OAuthStartInput struct {
	Name          string
	ProxyURL      string
	ClearProxy    bool
	AccountID     int64
	AccountAPIKey string
	RedirectURI   string
}

// OAuthStartResult is the payload returned by POST /api/v1/oauth/google/start.
type OAuthStartResult struct {
	SessionID    string `json:"session_id"`
	AuthorizeURL string `json:"authorize_url"`
	RedirectURI  string `json:"redirect_uri"`
	ExpiresIn    int    `json:"expires_in"`
}

type oauthPKCESession struct {
	State         string `json:"state"`
	Verifier      string `json:"verifier"`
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

// OnboardedAccountData contains verified credentials, profile, verification status, and optional egress JSON ready for store upsert.
type OnboardedAccountData struct {
	Name          string
	AuthType      string
	Email         string
	SubjectID     string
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
	EgressJSON    string
}

// StartGoogleOAuth creates a sealed PKCE authorization session in Valkey and returns the Google OAuth URL.
func (e *Engine) StartGoogleOAuth(ctx context.Context, in OAuthStartInput) (*OAuthStartResult, error) {
	if e.oauthSessions == nil || e.sealer == nil {
		return nil, errors.New("oauth session store is not configured")
	}
	state, err := randomBase64URL(32)
	if err != nil {
		return nil, err
	}
	verifier, err := randomBase64URL(32)
	if err != nil {
		return nil, err
	}
	redirectURI := cmp.Or(strings.TrimSpace(in.RedirectURI), DefaultOAuthRedirectURI)
	sessionID := uuid.NewString()

	sess := oauthPKCESession{
		State:         state,
		Verifier:      verifier,
		RedirectURI:   redirectURI,
		Name:          strings.TrimSpace(in.Name),
		ProxyURL:      strings.TrimSpace(in.ProxyURL),
		ClearProxy:    in.ClearProxy,
		AccountID:     in.AccountID,
		AccountAPIKey: strings.TrimSpace(in.AccountAPIKey),
	}
	rawSess, err := json.Marshal(sess)
	if err != nil {
		return nil, err
	}
	sealed, err := e.sealer.Seal(OAuthFlowGooglePKCE, sessionID, rawSess)
	if err != nil {
		return nil, err
	}
	if err := e.oauthSessions.SaveOAuthSession(ctx, OAuthFlowGooglePKCE, sessionID, sealed, OAuthSessionTTL); err != nil {
		return nil, err
	}
	authBase := cmp.Or(strings.TrimSpace(e.endpoints.OAuthAuthorizeURL), DefaultOAuthAuthorizeURL)
	q := url.Values{
		"client_id":              {GoogleOAuthClientID},
		"redirect_uri":           {redirectURI},
		"response_type":          {"code"},
		"scope":                  {GoogleOAuthScopes},
		"state":                  {state},
		"code_challenge":         {pkceChallengeS256(verifier)},
		"code_challenge_method":  {"S256"},
		"access_type":            {"offline"},
		"prompt":                 {"consent"},
		"include_granted_scopes": {"true"},
	}
	return &OAuthStartResult{
		SessionID:    sessionID,
		AuthorizeURL: authBase + "?" + q.Encode(),
		RedirectURI:  redirectURI,
		ExpiresIn:    int(OAuthSessionTTL.Seconds()),
	}, nil
}

// ExchangeGoogleOAuth completes PKCE code exchange via the account's proxy and discovers profile/project metadata.
func (e *Engine) ExchangeGoogleOAuth(ctx context.Context, in OAuthExchangeInput) (*OnboardedAccountData, error) {
	sess, err := e.consumePKCESession(ctx, strings.TrimSpace(in.SessionID))
	if err != nil {
		return nil, err
	}
	code, cbState, hasQuery, err := parseCallbackCodeAndState(in.CallbackURL)
	if err != nil {
		return nil, err
	}
	if hasQuery && (cbState == "" || cbState != sess.State) {
		return nil, &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Code:       hubcore.CodeInvalidRequest,
			Message:    "OAuth callback state mismatch / OAuth 回调 state 不匹配",
		}
	}

	if in.AccountID > 0 && sess.AccountID > 0 && in.AccountID != sess.AccountID {
		return nil, &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Code:       "account_mismatch",
			Message:    "The authorization was started for another account / 本次授权是为另一个账号发起的",
		}
	}
	targetID := cmp.Or(in.AccountID, sess.AccountID)
	if targetID > 0 && in.VerifyTargetAccount != nil {
		if vErr := in.VerifyTargetAccount(ctx, targetID); vErr != nil {
			return nil, vErr
		}
	}
	targetKey := cmp.Or(strings.TrimSpace(in.AccountAPIKey), sess.AccountAPIKey)
	clearProxy := in.ClearProxy || sess.ClearProxy
	effProxy := e.resolveOnboardingProxy(ctx, targetID, cmp.Or(strings.TrimSpace(in.ProxyURL), sess.ProxyURL), clearProxy)

	egressJSON, egErr := e.CheckProxyBinding(ctx, targetID, effProxy)
	if egErr != nil {
		return nil, egErr
	}

	toks, err := e.exchangeAuthCodeHTTP(ctx, targetID, effProxy, code, sess.Verifier, sess.RedirectURI)
	if err != nil {
		return nil, err
	}
	return e.finalizeOnboardedAccount(ctx, onboardBuildArgs{
		accountID:     targetID,
		accountAPIKey: targetKey,
		name:          cmp.Or(strings.TrimSpace(in.Name), sess.Name),
		authType:      "google_oauth",
		proxyURL:      effProxy,
		clearProxy:    clearProxy,
		egressJSON:    egressJSON,
		tokens:        toks,
	})
}

func (e *Engine) consumePKCESession(ctx context.Context, sessionID string) (*oauthPKCESession, error) {
	if sessionID == "" {
		return nil, &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: hubcore.CodeInvalidRequest, Message: "session_id is required / 缺少 session_id"}
	}
	sealed, err := e.takeOAuthSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	plain, err := e.sealer.Unseal(OAuthFlowGooglePKCE, sessionID, sealed)
	if err != nil {
		return nil, &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: "invalid_oauth_session", Message: "Corrupted OAuth session / OAuth 会话解密失败"}
	}
	var sess oauthPKCESession
	if err := json.Unmarshal(plain, &sess); err != nil {
		return nil, err
	}
	if sess.State == "" || sess.Verifier == "" {
		return nil, &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: "invalid_oauth_session", Message: "Incomplete OAuth session / OAuth 会话内容不完整"}
	}
	return &sess, nil
}

// takeOAuthSession reads a session and deletes it, so that it serves one exchange only. The lock makes the two steps
// one: a single Hub instance serves a database.
func (e *Engine) takeOAuthSession(ctx context.Context, sessionID string) ([]byte, error) {
	e.oauthTakeMu.Lock()
	defer e.oauthTakeMu.Unlock()
	sealed, err := e.oauthSessions.GetOAuthSession(ctx, OAuthFlowGooglePKCE, sessionID)
	if err != nil {
		return nil, &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: "invalid_oauth_session", Message: "OAuth session expired or not found / OAuth 会话不存在或已过期"}
	}
	if err := e.oauthSessions.DeleteOAuthSession(ctx, OAuthFlowGooglePKCE, sessionID); err != nil {
		return nil, &hubcore.HubError{HTTPStatus: http.StatusServiceUnavailable, Type: hubcore.TypeServer, Code: "service_unavailable", Message: "Session store unavailable / 会话存储不可用"}
	}
	return sealed, nil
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

// ImportAccount refreshes an imported refresh_token via the account's proxy and discovers profile/project metadata.
func (e *Engine) ImportAccount(ctx context.Context, in ImportAccountInput) (*OnboardedAccountData, error) {
	rt, at, hintEmail, err := ParseRefreshTokenInput(in.RawInput, in.RefreshToken, in.AccessToken, in.Email)
	if err != nil {
		return nil, err
	}
	effProxy := e.resolveOnboardingProxy(ctx, in.AccountID, strings.TrimSpace(in.ProxyURL), in.ClearProxy)
	egressJSON, egErr := e.CheckProxyBinding(ctx, in.AccountID, effProxy)
	if egErr != nil {
		return nil, egErr
	}

	var toks AccountTokens
	if rt != "" {
		toks, err = e.refreshGoogleToken(ctx, in.AccountID, effProxy, rt)
		if err != nil {
			return nil, e.toHubError(err, effProxy, rt, at)
		}
	} else {
		toks = AccountTokens{AccessToken: at, TokenType: "Bearer", ExpiresAt: time.Now().UTC().Add(time.Hour)}
	}
	return e.finalizeOnboardedAccount(ctx, onboardBuildArgs{
		accountID:     in.AccountID,
		accountAPIKey: strings.TrimSpace(in.AccountAPIKey),
		name:          strings.TrimSpace(in.Name),
		hintEmail:     hintEmail,
		authType:      "google_oauth",
		proxyURL:      effProxy,
		clearProxy:    in.ClearProxy,
		egressJSON:    egressJSON,
		tokens:        toks,
	})
}
