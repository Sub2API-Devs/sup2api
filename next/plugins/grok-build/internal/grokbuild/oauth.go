package grokbuild

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	kvOAuthSession  = "grok_oauth_session"
	kvDeviceSession = "grok_device_session"

	oauthSessionTTL  = 30 * time.Minute
	deviceSessionTTL = 15 * time.Minute
	ssoDefaultUA     = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	superGrokLimitCents      = 15000.0
	superGrokHeavyLimitCents = 150000.0
)

type oauthSession struct {
	State        string `json:"state"`
	CodeVerifier string `json:"code_verifier"`
	RedirectURI  string `json:"redirect_uri"`
	Team         bool   `json:"team,omitempty"`
}

type deviceSession struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	Interval   int    `json:"interval"`
	ExpiresAt  int64  `json:"expires_at,omitempty"`
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func decodeBody(req *pluginv1.HTTPRequest, dst any) error {
	b := req.GetBody()
	if len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, dst)
}

type identityOverride struct {
	ClientVersion    string `json:"client_version"`
	ClientIdentifier string `json:"client_identifier"`
	UserAgent        string `json:"user_agent"`
}

func (o *identityOverride) validate() *pluginv1.HTTPResponse {
	o.ClientVersion = strings.TrimSpace(o.ClientVersion)
	o.ClientIdentifier = strings.TrimSpace(o.ClientIdentifier)
	o.UserAgent = strings.TrimSpace(o.UserAgent)
	for _, pair := range [][2]string{
		{"client_version", o.ClientVersion},
		{"client_identifier", o.ClientIdentifier},
		{"user_agent", o.UserAgent},
	} {
		if pair[1] != "" && !paramoverride.ValidHeaderValue(pair[1]) {
			return pluginsdk.BadRequest(pair[0], "pattern", pair[0]+" must not contain control characters / 不能包含控制字符")
		}
	}
	return nil
}

func (o identityOverride) applyToCreds(creds map[string]any) {
	if o.ClientVersion != "" {
		creds["client_version"] = o.ClientVersion
	}
	if o.ClientIdentifier != "" {
		creds["client_identifier"] = o.ClientIdentifier
	}
	if o.UserAgent != "" {
		creds["user_agent"] = o.UserAgent
	}
}

func (p *Plugin) fetchForm(ctx context.Context, ticket, rawURL string, form url.Values, extraHeaders map[string]string, ov ...identityOverride) (*pluginv1.ExecutionHTTPResponse, error) {
	var c credentials
	if len(ov) > 0 {
		c.ClientVersion = ov[0].ClientVersion
		c.ClientIdentifier = ov[0].ClientIdentifier
		c.UserAgent = ov[0].UserAgent
	}
	ver, ident, ua := p.resolveIdentity(c)
	h := map[string]string{
		"Content-Type":             "application/x-www-form-urlencoded",
		"Accept":                   "application/json",
		"User-Agent":               ua,
		"x-grok-client-version":    ver,
		"x-grok-client-identifier": ident,
	}
	for k, v := range extraHeaders {
		h[k] = v
	}
	return pluginsdk.Fetch(ctx, &pluginv1.ExecutionHTTPRequest{
		Method:      http.MethodPost,
		Url:         rawURL,
		Headers:     h,
		Body:        []byte(form.Encode()),
		ProxyTicket: ticket,
	})
}

