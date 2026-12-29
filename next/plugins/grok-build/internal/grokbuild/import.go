package grokbuild

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/accountform"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// importPayload is the request that hands the tokens of an account from before
// 0.4.0 to grok-hub. The hub finds an account it already has by its agent_id,
// so that importing twice makes one account, and two accounts of one xAI login
// stay two.
func importPayload(typ string, creds accountform.Object, fields map[string]any) map[string]any {
	out := map[string]any{"auth_type": typ, "upsert_by_identity": true}
	for _, k := range legacyFields {
		if v := subhubclient.CleanSecret(creds.Str(k)); v != "" && k != "expires_at" {
			out[k] = v
		}
	}
	if exp, ok := oauthutil.ParseExpiresAt(creds["expires_at"]); ok && exp > 0 {
		out["expires_at"] = exp
	}
	for k, v := range fields {
		if v != "" && k != "clear_client_identity" {
			out[k] = v
		}
	}
	return out
}

// importAccount imports an account into the hub. failure says why it could
// not, "" when it was.
func (p *Plugin) importAccount(ctx context.Context, c Connection, payload map[string]any) (b boundAccount, failure string) {
	secrets := []string{c.HubAPIKey}
	for _, k := range []string{"access_token", "refresh_token", "id_token", "proxy_url"} {
		s, _ := payload[k].(string)
		secrets = append(secrets, s)
	}
	r, err := subhubclient.SendJSON(ctx, p.host(), subhubclient.Request{
		Method: http.MethodPost, URL: c.HubBaseURL + hubImportPath, Bearer: c.HubAPIKey, Payload: payload,
	})
	if err != nil || !succeeded(r) {
		return b, "cannot import the account into Grok Hub / 无法将账号导入 Grok Hub: " + subhubclient.DescribeFailure(HubIdentity, r, err, secrets...)
	}
	b, ok := hubAccount(r.GetBody())
	if !ok {
		return b, "Grok Hub returned no account key / Grok Hub 未返回单号密钥"
	}
	return b, ""
}

// hubAccount reads the account and its key of an answer that created or
// authorized one.
func hubAccount(body []byte) (boundAccount, bool) {
	data := gjson.ParseBytes(subhubclient.UnwrapData(body))
	account := data.Get("account")
	b := boundAccount{AccountAPIKey: subhubclient.CleanSecret(data.Get(keyField).Str)}
	for _, id := range []gjson.Result{account.Get("id"), account.Get("account_id"), data.Get("account_id")} {
		if b.RemoteAccountID <= 0 {
			b.RemoteAccountID = id.Int()
		}
	}
	_, bad := checkKey(b.AccountAPIKey, HubIdentity.AdminKeyPrefix)
	return b, b.AccountAPIKey != "" && b.RemoteAccountID > 0 && bad == ""
}

// ownAccount reads an account of the plugin for a route about it.
func (p *Plugin) ownAccount(ctx context.Context, id int64) (*pluginv1.Account, *pluginv1.HTTPResponse) {
	acc, err := p.host().Account(ctx, id)
	switch {
	case status.Code(err) == codes.NotFound || err == nil && !knownType(acc.GetType()):
		return nil, pluginsdk.ErrorResponse(http.StatusNotFound, "account_not_found", "no such Grok Build account / 找不到该 Grok Build 账号")
	case err != nil:
		return nil, pluginsdk.Unavailable("cannot read the account / 读取账号失败: " + status.Convert(err).Message())
	}
	return acc, nil
}

// accountOf is the account a route's body names, once the caller may do action
// to it.
func (p *Plugin) accountOf(ctx context.Context, req *pluginv1.HTTPRequest, action string) (*pluginv1.Account, *pluginv1.HTTPResponse) {
	var in struct {
		AccountID int64 `json:"account_id"`
	}
	if bad := decodeBody(req, &in); bad != nil {
		return nil, bad
	}
	if in.AccountID <= 0 {
		return nil, pluginsdk.BadRequest("account_id", "required", "account_id is required / 缺少 account_id")
	}
	if denied := pluginsdk.RequireAccounts(ctx, p.host(), req, action, in.AccountID); denied != nil {
		return nil, denied
	}
	return p.ownAccount(ctx, in.AccountID)
}

