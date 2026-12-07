package grokbuild

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
)

const (
	kvOAuthSession  = "grok_oauth_session"
	kvDeviceSession = "grok_device_session"

	oauthSessionTTL     = 30 * time.Minute
	deviceSessionTTL    = 15 * time.Minute
	defaultPollInterval = 5
	maxPollInterval     = 60
	slowDownStep        = 5
	devicePollLockTTL   = 50 * time.Second
	lockReleaseTimeout  = 5 * time.Second
	ssoTokenMaxAttempts = 10
	ssoDefaultUA        = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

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
	LastPollMs int64  `json:"last_poll_ms,omitempty"`
}

func decodeBody(req *pluginv1.HTTPRequest, dst any) error {
	b := bytes.TrimSpace(req.GetBody())
	if len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, dst)
}

func sessionSaveError(label string, err error) *pluginv1.HTTPResponse {
	if errors.Is(err, pluginsdk.ErrNoCaller) {
		return pluginsdk.Unauthenticated()
	}
	return pluginsdk.Unavailable(label + ": " + err.Error())
}

func devicePollLockName(sid string) string {
	sum := sha256.Sum256([]byte(sid))
	return "grok_device_poll:" + hex.EncodeToString(sum[:16])
}

func remainingSessionTTL(expiresAt int64, now time.Time, maxTTL time.Duration) time.Duration {
	if expiresAt <= 0 {
		return maxTTL
	}
	rem := time.Unix(expiresAt, 0).Sub(now)
	if rem <= 0 {
		return time.Second
	}
	if rem < maxTTL {
		return rem
	}
	return maxTTL
}

type identityOverride struct {
	ClientVersion    string `json:"client_version"`
	ClientIdentifier string `json:"client_identifier"`
	UserAgent        string `json:"user_agent"`
	AgentID          string `json:"agent_id"`
}