func (p *Plugin) buildCredentialsFromTokenBody(body []byte) (map[string]any, error) {
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, err
	}
	tok.AccessToken = strings.TrimSpace(tok.AccessToken)
	tok.RefreshToken = strings.TrimSpace(tok.RefreshToken)
	tok.IDToken = strings.TrimSpace(tok.IDToken)
	if tok.AccessToken == "" {
		return nil, status.Error(codes.Internal, "token response missing access_token")
	}
	creds := map[string]any{
		"access_token": tok.AccessToken,
	}
	if tok.RefreshToken != "" {
		creds["refresh_token"] = tok.RefreshToken
	}
	if tok.IDToken != "" {
		creds["id_token"] = tok.IDToken
	}
	if tok.ExpiresIn > 0 {
		creds["expires_at"] = p.now().Unix() + tok.ExpiresIn
	}
	claims := mergeJWTIdentity(tok.IDToken, tok.AccessToken)
	if claims.email != "" {
		creds["email"] = claims.email
	}
	if claims.sub != "" {
		creds["user_id"] = claims.sub
	}
	if claims.principalType != "" {
		creds["principal_type"] = claims.principalType
	}
	if claims.principalID != "" {
		creds["principal_id"] = claims.principalID
	}
	if claims.teamID != "" {
		creds["team_id"] = claims.teamID
	}
	return creds, nil
}

// POST /auth/oauth/start
func (p *Plugin) handleOAuthStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if p.host == nil {
		return pluginsdk.Unavailable("plugin host not ready / 插件尚未就绪"), nil
	}
	var in struct {
		RedirectURI string `json:"redirect_uri"`
		Team        bool   `json:"team"`
	}
	if err := decodeBody(req, &in); err != nil {
		return pluginsdk.BadRequest("body", "invalid_json", "invalid JSON body / 无效的 JSON 请求体"), nil
	}
	redirectURI := strings.TrimSpace(in.RedirectURI)
	if redirectURI == "" {
		redirectURI = OfficialRedirectURI
	}
	sessionID, err := randomToken(24)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusInternalServerError, "random_failed", err.Error()), nil
	}
	state, err := randomToken(24)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusInternalServerError, "random_failed", err.Error()), nil
	}
	verifier, err := randomToken(32)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusInternalServerError, "random_failed", err.Error()), nil
	}
	nonce, err := randomToken(24)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusInternalServerError, "random_failed", err.Error()), nil
	}
	sessBytes, _ := json.Marshal(oauthSession{
		State:        state,
		CodeVerifier: verifier,
		RedirectURI:  redirectURI,
		Team:         in.Team,
	})
	if err := p.host.KV().Set(ctx, kvOAuthSession, sessionID, sessBytes, oauthSessionTTL); err != nil {
		return pluginsdk.Unavailable("save oauth session / 保存授权会话失败: " + err.Error()), nil
	}

	scope := OfficialOAuthScope
	if in.Team {
		scope = OfficialTeamOAuthScope
	}
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", OfficialClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", scope)
	q.Set("code_challenge", pkceChallenge(verifier))
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("referrer", OfficialOAuthReferrer)
	if in.Team {
		q.Set("principal_type", "Team")
	}

	authURL := p.ep.Auth + "/oauth2/authorize?" + q.Encode()
	return pluginsdk.DataResponse(map[string]any{
		"session_id":    sessionID,
		"authorize_url": authURL,
		"redirect_uri":  redirectURI,
		"expires_in":    int(oauthSessionTTL.Seconds()),
	}), nil
}