// POST /account/import-legacy hands the tokens of an account from before 0.4.0
// to grok-hub and returns what to store instead. It stores nothing: the caller
// saves the credentials through the core.
func (p *Plugin) handleImportLegacy(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	acc, bad := p.accountOf(ctx, req, manifest.AccountsUpdate)
	if bad != nil {
		return bad, nil
	}
	c, bad := p.managedHub()
	if bad != nil {
		return bad, nil
	}
	creds, settings, err := accountform.DecodeAccount(acc)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_credentials", status.Convert(err).Message()), nil
	}
	if key := subhubclient.CleanSecret(creds.Str(keyField)); key != "" {
		return p.alreadyImported(ctx, c, key), nil
	}
	if subhubclient.CleanSecret(creds.Str("access_token")) == "" {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "no_credentials", "the account has no token to import; authorize it again / 账号没有可导入的令牌，请重新授权"), nil
	}
	payload, bad := legacyAccountPayload(acc, creds, settings)
	if bad != nil {
		return bad, nil
	}
	b, failure := p.importAccount(ctx, c, payload)
	if failure != "" {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, "hub_import_failed", failure), nil
	}
	return pluginsdk.DataResponse(b), nil
}

// alreadyImported answers for an account that has a key.
func (p *Plugin) alreadyImported(ctx context.Context, c Connection, key string) *pluginv1.HTTPResponse {
	self, err := subhubclient.VerifyAccountSelf(ctx, p.host(), c.HubBaseURL, key)
	if err != nil {
		code, msg := describeSelfError(err)
		return pluginsdk.ErrorResponse(http.StatusBadRequest, code, msg)
	}
	return pluginsdk.DataResponse(boundAccount{AccountAPIKey: key, RemoteAccountID: self.RemoteAccountID})
}

// officialDefaults are the values of releases before 0.4.0. They stored them with
// every account; on the hub they would keep it from following its settings.
var officialDefaults = map[string]string{
	baseURLField: "https://cli-chat-proxy.grok.com/v1", "client_version": "1.0.45", "client_identifier": "grok-shell",
}

// storedAccountFields are the parameters stored with an account before 0.4.0,
// "" for those it has none of or only the default.
func storedAccountFields(acc *pluginv1.Account, creds, settings accountform.Object) map[string]any {
	fields := map[string]any{}
	for _, k := range remoteAccountFields {
		v := strings.TrimSpace(cmp.Or(settings.Str(k), creds.Str(k)))
		if def, ok := officialDefaults[k]; ok && strings.EqualFold(strings.TrimRight(v, "/"), def) {
			v = ""
		}
		fields[k] = v
	}
	fields[agentIDField] = cmp.Or(creds.Str(agentIDField), settings.Str(agentIDField), accountAgentID(acc.GetId()))
	return fields
}

// legacyAccountPayload is the import of a stored account, with the name and
// proxy the core has for it.
func legacyAccountPayload(acc *pluginv1.Account, creds, settings accountform.Object) (map[string]any, *pluginv1.HTTPResponse) {
	fields := storedAccountFields(acc, creds, settings)
	if field, code, msg := normalizeAccountFields(fields); field != "" {
		return nil, pluginsdk.BadRequest(field, code, msg)
	}
	out := importPayload(acc.GetType(), creds, fields)
	if acc.GetName() != "" {
		out["name"] = acc.GetName()
	}
	proxyURL := subhubclient.FormatAccountProxyURL(acc.GetProxy())
	switch {
	case proxyURL != "":
		out["proxy_url"] = proxyURL
	case acc.GetProxy() == nil:
		out["clear_proxy"] = true
	default:
		// Going on would send the account's traffic out without its proxy.
		return nil, pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_proxy", "the proxy of the account is incomplete / 账号绑定的代理信息不完整")
	}
	return out, nil
}