func (o *identityOverride) validate() *pluginv1.HTTPResponse {
	if field, msg := badHeaderField(
		[2]string{"client_version", o.ClientVersion},
		[2]string{"client_identifier", o.ClientIdentifier},
		[2]string{"user_agent", o.UserAgent},
	); field != "" {
		return pluginsdk.BadRequest(field, "pattern", msg)
	}
	o.ClientVersion = strings.TrimSpace(o.ClientVersion)
	o.ClientIdentifier = strings.TrimSpace(o.ClientIdentifier)
	o.UserAgent = strings.TrimSpace(o.UserAgent)
	o.AgentID = strings.TrimSpace(o.AgentID)
	if o.AgentID != "" && !isUUIDv4(o.AgentID) {
		return pluginsdk.BadRequest("agent_id", "pattern", "agent_id must be a valid UUID v4 / agent_id 必须是合法的 UUID v4")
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
	if o.AgentID != "" {
		creds["agent_id"] = o.AgentID
	} else if cur, _ := creds["agent_id"].(string); strings.TrimSpace(cur) == "" {
		creds["agent_id"] = newUUIDv4()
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
	claims := mergeJWTIdentity(tok.IDToken, tok.AccessToken)
	if tok.ExpiresIn > 0 {
		creds["expires_at"] = p.currentTime().Unix() + tok.ExpiresIn
	} else if claims.exp > 0 {
		creds["expires_at"] = claims.exp
	}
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

func validLoopbackRedirectURI(raw string) bool {
	if raw == "" || !paramoverride.ValidHeaderValue(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	host := u.Hostname()
	if host != "127.0.0.1" && !strings.EqualFold(host, "localhost") {
		return false
	}
	if port := u.Port(); port != "" {
		n, pErr := strconv.Atoi(port)
		if pErr != nil || n <= 0 || n > 65535 {
			return false
		}
	}
	return true
}

// POST /auth/oauth/start
func (p *Plugin) handleOAuthStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if p.host == nil {
		return pluginsdk.Unavailable("plugin host not ready / 插件尚未就绪"), nil
	}
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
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
	} else if !validLoopbackRedirectURI(redirectURI) {
		return pluginsdk.BadRequest("redirect_uri", "format", "redirect_uri must be an http://127.0.0.1 or http://localhost loopback URL / redirect_uri 必须是 http://127.0.0.1 或 http://localhost 本地回环地址"), nil
	}
	state := oauthutil.RandomToken(24)
	verifier := oauthutil.RandomToken(32)
	nonce := oauthutil.RandomToken(24)

	sess := oauthSession{
		State:        state,
		CodeVerifier: verifier,
		RedirectURI:  redirectURI,
		Team:         in.Team,
	}
	sessionID, err := pluginsdk.SaveCallerSession(ctx, p.host.KV(), kvOAuthSession, req, sess, oauthSessionTTL)
	if err != nil {
		return sessionSaveError("save oauth session / 保存授权会话失败", err), nil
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
	q.Set("code_challenge", oauthutil.PKCEChallenge(verifier))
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

func parseOAuthCallbackInput(rawURL, rawCode, rawState string) (code, state, cbErr, cbErrDesc string, bad *pluginv1.HTTPResponse) {
	code = strings.TrimSpace(rawCode)
	state = strings.TrimSpace(rawState)
	cb := strings.TrimSpace(rawURL)
	if cb == "" {
		return code, state, "", "", nil
	}
	cb = strings.Trim(cb, "\"'<>` \t\r\n")
	cb = strings.ReplaceAll(cb, "&amp;", "&")
	var query, fragment string
	if i := strings.IndexByte(cb, '#'); i >= 0 {
		cb, fragment = cb[:i], cb[i+1:]
	}
	switch i := strings.IndexByte(cb, '?'); {
	case i >= 0:
		query = cb[i+1:]
	case strings.Contains(cb, "://") || (!strings.Contains(cb, "=") && strings.Contains(cb, "/")):
		query = ""
	default:
		query = cb
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return "", "", "", "", pluginsdk.BadRequest("callback_url", "invalid", "invalid callback_url / 回调 URL 无效")
	}
	if values.Get("code") == "" && values.Get("error") == "" && fragment != "" {
		if fv, ferr := url.ParseQuery(fragment); ferr == nil {
			values = fv
		}
	}
	if c := strings.TrimSpace(values.Get("code")); c != "" {
		code = c
	}
	if s := strings.TrimSpace(values.Get("state")); s != "" {
		state = s
	}
	cbErr = strings.TrimSpace(values.Get("error"))
	cbErrDesc = strings.TrimSpace(values.Get("error_description"))
	return code, state, cbErr, cbErrDesc, nil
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

	var sess oauthSession
	found, err := pluginsdk.LoadCallerSession(ctx, p.host.KV(), kvOAuthSession, sid, req, &sess)
	if err != nil {
		return pluginsdk.Unavailable("read oauth session / 读取授权会话失败: " + err.Error()), nil
	}
	if !found {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "session_expired", "authorization session expired; start again / 授权会话已过期，请重新发起"), nil
	}

	code, gotState, cbErr, cbErrDesc, bad := parseOAuthCallbackInput(in.CallbackURL, in.Code, in.State)
	if bad != nil {
		return bad, nil
	}
	if gotState == "" || gotState != sess.State {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "state_mismatch", "OAuth state mismatch; paste the full callback URL with state / OAuth state 不匹配，请粘贴包含 state 的完整回调 URL"), nil
	}
	if cbErr != "" {
		detail := cbErr
		if cbErrDesc != "" {
			detail += ": " + cbErrDesc
		}
		if cbErr == "access_denied" {
			_ = p.host.KV().Delete(ctx, kvOAuthSession, sid)
			return pluginsdk.ErrorResponse(http.StatusBadRequest, "access_denied", "OAuth authorization denied / 授权被拒绝 ("+detail+")"), nil
		}
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "oauth_error", "OAuth authorization failed / 授权失败 ("+detail+")"), nil
	}
	if code == "" {
		return pluginsdk.BadRequest("code", "required", "authorization code is required / 缺少授权码 code"), nil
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
		errCode, errDesc := oauthutil.ExtractError(out.GetBody())
		suffix := "HTTP " + strconv.Itoa(int(out.GetStatus()))
		if errCode != "" {
			suffix += ": " + errCode
		}
		if errDesc != "" {
			suffix += " (" + errDesc + ")"
		}
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "token_exchange_failed", "xAI token exchange failed / 换取令牌失败 ("+suffix+")"), nil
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
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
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
		"x-grok-client-surface": OfficialClientSurface,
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
		dc.Interval = defaultPollInterval
	} else if dc.Interval > maxPollInterval {
		dc.Interval = maxPollInterval
	}
	ttl := deviceSessionTTL
	if dc.ExpiresIn > 0 && time.Duration(dc.ExpiresIn)*time.Second < ttl {
		ttl = time.Duration(dc.ExpiresIn) * time.Second
	}
	sess := deviceSession{
		DeviceCode: dc.DeviceCode,
		UserCode:   dc.UserCode,
		Interval:   dc.Interval,
		ExpiresAt:  p.currentTime().Add(ttl).Unix(),
	}
	sid, err := pluginsdk.SaveCallerSession(ctx, p.host.KV(), kvDeviceSession, req, sess, ttl)
	if err != nil {
		return sessionSaveError("save device session / 保存设备码会话失败", err), nil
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

	// Verify caller ownership BEFORE acquiring the session lock so another user
	// cannot probe or block the owner's device session.
	if found, err := pluginsdk.LoadCallerSession(ctx, p.host.KV(), kvDeviceSession, sid, req, new(deviceSession)); err != nil {
		return pluginsdk.Unavailable("read device session / 读取设备码会话失败: " + err.Error()), nil
	} else if !found {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "session_expired", "device session expired / 设备码会话已过期"), nil
	}

	lock, acquired, err := p.host.Locks().TryAcquire(ctx, devicePollLockName(sid), devicePollLockTTL)
	if err != nil {
		return pluginsdk.Unavailable("lock device session / 锁定设备码会话失败: " + err.Error()), nil
	}
	if !acquired {
		return pluginsdk.DataResponse(map[string]any{"status": "pending", "interval": defaultPollInterval}), nil
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockReleaseTimeout)
		defer cancel()
		_ = lock.Release(relCtx)
	}()

	var sess deviceSession
	found, err := pluginsdk.LoadCallerSession(ctx, p.host.KV(), kvDeviceSession, sid, req, &sess)
	if err != nil {
		return pluginsdk.Unavailable("read device session / 读取设备码会话失败: " + err.Error()), nil
	}
	now := p.currentTime()
	if !found || (sess.ExpiresAt > 0 && now.Unix() >= sess.ExpiresAt) {
		if found {
			_ = p.host.KV().Delete(ctx, kvDeviceSession, sid)
		}
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "session_expired", "device session expired / 设备码会话已过期"), nil
	}

	// Enforce minimum polling interval (with 1s slack for browser timer jitter).
	minWaitMs := int64(max(sess.Interval-1, 1)) * 1000
	if sess.LastPollMs > 0 && now.UnixMilli()-sess.LastPollMs < minWaitMs {
		return pluginsdk.DataResponse(map[string]any{"status": "pending", "interval": sess.Interval}), nil
	}
	sess.LastPollMs = now.UnixMilli()
	remTTL := remainingSessionTTL(sess.ExpiresAt, now, deviceSessionTTL)
	if err := pluginsdk.UpdateCallerSession(ctx, p.host.KV(), kvDeviceSession, sid, req, sess, remTTL); err != nil {
		return sessionSaveError("save device session / 保存设备码会话失败", err), nil
	}

	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
	form.Set("client_id", OfficialClientID)
	form.Set("device_code", sess.DeviceCode)

	out, err := p.fetchForm(ctx, ticket, p.ep.Auth+"/oauth2/token", form, map[string]string{
		"x-grok-client-surface": OfficialClientSurface,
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

	errCode, _ := oauthutil.ExtractError(out.GetBody())
	switch errCode {
	case "authorization_pending":
		return pluginsdk.DataResponse(map[string]any{"status": "pending", "interval": sess.Interval}), nil
	case "slow_down":
		sess.Interval = min(sess.Interval+slowDownStep, maxPollInterval)
		_ = pluginsdk.UpdateCallerSession(ctx, p.host.KV(), kvDeviceSession, sid, req, sess, remTTL)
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

func headerValue(headers map[string]string, name string) string {
	if len(headers) == 0 {
		return ""
	}
	if v, ok := headers[name]; ok {
		return v
	}
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func isSignInRedirect(headers map[string]string) bool {
	loc := strings.ToLower(headerValue(headers, "location"))
	return strings.Contains(loc, "sign-in") || strings.Contains(loc, "sign-up")
}

// extractSSOCookieValue extracts the `sso` cookie value from a raw token,
// `sso=<val>`, or a multi-cookie string such as `sso-rw=abc; sso=xyz`.
func extractSSOCookieValue(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, ";") {
		var fallbackRW string
		for _, part := range strings.Split(s, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			k, v, hasEq := strings.Cut(part, "=")
			if !hasEq {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(k))
			val := strings.TrimSpace(v)
			if key == "sso" && val != "" {
				return val
			}
			if key == "sso-rw" && val != "" && fallbackRW == "" {
				fallbackRW = val
			}
		}
		return fallbackRW
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "sso=") {
		return strings.TrimSpace(s[4:])
	}
	if strings.HasPrefix(lower, "sso-rw=") {
		return strings.TrimSpace(s[7:])
	}
	return s
}

func fetchBrowserForm(ctx context.Context, ticket, rawURL, cookieHdr string, form url.Values) (*pluginv1.ExecutionHTTPResponse, error) {
	return pluginsdk.Fetch(ctx, &pluginv1.ExecutionHTTPRequest{
		Method: http.MethodPost,
		Url:    rawURL,
		Headers: map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"User-Agent":   ssoDefaultUA,
			"Cookie":       cookieHdr,
		},
		Body:        []byte(form.Encode()),
		ProxyTicket: ticket,
	})
}

// POST /auth/sso/convert — converts a Grok Web SSO cookie once into a Grok
// Build OAuth token bundle. The SSO cookie is never stored.
func (p *Plugin) handleSSOConvert(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req.GetCaller().GetUserId() <= 0 {
		return pluginsdk.Unauthenticated(), nil
	}
	ticket, refused := pluginsdk.RouteProxyTicket(req)
	if refused != nil {
		return refused, nil
	}
	var in struct {
		SSOToken string `json:"sso_token"`
		identityOverride
	}
	if err := decodeBody(req, &in); err != nil {
		return pluginsdk.BadRequest("body", "invalid_json", "invalid JSON body / 无效的 JSON 请求体"), nil
	}
	if bad := in.identityOverride.validate(); bad != nil {
		return bad, nil
	}
	if field, msg := badHeaderField([2]string{"sso_token", in.SSOToken}); field != "" {
		return pluginsdk.BadRequest(field, "pattern", msg), nil
	}
	rawSSO := extractSSOCookieValue(in.SSOToken)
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
	checkStatus := int(checkResp.GetStatus())
	if checkStatus == http.StatusUnauthorized || (checkStatus >= 300 && checkStatus < 400 && isSignInRedirect(checkResp.GetHeaders())) {
		return pluginsdk.ErrorResponse(http.StatusUnauthorized, "sso_unauthorized", "Grok Web SSO cookie is invalid or expired / Grok Web SSO Cookie 无效或已过期"), nil
	}
	if checkStatus < 200 || checkStatus >= 400 || (checkStatus >= 300 && strings.TrimSpace(headerValue(checkResp.GetHeaders(), "location")) == "") {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_check_failed", "accounts.x.ai rejected SSO check (HTTP "+strconv.Itoa(checkStatus)+") / accounts.x.ai 校验 SSO 会话失败 (HTTP "+strconv.Itoa(checkStatus)+")"), nil
	}

	// 2. Start device flow.
	startForm := url.Values{}
	startForm.Set("client_id", OfficialClientID)
	startForm.Set("scope", OfficialOAuthScope)
	startForm.Set("referrer", OfficialOAuthReferrer)
	startResp, err := p.fetchForm(ctx, ticket, p.ep.Auth+"/oauth2/device/code", startForm, map[string]string{
		"User-Agent": ssoDefaultUA,
		"Cookie":     cookieHdr,
	}, in.identityOverride)
	if err != nil || startResp.GetTransportError() != "" || startResp.GetStatus() < 200 || startResp.GetStatus() >= 300 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_device_start_failed", "start xAI device flow failed / 启动 xAI 设备流失败"), nil
	}
	deviceCode := strings.TrimSpace(gjson.GetBytes(startResp.GetBody(), "device_code").String())
	userCode := strings.TrimSpace(gjson.GetBytes(startResp.GetBody(), "user_code").String())
	if deviceCode == "" || userCode == "" {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_device_incomplete", "xAI device flow response incomplete / 设备流响应不完整"), nil
	}

	// 3a & 3b. Verify & approve using pure browser headers (no CLI x-grok-client-* headers).
	verifyResp, err := fetchBrowserForm(ctx, ticket, p.ep.Auth+"/oauth2/device/verify", cookieHdr, url.Values{"user_code": {userCode}})
	if err != nil || verifyResp.GetTransportError() != "" {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_verify_failed", "xAI device verify failed / 设备码校验失败"), nil
	}
	vStatus := int(verifyResp.GetStatus())
	if vStatus == http.StatusUnauthorized || (vStatus >= 300 && vStatus < 400 && isSignInRedirect(verifyResp.GetHeaders())) {
		return pluginsdk.ErrorResponse(http.StatusUnauthorized, "sso_unauthorized", "Grok Web SSO cookie is invalid or expired / Grok Web SSO Cookie 无效或已过期"), nil
	}
	if vStatus < 200 || vStatus >= 300 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_verify_failed", "xAI device verify failed (HTTP "+strconv.Itoa(vStatus)+") / 设备码校验失败 (HTTP "+strconv.Itoa(vStatus)+")"), nil
	}

	approveForm := url.Values{
		"user_code":      {userCode},
		"action":         {"allow"},
		"principal_type": {"User"},
		"principal_id":   {""},
	}
	approveResp, err := fetchBrowserForm(ctx, ticket, p.ep.Auth+"/oauth2/device/approve", cookieHdr, approveForm)
	if err != nil || approveResp.GetTransportError() != "" {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_approve_failed", "xAI device approve failed / 设备码授权确认失败"), nil
	}
	aStatus := int(approveResp.GetStatus())
	if aStatus == http.StatusUnauthorized || (aStatus >= 300 && aStatus < 400 && isSignInRedirect(approveResp.GetHeaders())) {
		return pluginsdk.ErrorResponse(http.StatusUnauthorized, "sso_unauthorized", "Grok Web SSO cookie is invalid or expired / Grok Web SSO Cookie 无效或已过期"), nil
	}
	if aStatus < 200 || aStatus >= 300 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_approve_failed", "xAI device approve failed (HTTP "+strconv.Itoa(aStatus)+") / 设备码授权确认失败 (HTTP "+strconv.Itoa(aStatus)+")"), nil
	}

	// 4. Exchange device_code for OAuth token bundle, polling in a bounded loop
	// when auth.x.ai briefly reports authorization_pending / slow_down.
	pollForm := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {OfficialClientID},
		"device_code": {deviceCode},
	}
	pollGap := p.ssoPollDelay
	if pollGap <= 0 {
		pollGap = defaultSSOTokenPollGap
	}
	var tokResp *pluginv1.ExecutionHTTPResponse
	for attempt := 0; attempt < ssoTokenMaxAttempts; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(pollGap)
			select {
			case <-ctx.Done():
				timer.Stop()
				return pluginsdk.ErrorResponse(http.StatusBadGateway, "upstream_unavailable", ctx.Err().Error()), nil
			case <-timer.C:
			}
		}
		tokResp, err = p.fetchForm(ctx, ticket, p.ep.Auth+"/oauth2/token", pollForm, map[string]string{
			"x-grok-client-surface": OfficialClientSurface,
		}, in.identityOverride)
		if err != nil || tokResp.GetTransportError() != "" {
			return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_token_failed", "xAI SSO token exchange failed / SSO 换取 OAuth 令牌失败"), nil
		}
		st := int(tokResp.GetStatus())
		if st >= 200 && st < 300 {
			break
		}
		if st == http.StatusBadRequest || st == http.StatusPreconditionRequired {
			errCode, _ := oauthutil.ExtractError(tokResp.GetBody())
			if errCode == "authorization_pending" || errCode == "slow_down" {
				continue
			}
		}
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_token_failed", "xAI SSO token exchange failed / SSO 换取 OAuth 令牌失败"), nil
	}
	if tokResp == nil || tokResp.GetStatus() < 200 || tokResp.GetStatus() >= 300 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "sso_token_failed", "xAI SSO token exchange failed / SSO 换取 OAuth 令牌失败"), nil
	}
	creds, err := p.buildCredentialsFromTokenBody(tokResp.GetBody())
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "invalid_token_response", err.Error()), nil
	}
	in.identityOverride.applyToCreds(creds)
	return pluginsdk.DataResponse(map[string]any{"credentials": creds}), nil
}

