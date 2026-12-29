package grokbuild

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const flowOAuth = "oauth"

type oauthStart struct {
	SessionID    string `json:"session_id"`
	AuthorizeURL string `json:"authorize_url"`
	RedirectURI  string `json:"redirect_uri,omitempty"`
	ExpiresIn    int64  `json:"expires_in,omitempty"`
}

// POST /auth/oauth/start
func (p *Plugin) handleOAuthStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in struct {
		authOptions
		Team        bool   `json:"team"`
		RedirectURI string `json:"redirect_uri"`
	}
	if bad := decodeBody(req, &in); bad != nil {
		return bad, nil
	}
	c, bad := p.newAuthCall(ctx, req, in.authOptions, false)
	if bad != nil {
		return bad, nil
	}
	c.payload["team"] = in.Team
	if uri := strings.TrimSpace(in.RedirectURI); uri != "" {
		c.payload["redirect_uri"] = uri
	}
	data, bad := p.post(ctx, c, hubOAuthStartPath)
	if bad != nil {
		return bad, nil
	}
	out := oauthStart{
		SessionID: data.Get("session_id").Str, AuthorizeURL: data.Get("authorize_url").Str,
		RedirectURI: data.Get("redirect_uri").Str, ExpiresIn: data.Get("expires_in").Int(),
	}
	if out.SessionID == "" || !isWebURL(out.AuthorizeURL) {
		return incompleteAnswer(), nil
	}
	if bad := p.saveSession(ctx, req, subhubclient.AuthSession{Flow: flowOAuth, SessionID: out.SessionID, AccountID: in.AccountID}, c); bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(out), nil
}

// POST /auth/oauth/exchange
func (p *Plugin) handleOAuthExchange(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in struct {
		authOptions
		SessionID   string `json:"session_id"`
		CallbackURL string `json:"callback_url"`
		Code        string `json:"code"`
		State       string `json:"state"`
	}
	if bad := decodeBody(req, &in); bad != nil {
		return bad, nil
	}
	detached, bad := p.verifySession(ctx, req, flowOAuth, in.SessionID, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	cb := parseCallback(in.CallbackURL)
	if cb.code == "" && cb.failure == "" {
		cb.code, cb.state = strings.TrimSpace(in.Code), strings.TrimSpace(in.State)
	}
	if bad := cb.check(); bad != nil {
		return bad, nil
	}
	c, bad := p.newAuthCall(ctx, req, in.authOptions, detached)
	if bad != nil {
		return bad, nil
	}
	c.secrets = append(c.secrets, cb.code)
	c.payload["session_id"], c.payload["code"], c.payload["state"] = in.SessionID, cb.code, cb.state
	if raw := strings.TrimSpace(in.CallbackURL); raw != "" {
		c.payload["callback_url"] = raw
	}
	data, bad := p.post(ctx, c, hubOAuthExchangePath)
	if bad != nil {
		return bad, nil
	}
	done, bad := readAuthorized(data)
	if bad != nil {
		return bad, nil
	}
	p.endSession(ctx, flowOAuth, in.SessionID)
	return pluginsdk.DataResponse(done), nil
}

// callback is the address xAI sent the browser back to.
type callback struct {
	code, state     string
	failure, detail string
}

// parseCallback reads a pasted callback address, or its query alone.
func parseCallback(raw string) callback {
	s := strings.ReplaceAll(strings.Trim(raw, "\"'<>` \t\r\n"), "&amp;", "&")
	s, fragment, _ := strings.Cut(s, "#")
	_, query, found := strings.Cut(s, "?")
	if !found && !strings.Contains(s, "://") {
		query = s
	}
	v, _ := url.ParseQuery(query)
	if v.Get("code") == "" && v.Get("error") == "" {
		if fv, err := url.ParseQuery(fragment); err == nil && fragment != "" {
			v = fv
		}
	}
	return callback{
		code: strings.TrimSpace(v.Get("code")), state: strings.TrimSpace(v.Get("state")),
		failure: strings.TrimSpace(v.Get("error")), detail: strings.TrimSpace(v.Get("error_description")),
	}
}

func (cb callback) check() *pluginv1.HTTPResponse {
	detail := strings.Trim(cb.failure+": "+cb.detail, ": ")
	switch {
	case cb.failure == "access_denied":
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "access_denied", "the authorization was denied / 授权被拒绝 ("+detail+")")
	case cb.failure != "":
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "authorization_failed", "the authorization failed / 授权失败 ("+detail+")")
	case cb.code == "" || cb.state == "":
		return pluginsdk.BadRequest("callback_url", "invalid_callback", "paste the whole address of the page the browser ended on, with code and state / 请粘贴浏览器最后停留页面的完整地址（包含 code 与 state）")
	}
	return nil
}

func isWebURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}