// POST /auth/oauth/exchange
func (p *Plugin) handleOAuthExchange(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if p.host == nil {
		return pluginsdk.Unavailable("plugin host not ready / 插件尚未就绪"), nil
	}
	ticket, refused := pluginsdk.RouteProxyTicket(req)
	if refused != nil {
		return refused, nil
	}
	var in struct {
		SessionID   string `json:"session_id"`
		CallbackURL string `json:"callback_url"`
		Code        string `json:"code"`
		State       string `json:"state"`
		identityOverride
	}
	if err := decodeBody(req, &in); err != nil {
		return pluginsdk.BadRequest("body", "invalid_json", "invalid JSON body / 无效的 JSON 请求体"), nil
	}
	if bad := in.identityOverride.validate(); bad != nil {
		return bad, nil
	}
	sid := strings.TrimSpace(in.SessionID)
	if sid == "" {
		return pluginsdk.BadRequest("session_id", "required", "session_id is required / 缺少 session_id"), nil
	}
	rawSess, found, err := p.host.KV().Get(ctx, kvOAuthSession, sid)
	if err != nil {
		return pluginsdk.Unavailable("read oauth session / 读取授权会话失败: " + err.Error()), nil
	}
	if !found {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "session_expired", "authorization session expired; start again / 授权会话已过期，请重新发起"), nil
	}
	var sess oauthSession
	if err := json.Unmarshal(rawSess, &sess); err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "session_invalid", "invalid authorization session / 授权会话无效"), nil
	}

	code := strings.TrimSpace(in.Code)
	gotState := strings.TrimSpace(in.State)
	if cb := strings.TrimSpace(in.CallbackURL); cb != "" {
		u, err := url.Parse(cb)
		if err != nil {
			return pluginsdk.BadRequest("callback_url", "invalid", "invalid callback_url / 回调 URL 无效"), nil
		}
		if c := strings.TrimSpace(u.Query().Get("code")); c != "" {
			code = c
		}
		if s := strings.TrimSpace(u.Query().Get("state")); s != "" {
			gotState = s
		}
	}
	if code == "" {
		return pluginsdk.BadRequest("code", "required", "authorization code is required / 缺少授权码 code"), nil
	}
	if gotState != "" && gotState != sess.State {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "state_mismatch", "OAuth state mismatch / OAuth state 不匹配"), nil
	}

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("client_id", OfficialClientID)
	form.Set("code", code)
	form.Set("redirect_uri", sess.RedirectURI)
	form.Set("code_verifier", sess.CodeVerifier)

	out, err := p.fetchForm(ctx, ticket, p.ep.Auth+"/oauth2/token", form, nil, in.identityOverride)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "upstream_unavailable", err.Error()), nil
	}
	if out.GetTransportError() != "" {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "upstream_unavailable", out.GetTransportError()), nil
	}
	if out.GetStatus() < 200 || out.GetStatus() >= 300 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "token_exchange_failed", "xAI token exchange failed (HTTP "+strconv.Itoa(int(out.GetStatus()))+")"), nil
	}
	creds, err := p.buildCredentialsFromTokenBody(out.GetBody())
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "invalid_token_response", err.Error()), nil
	}
	in.identityOverride.applyToCreds(creds)
	_ = p.host.KV().Delete(ctx, kvOAuthSession, sid)
	return pluginsdk.DataResponse(map[string]any{"credentials": creds}), nil
}

// POST /auth/device/start
func (p *Plugin) handleDeviceStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if p.host == nil {
		return pluginsdk.Unavailable("plugin host not ready / 插件尚未就绪"), nil
	}
	ticket, refused := pluginsdk.RouteProxyTicket(req)
	if refused != nil {
		return refused, nil
	}
	var in struct {
		Team bool `json:"team"`
		identityOverride
	}
	if err := decodeBody(req, &in); err != nil {
		return pluginsdk.BadRequest("body", "invalid_json", "invalid JSON body / 无效的 JSON 请求体"), nil
	}
	if bad := in.identityOverride.validate(); bad != nil {
		return bad, nil
	}
	scope := OfficialOAuthScope
	if in.Team {
		scope = OfficialTeamOAuthScope
	}
	form := url.Values{}
	form.Set("client_id", OfficialClientID)
	form.Set("scope", scope)
	form.Set("referrer", OfficialOAuthReferrer)

	out, err := p.fetchForm(ctx, ticket, p.ep.Auth+"/oauth2/device/code", form, map[string]string{
		"x-grok-client-surface": "ui",
	}, in.identityOverride)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "upstream_unavailable", err.Error()), nil
	}
	if out.GetTransportError() != "" {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "upstream_unavailable", out.GetTransportError()), nil
	}
	if out.GetStatus() < 200 || out.GetStatus() >= 300 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "device_start_failed", "xAI device code request failed (HTTP "+strconv.Itoa(int(out.GetStatus()))+")"), nil
	}

	var dc struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		Interval                int    `json:"interval"`
		ExpiresIn               int    `json:"expires_in"`
	}
	if err := json.Unmarshal(out.GetBody(), &dc); err != nil || dc.DeviceCode == "" || dc.UserCode == "" {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "invalid_device_response", "incomplete device code response from xAI / xAI 设备码响应不完整"), nil
	}
	if dc.Interval <= 0 {
		dc.Interval = 5
	}
	sid, err := randomToken(24)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusInternalServerError, "random_failed", err.Error()), nil
	}
	ttl := deviceSessionTTL
	if dc.ExpiresIn > 0 && time.Duration(dc.ExpiresIn)*time.Second < ttl {
		ttl = time.Duration(dc.ExpiresIn) * time.Second
	}
	sessBytes, _ := json.Marshal(deviceSession{
		DeviceCode: dc.DeviceCode,
		UserCode:   dc.UserCode,
		Interval:   dc.Interval,
		ExpiresAt:  p.now().Add(ttl).Unix(),
	})
	if err := p.host.KV().Set(ctx, kvDeviceSession, sid, sessBytes, ttl); err != nil {
		return pluginsdk.Unavailable("save device session / 保存设备码会话失败: " + err.Error()), nil
	}
	return pluginsdk.DataResponse(map[string]any{
		"session_id":                sid,
		"user_code":                 dc.UserCode,
		"verification_uri":          dc.VerificationURI,
		"verification_uri_complete": dc.VerificationURIComplete,
		"interval":                  dc.Interval,
		"expires_in":                int(ttl.Seconds()),
	}), nil
}