// POST /billing/probe — queries /v1/billing?format=credits and /v1/billing for
// one account via the core's account egress (the sub2api-grok-cli bridge). It
// does not write the quota snapshot (a force refresh does, quota.go) but
// remembers the period end like it.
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

	base := p.resolveBaseURL(c)
	sendBilling := func(rel string) (int, []byte) {
		target := joinBasePath(base, rel)
		headers := p.billingHeaders(c, target)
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

	wStatus, wBody := sendBilling(billingCreditsPath)
	mStatus, mBody := sendBilling("/billing")
	// The period end also holds a used-up account until then (ClassifyError).
	if wStatus >= 200 && wStatus < 300 {
		if cp, ok := readCreditPeriod(wBody); ok && !cp.end.IsZero() {
			p.storePeriodEnd(ctx, in.AccountID, cp.end, p.currentTime())
		}
	}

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
		f, err := strconv.ParseFloat(strings.TrimSpace(v.String()), 64)
		return f, err == nil
	case gjson.JSON:
		if !v.IsObject() {
			return 0, false
		}
		for _, k := range []string{"val", "cents", "amount", "value"} {
			if f, ok := extractGrokMoney(v.Get(k)); ok {
				return f, true
			}
		}
		return 0, len(v.Map()) == 0
	default:
		return 0, false
	}
}

