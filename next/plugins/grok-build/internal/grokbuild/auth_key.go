package grokbuild

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/accountform"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// POST /auth/sso/convert. The cookie goes to the hub and is kept nowhere.
func (p *Plugin) handleSSOConvert(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in struct {
		authOptions
		SSOToken string `json:"sso_token"`
	}
	if bad := decodeBody(req, &in); bad != nil {
		return bad, nil
	}
	token := strings.TrimSpace(in.SSOToken)
	if token == "" {
		return pluginsdk.BadRequest("sso_token", "required", "sso_token is required / 请填写 Grok Web SSO Cookie"), nil
	}
	c, bad := p.newAuthCall(ctx, req, in.authOptions, false)
	if bad != nil {
		return bad, nil
	}
	c.secrets = append(c.secrets, token)
	c.payload["sso_token"] = token
	data, bad := p.post(ctx, c, hubSSOConvertPath)
	if bad != nil {
		return bad, nil
	}
	done, bad := readAuthorized(data)
	if bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(done), nil
}

// POST /auth/key/verify
func (p *Plugin) handleKeyVerify(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in struct {
		AccountAPIKey string `json:"account_api_key"`
	}
	if bad := decodeBody(req, &in); bad != nil {
		return bad, nil
	}
	key := subhubclient.CleanSecret(in.AccountAPIKey)
	if key == "" {
		return pluginsdk.BadRequest(keyField, "required", "enter the full gkh_ak_... key / 请填写完整的 gkh_ak_... 单号密钥"), nil
	}
	if code, msg := checkKey(key, HubIdentity.AdminKeyPrefix); msg != "" {
		return pluginsdk.BadRequest(keyField, code, "account_api_key "+msg), nil
	}
	base := p.saved().HubBaseURL
	if base == "" {
		return notConfigured(), nil
	}
	self, err := subhubclient.VerifyAccountSelf(ctx, p.host(), base, key)
	if err != nil {
		code, msg := describeSelfError(err)
		return pluginsdk.ErrorResponse(http.StatusBadRequest, code, msg), nil
	}
	return pluginsdk.DataResponse(authorizedAccount{
		Credentials: boundAccount{AccountAPIKey: key, RemoteAccountID: self.RemoteAccountID},
		Account:     viewAccount(gjson.ParseBytes(self.Data), self.RemoteAccountID),
	}), nil
}

// accountView is an account of the hub as the console shows it, without its
// tokens.
type accountView struct {
	RemoteAccountID  int64  `json:"remote_account_id"`
	Name             string `json:"name,omitempty"`
	Email            string `json:"email,omitempty"`
	UserID           string `json:"user_id,omitempty"`
	TeamID           string `json:"team_id,omitempty"`
	Plan             string `json:"plan,omitempty"`
	AgentID          string `json:"agent_id"`
	BaseURL          string `json:"base_url"`
	ClientVersion    string `json:"client_version"`
	ClientIdentifier string `json:"client_identifier"`
	UserAgent        string `json:"user_agent"`
}

func viewAccount(a gjson.Result, id int64) accountView {
	return accountView{
		RemoteAccountID: id, Name: a.Get("name").Str, Email: a.Get("email").Str,
		UserID: a.Get("user_id").Str, TeamID: a.Get("team_id").Str, Plan: cmp.Or(a.Get("plan").Str, a.Get("plan_type").Str),
		AgentID: a.Get(agentIDField).Str, BaseURL: a.Get(baseURLField).Str,
		ClientVersion: a.Get("client_version").Str, ClientIdentifier: a.Get("client_identifier").Str, UserAgent: a.Get("user_agent").Str,
	}
}

type accountRemoteAnswer struct {
	// Migrated: the account has a key of the hub.
	Migrated  bool         `json:"migrated"`
	Reachable bool         `json:"reachable"`
	Warning   string       `json:"warning,omitempty"`
	Account   *accountView `json:"account,omitempty"`
}

// POST /account/remote is what the hub has of an account, for the edit form.
func (p *Plugin) handleAccountRemote(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	acc, bad := p.accountOf(ctx, req, manifest.AccountsRead)
	if bad != nil {
		return bad, nil
	}
	creds, _, _ := accountform.DecodeAccount(acc)
	key := subhubclient.CleanSecret(creds.Str(keyField))
	if key == "" {
		return pluginsdk.DataResponse(accountRemoteAnswer{Warning: "the account is not on Grok Hub yet / 账号尚未导入 Grok Hub"}), nil
	}
	base := p.saved().HubBaseURL
	if base == "" {
		return pluginsdk.DataResponse(accountRemoteAnswer{Migrated: true, Warning: "the Grok Hub address is not configured / 未配置 Grok Hub 服务地址"}), nil
	}
	self, err := subhubclient.VerifyAccountSelf(ctx, p.host(), base, key)
	if err != nil {
		_, msg := describeSelfError(err)
		return pluginsdk.DataResponse(accountRemoteAnswer{Migrated: true, Warning: msg}), nil
	}
	view := viewAccount(gjson.ParseBytes(self.Data), self.RemoteAccountID)
	return pluginsdk.DataResponse(accountRemoteAnswer{Migrated: true, Reachable: true, Account: &view}), nil
}