// POST /auth/device/poll
func (p *Plugin) handleDevicePoll(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if p.host == nil {
		return pluginsdk.Unavailable("plugin host not ready / 插件尚未就绪"), nil
	}
	ticket, refused := pluginsdk.RouteProxyTicket(req)
	if refused != nil {
		return refused, nil
	}
	var in struct {
		SessionID string `json:"session_id"`
		identityOverride
	}
	if err := decodeBody(req, &in); err != nil {
		return pluginsdk.BadRequest("body", "invalid_json", "invalid JSON body / 无效的 JSON 请求体"), nil
	}
	if bad := in.identityOverride.validate(); bad != nil {
		return bad, nil
	}
	sid := strings.TrimSpace(in.SessionID)
	if sid == "" {
		return pluginsdk.BadRequest("session_id", "required", "session_id is required / 缺少 session_id"), nil
	}
	lock, acquired, err := p.host.Locks().TryAcquire(ctx, "grok-device-poll:"+sid, 50*time.Second)
	if err != nil {
		return pluginsdk.Unavailable("lock device session / 锁定设备码会话失败: " + err.Error()), nil
	}
	if !acquired {
		return pluginsdk.DataResponse(map[string]any{"status": "pending", "interval": 5}), nil
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = lock.Release(relCtx)
	}()

	rawSess, found, err := p.host.KV().Get(ctx, kvDeviceSession, sid)
	if err != nil {
		return pluginsdk.Unavailable("read device session / 读取设备码会话失败: " + err.Error()), nil
	}
	if !found {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "session_expired", "device session expired / 设备码会话已过期"), nil
	}
	var sess deviceSession
	if err := json.Unmarshal(rawSess, &sess); err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "session_invalid", "invalid device session / 设备码会话无效"), nil
	}

	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
	form.Set("client_id", OfficialClientID)
	form.Set("device_code", sess.DeviceCode)

	out, err := p.fetchForm(ctx, ticket, p.ep.Auth+"/oauth2/token", form, map[string]string{
		"x-grok-client-surface": "ui",
	}, in.identityOverride)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "upstream_unavailable", err.Error()), nil
	}
	if out.GetTransportError() != "" {
		return pluginsdk.DataResponse(map[string]any{"status": "pending", "interval": sess.Interval}), nil
	}
	if out.GetStatus() >= 200 && out.GetStatus() < 300 {
		creds, err := p.buildCredentialsFromTokenBody(out.GetBody())
		if err != nil {
			return pluginsdk.ErrorResponse(http.StatusBadGateway, "invalid_token_response", err.Error()), nil
		}
		in.identityOverride.applyToCreds(creds)
		_ = p.host.KV().Delete(ctx, kvDeviceSession, sid)
		return pluginsdk.DataResponse(map[string]any{"status": "complete", "credentials": creds}), nil
	}

	errCode := strings.TrimSpace(gjson.GetBytes(out.GetBody(), "error").String())
	switch errCode {
	case "authorization_pending":
		return pluginsdk.DataResponse(map[string]any{"status": "pending", "interval": sess.Interval}), nil
	case "slow_down":
		sess.Interval += 5
		remTTL := deviceSessionTTL
		if sess.ExpiresAt > 0 {
			if d := time.Duration(sess.ExpiresAt-p.now().Unix()) * time.Second; d > 0 && d < remTTL {
				remTTL = d
			}
		}
		if updated, mErr := json.Marshal(sess); mErr == nil {
			_ = p.host.KV().Set(ctx, kvDeviceSession, sid, updated, remTTL)
		}
		return pluginsdk.DataResponse(map[string]any{"status": "pending", "interval": sess.Interval}), nil
	case "expired_token":
		_ = p.host.KV().Delete(ctx, kvDeviceSession, sid)
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "expired_token", "device code expired / 设备码已过期"), nil
	case "access_denied":
		_ = p.host.KV().Delete(ctx, kvDeviceSession, sid)
		return pluginsdk.ErrorResponse(http.StatusForbidden, "access_denied", "device authorization denied / 用户拒绝授权"), nil
	default:
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "device_poll_failed", "xAI device poll failed (HTTP "+strconv.Itoa(int(out.GetStatus()))+")"), nil
	}
}

