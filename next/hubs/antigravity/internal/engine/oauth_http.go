package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func (e *Engine) exchangeAuthCodeHTTP(ctx context.Context, accountID int64, proxyURL, code, verifier, redirectURI string) (AccountTokens, error) {
	vals := url.Values{
		"client_id":     {GoogleOAuthClientID},
		"client_secret": {GoogleOAuthClientSecret},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {cmp.Or(redirectURI, DefaultOAuthRedirectURI)},
		"grant_type":    {"authorization_code"},
	}
	toks, status, body, err := e.postOAuthTokenForm(ctx, accountID, proxyURL, vals)
	if err != nil {
		return AccountTokens{}, e.toHubError(err, proxyURL, code, verifier)
	}
	if status < 200 || status >= 300 {
		msg := e.Redact(cmp.Or(extractOAuthErrorText(body), fmt.Sprintf("OAuth token exchange failed (HTTP %d) / OAuth 换取令牌失败", status)), proxyURL, code, verifier)
		return AccountTokens{}, &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: "oauth_exchange_failed", Message: msg}
	}
	return toks, nil
}

func (e *Engine) refreshGoogleToken(ctx context.Context, accountID int64, proxyURL, refreshToken string) (AccountTokens, error) {
	vals := url.Values{
		"client_id":     {GoogleOAuthClientID},
		"client_secret": {GoogleOAuthClientSecret},
		"refresh_token": {refreshToken},
		"grant_type":    {"refresh_token"},
	}
	toks, status, body, err := e.postOAuthTokenForm(ctx, accountID, proxyURL, vals)
	if err != nil {
		return AccountTokens{}, &hubcore.RefreshError{
			Kind:      hubcore.RefreshTransient,
			AccountID: accountID,
			Message:   e.Redact(err.Error(), proxyURL, refreshToken),
			Err:       err,
		}
	}
	if status >= 200 && status < 300 {
		if toks.RefreshToken == "" {
			toks.RefreshToken = refreshToken
		}
		return toks, nil
	}
	oauthCode, desc := parseOAuthErrorFields(body)
	cleanMsg := e.Redact(cmp.Or(desc, fmt.Sprintf("Google OAuth refresh HTTP %d (%s)", status, oauthCode)), proxyURL, refreshToken)
	isPerm := oauthCode == "invalid_grant" || oauthCode == "unauthorized_client" || oauthCode == "invalid_client" || status == http.StatusUnauthorized
	if (status == http.StatusBadRequest || status == http.StatusUnauthorized) && isPerm {
		return AccountTokens{}, &hubcore.RefreshError{
			Kind:       hubcore.RefreshAuthRejected,
			AccountID:  accountID,
			StatusCode: status,
			OAuthCode:  oauthCode,
			Message:    cleanMsg + " / Google OAuth 授权已失效或被撤销",
		}
	}
	return AccountTokens{}, &hubcore.RefreshError{Kind: hubcore.RefreshTransient, AccountID: accountID, StatusCode: status, OAuthCode: oauthCode, Message: cleanMsg}
}

func (e *Engine) postOAuthTokenForm(ctx context.Context, accountID int64, proxyURL string, vals url.Values) (AccountTokens, int, []byte, error) {
	settings := e.Settings()
	tokURL := cmp.Or(strings.TrimSpace(e.endpoints.OAuthTokenURL), DefaultOAuthTokenURL)
	resp, err := e.transport.Do(ctx, transport.Request{
		AccountID:    accountID,
		ProxyURL:     proxyURL,
		RequireProxy: settings.RequireProxy,
		Profile:      settings.UTLSProfile,
		PreferHTTP2:  settings.UTLSHTTP2,
		Method:       http.MethodPost,
		URL:          tokURL,
		Headers:      map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json"},
		Body:         []byte(vals.Encode()),
	})
	if err != nil {
		return AccountTokens{}, 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
	if err != nil {
		return AccountTokens{}, resp.StatusCode, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return AccountTokens{}, resp.StatusCode, body, nil
	}
	var payload struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		Scope        string `json:"scope"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || strings.TrimSpace(payload.AccessToken) == "" {
		return AccountTokens{}, http.StatusBadGateway, body, errors.New("oauth token endpoint returned malformed JSON")
	}
	expSec := cmp.Or(payload.ExpiresIn, int64(3600))
	return AccountTokens{
		AccessToken:  strings.TrimSpace(payload.AccessToken),
		RefreshToken: strings.TrimSpace(payload.RefreshToken),
		TokenType:    cmp.Or(strings.TrimSpace(payload.TokenType), "Bearer"),
		Scope:        payload.Scope,
		ExpiresAt:    time.Now().UTC().Add(time.Duration(expSec) * time.Second),
	}, resp.StatusCode, body, nil
}

func parseCallbackCodeAndState(raw string) (code, state string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: hubcore.CodeInvalidRequest, Message: "callback_url or authorization code is required / 请输入回调 URL 或授权码"}
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") || strings.Contains(trimmed, "code=") {
		if u, pErr := url.Parse(trimmed); pErr == nil && u.RawQuery != "" {
			q := u.Query()
			if errParam := strings.TrimSpace(q.Get("error")); errParam != "" {
				return "", "", &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: "oauth_access_denied", Message: "Google OAuth returned error: " + errParam + " / Google 拒绝了本次授权"}
			}
			code = strings.TrimSpace(q.Get("code"))
			state = strings.TrimSpace(q.Get("state"))
		}
	} else {
		code = trimmed
	}
	if code == "" {
		return "", "", &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: hubcore.CodeInvalidRequest, Message: "Missing code parameter in callback_url / 回调地址中缺少 code 参数"}
	}
	return code, state, nil
}

func parseOAuthErrorFields(body []byte) (code, desc string) {
	var m map[string]any
	if json.Unmarshal(body, &m) == nil {
		code, _ = m["error"].(string)
		desc, _ = m["error_description"].(string)
		if desc == "" {
			desc = extractUpstreamMessage(body)
		}
	}
	return strings.TrimSpace(code), strings.TrimSpace(desc)
}

func extractOAuthErrorText(body []byte) string {
	code, desc := parseOAuthErrorFields(body)
	if code != "" && desc != "" {
		return code + ": " + desc
	}
	return cmp.Or(desc, code, extractUpstreamMessage(body))
}

func randomBase64URL(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func pkceChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
