package grokbuild

import (
	"context"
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
	c, bad := p.beginAuth(ctx, req, in.authOptions, subhubclient.AuthSession{})
	if bad != nil {
		return bad, nil
	}
	c.Payload["team"] = in.Team
	if uri := strings.TrimSpace(in.RedirectURI); uri != "" {
		c.Payload["redirect_uri"] = uri
	}
	data, bad := postAuth(ctx, c, hubOAuthStartPath)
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
	if bad := c.SaveSession(ctx, req, flowOAuth, out.SessionID, subhubclient.OAuthSessionTTL); bad != nil {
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
	session, bad := p.auth.Session(ctx, req, flowOAuth, in.SessionID, in.AccountID)
	if bad != nil {
		return bad, nil
	}
	cb, err := subhubclient.ParseOAuthCallback(in.CallbackURL, false)
	if err != nil {
		cb.Code, cb.State = strings.TrimSpace(in.Code), strings.TrimSpace(in.State)
	}
	if bad := cb.Refusal(); bad != nil {
		return bad, nil
	}
	if cb.Code == "" || cb.State == "" {
		return pluginsdk.BadRequest("callback_url", "invalid_callback", "paste the whole address of the page the browser ended on, with code and state / 请粘贴浏览器最后停留页面的完整地址（包含 code 与 state）"), nil
	}
	c, bad := p.beginAuth(ctx, req, in.authOptions, session)
	if bad != nil {
		return bad, nil
	}
	c.Secrets = append(c.Secrets, cb.Code)
	c.Payload["session_id"], c.Payload["code"], c.Payload["state"] = in.SessionID, cb.Code, cb.State
	if raw := strings.TrimSpace(in.CallbackURL); raw != "" {
		c.Payload["callback_url"] = raw
	}
	data, bad := postAuth(ctx, c, hubOAuthExchangePath)
	if bad != nil {
		return bad, nil
	}
	done, bad := readAuthorized(data)
	if bad != nil {
		return bad, nil
	}
	p.auth.End(ctx, session)
	return pluginsdk.DataResponse(done), nil
}

func isWebURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}