// POST /auth/sso/convert — converts a Grok Web SSO cookie once into a Grok
// Build OAuth token bundle. The SSO cookie is never stored.
func (p *Plugin) handleSSOConvert(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	ticket, refused := pluginsdk.RouteProxyTicket(req)
	if refused != nil {
		return refused, nil
	}
	var in struct {
		SSOToken string `json:"sso_token"`
	}
	if err := decodeBody(req, &in); err != nil {
		return pluginsdk.BadRequest("body", "invalid_json", "invalid JSON body / 无效的 JSON 请求体"), nil
	}
	rawSSO := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(in.SSOToken), "sso="))
	if rawSSO == "" {
		return pluginsdk.BadRequest("sso_token", "required", "sso_token is required / 请提供 Grok Web SSO Cookie"), nil
	}
	cookieHdr := "sso=" + rawSSO + "; sso-rw=" + rawSSO

	// 1. Validate SSO session on accounts.x.ai.
	checkResp, err := pluginsdk.Fetch(ctx, &pluginv1.ExecutionHTTPRequest{
		Method: http.MethodGet,
		Url:    p.ep.Accounts + "/",
		Headers: map[string]string{
			"User-Agent": ssoDefaultUA,
			"Cookie":     cookieHdr,
		},
		ProxyTicket: ticket,
	})
	if err != nil || checkResp.GetTransportError() != "" {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "upstream_unavailable", "cannot reach accounts.x.ai / 无法连接 accounts.x.ai"), nil
	}
	if checkResp.GetStatus() == http.StatusUnauthorized || strings.Contains(checkResp.GetHeaders()["location"], "sign-in") {
		return pluginsdk.ErrorResponse(http.StatusUnauthorized, "sso_unauthorized", "Grok Web SSO cookie is invalid or expired / Grok Web SSO Cookie 无效或已过期"), nil
	}

	// 2. Start device flow.
	startForm := url.Values{}
	startForm.Set("client_id", OfficialClientID)
	startForm.Set("scope", OfficialOAuthScope)
	startForm.Set("referrer", OfficialOAuthReferrer)
	startResp, err := p.fetchForm(ctx, ticket, p.ep.Auth+"/oauth2/device/code", startForm, map[string]string{
		"User-Agent": ssoDefaultUA,
		"Cookie":     cookieHdr,
	})
	if err != nil || startResp.GetTransportError() != "" || startResp.GetStatus() < 200 || startResp.GetStatus() >= 300 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_device_start_failed", "start xAI device flow failed / 启动 xAI 设备流失败"), nil
	}
	deviceCode := strings.TrimSpace(gjson.GetBytes(startResp.GetBody(), "device_code").String())
	userCode := strings.TrimSpace(gjson.GetBytes(startResp.GetBody(), "user_code").String())
	if deviceCode == "" || userCode == "" {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_device_incomplete", "xAI device flow response incomplete / 设备流响应不完整"), nil
	}

	// 3. Verify & approve using SSO cookie.
	verifyForm := url.Values{"user_code": {userCode}}
	verifyResp, err := p.fetchForm(ctx, ticket, p.ep.Auth+"/oauth2/device/verify", verifyForm, map[string]string{
		"User-Agent": ssoDefaultUA,
		"Cookie":     cookieHdr,
	})
	if err != nil || verifyResp.GetTransportError() != "" || verifyResp.GetStatus() >= 400 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_verify_failed", "xAI device verify failed / 设备码校验失败"), nil
	}

	approveForm := url.Values{
		"user_code":      {userCode},
		"action":         {"allow"},
		"principal_type": {"User"},
		"principal_id":   {""},
	}
	approveResp, err := p.fetchForm(ctx, ticket, p.ep.Auth+"/oauth2/device/approve", approveForm, map[string]string{
		"User-Agent": ssoDefaultUA,
		"Cookie":     cookieHdr,
	})
	if err != nil || approveResp.GetTransportError() != "" || approveResp.GetStatus() >= 400 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_approve_failed", "xAI device approve failed / 设备码授权确认失败"), nil
	}

	// 4. Exchange device_code for OAuth token bundle.
	pollForm := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {OfficialClientID},
		"device_code": {deviceCode},
	}
	tokResp, err := p.fetchForm(ctx, ticket, p.ep.Auth+"/oauth2/token", pollForm, map[string]string{
		"x-grok-client-surface": "ui",
	})
	if err != nil || tokResp.GetTransportError() != "" || tokResp.GetStatus() < 200 || tokResp.GetStatus() >= 300 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_token_failed", "xAI SSO token exchange failed / SSO 换取 OAuth 令牌失败"), nil
	}
	creds, err := p.buildCredentialsFromTokenBody(tokResp.GetBody())
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "invalid_token_response", err.Error()), nil
	}
	return pluginsdk.DataResponse(map[string]any{"credentials": creds}), nil
}