func mergeBillingJSON(wStatus int, wBody []byte, mStatus int, mBody []byte) map[string]any {
	out := map[string]any{
		"weekly_status_code":  wStatus,
		"monthly_status_code": mStatus,
	}
	if wStatus >= 200 && wStatus < 300 {
		applyWeeklyBilling(out, wBody)
	}
	if mStatus >= 200 && mStatus < 300 {
		applyMonthlyBilling(out, mBody)
	}
	return out
}

func nonEmptyJSONString(v gjson.Result) (string, bool) {
	if !v.Exists() || v.Type == gjson.Null {
		return "", false
	}
	s := strings.TrimSpace(v.String())
	return s, s != ""
}

func applyWeeklyBilling(out map[string]any, body []byte) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return
	}
	cfg := gjson.GetBytes(body, "config")
	for _, pair := range [][2]string{
		{"usage_percent", "creditUsagePercent"},
		{"prepaid_balance", "prepaidBalance"},
		{"on_demand_cap", "onDemandCap"},
		{"on_demand_used", "onDemandUsed"},
	} {
		if f, ok := extractGrokMoney(cfg.Get(pair[1])); ok {
			out[pair[0]] = f
		}
	}
	for _, pair := range [][2]string{
		{"period_type", "currentPeriod.type"},
		{"period_start", "currentPeriod.start"},
		{"period_end", "currentPeriod.end"},
	} {
		if s, ok := nonEmptyJSONString(cfg.Get(pair[1])); ok {
			out[pair[0]] = s
		}
	}
}

func applyMonthlyBilling(out map[string]any, body []byte) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return
	}
	cfg := gjson.GetBytes(body, "config")
	if limit, ok := extractGrokMoney(cfg.Get("monthlyLimit")); ok {
		out["monthly_limit_cents"] = limit
		switch {
		case math.Abs(limit-superGrokHeavyLimitCents) < 1:
			out["plan"] = "SuperGrok Heavy"
		case math.Abs(limit-superGrokLimitCents) < 1:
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
	for _, pair := range [][2]string{
		{"period_start", "billingPeriodStart"},
		{"period_end", "billingPeriodEnd"},
	} {
		if _, has := out[pair[0]]; !has {
			if s, ok := nonEmptyJSONString(cfg.Get(pair[1])); ok {
				out[pair[0]] = s
			}
		}
	}
}