// POST /billing/probe — queries /v1/billing?format=credits and /v1/billing for
// one account via the core's account-scoped proxy transport.
func (p *Plugin) handleBillingProbe(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if p.host == nil {
		return pluginsdk.Unavailable("plugin host not ready / 插件尚未就绪"), nil
	}
	var in struct {
		AccountID int64 `json:"account_id"`
	}
	if err := decodeBody(req, &in); err != nil {
		return pluginsdk.BadRequest("body", "invalid_json", "invalid JSON body / 无效的 JSON 请求体"), nil
	}
	if in.AccountID <= 0 {
		return pluginsdk.BadRequest("account_id", "required", "account_id is required / 缺少 account_id"), nil
	}
	acc, err := p.host.Account(ctx, in.AccountID)
	if status.Code(err) == codes.NotFound {
		return pluginsdk.ErrorResponse(http.StatusNotFound, "account_not_found", "no such Grok Build account / 找不到该 Grok Build 账号"), nil
	}
	if err != nil {
		return pluginsdk.Unavailable("read account / 读取账号失败: " + err.Error()), nil
	}
	c, err := accountCredentials(acc)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_credentials", err.Error()), nil
	}

	base := p.resolveBaseURL(acc.GetType(), c)
	sendBilling := func(rel string) (int, []byte) {
		target := joinBasePath(base, rel)
		headers := p.buildHeaders(acc.GetType(), c, target, "application/json", "")
		if c.UserID != "" {
			headers["x-userid"] = c.UserID
		}
		resp, reqErr := pluginsdk.SendAccountRequest(ctx, p.host, &pluginv1.SendAccountRequestRequest{
			AccountId: in.AccountID,
			Method:    http.MethodGet,
			Url:       target,
			Headers:   headers,
		})
		if reqErr != nil || resp == nil {
			return 0, nil
		}
		return int(resp.GetStatus()), resp.GetBody()
	}

	wStatus, wBody := sendBilling("/billing?format=credits")
	mStatus, mBody := sendBilling("/billing")

	summary := mergeBillingJSON(wStatus, wBody, mStatus, mBody)
	return pluginsdk.DataResponse(summary), nil
}

// extractGrokMoney decodes xAI /v1/billing monetary fields, which are encoded
// as proto3 `Cent` objects (`{"val": 15000}` or `{}` when `val == 0`) or raw
// JSON numbers/strings.
func extractGrokMoney(v gjson.Result) (float64, bool) {
	if !v.Exists() || v.Type == gjson.Null {
		return 0, false
	}
	switch v.Type {
	case gjson.Number:
		return v.Float(), true
	case gjson.String:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v.String()), 64); err == nil {
			return f, true
		}
	case gjson.JSON:
		if v.IsObject() {
			for _, k := range []string{"val", "cents", "amount", "value"} {
				if sub := v.Get(k); sub.Exists() {
					if f, ok := extractGrokMoney(sub); ok {
						return f, true
					}
				}
			}
			if len(v.Map()) == 0 {
				return 0, true
			}
		}
	}
	return 0, false
}

func mergeBillingJSON(wStatus int, wBody []byte, mStatus int, mBody []byte) map[string]any {
	out := map[string]any{
		"weekly_status_code":  wStatus,
		"monthly_status_code": mStatus,
	}
	if len(wBody) > 0 && gjson.ValidBytes(wBody) {
		cfg := gjson.GetBytes(wBody, "config")
		if f, ok := extractGrokMoney(cfg.Get("creditUsagePercent")); ok {
			out["usage_percent"] = f
		}
		if f, ok := extractGrokMoney(cfg.Get("prepaidBalance")); ok {
			out["prepaid_balance"] = f
		}
		if f, ok := extractGrokMoney(cfg.Get("onDemandCap")); ok {
			out["on_demand_cap"] = f
		}
		if f, ok := extractGrokMoney(cfg.Get("onDemandUsed")); ok {
			out["on_demand_used"] = f
		}
		if v := cfg.Get("currentPeriod.type"); v.Exists() {
			out["period_type"] = v.String()
		}
		if v := cfg.Get("currentPeriod.start"); v.Exists() {
			out["period_start"] = v.String()
		}
		if v := cfg.Get("currentPeriod.end"); v.Exists() {
			out["period_end"] = v.String()
		}
	}
	if len(mBody) > 0 && gjson.ValidBytes(mBody) {
		cfg := gjson.GetBytes(mBody, "config")
		if limit, ok := extractGrokMoney(cfg.Get("monthlyLimit")); ok {
			out["monthly_limit_cents"] = limit
			if math.Abs(limit-superGrokHeavyLimitCents) < 1 {
				out["plan"] = "SuperGrok Heavy"
			} else if math.Abs(limit-superGrokLimitCents) < 1 {
				out["plan"] = "SuperGrok"
			}
		}
		if used, ok := extractGrokMoney(cfg.Get("used")); ok {
			out["used_cents"] = used
		}
		if _, has := out["prepaid_balance"]; !has {
			if f, ok := extractGrokMoney(cfg.Get("prepaidBalance")); ok {
				out["prepaid_balance"] = f
			}
		}
		if _, has := out["period_start"]; !has {
			if v := cfg.Get("billingPeriodStart"); v.Exists() {
				out["period_start"] = v.String()
			}
		}
		if _, has := out["period_end"]; !has {
			if v := cfg.Get("billingPeriodEnd"); v.Exists() {
				out["period_end"] = v.String()
			}
		}
	}
	return out
}
