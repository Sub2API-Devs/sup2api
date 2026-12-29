package grokbuild

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/accountform"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// authOptions is what every authorization route takes: which account it is
// for and the parameters to authorize it with. A parameter left out keeps what
// the hub has.
type authOptions struct {
	AccountID       int64  `json:"account_id"` // the saved account to authorize again
	AccountAPIKey   string `json:"account_api_key"`
	RemoteAccountID int64  `json:"remote_account_id"`
	Name            string `json:"name"`

	AgentID          *string `json:"agent_id"`
	BaseURL          *string `json:"base_url"`
	ClientVersion    *string `json:"client_version"`
	ClientIdentifier *string `json:"client_identifier"`
	UserAgent        *string `json:"user_agent"`

	// Refused: they would hand the proxy's password to the browser, or
	// authorize the account without its proxy.
	ProxyURL    string `json:"proxy_url"`
	ProxyTicket string `json:"proxy_ticket"`
}

// authCall is one call of an authorization route, ready for the hub.
type authCall struct {
	hub     Connection
	payload map[string]any
	secrets []string
	// detached: the hub no longer has the account to authorize again.
	detached bool
	// saved: it is for an account that is saved here.
	saved bool
	// stored are the parameters the saved account has here.
	stored map[string]any
}

// authSessionData is what finishing an authorization needs of its start.
type authSessionData struct {
	Detached bool `json:"detached,omitempty"`
}

// newAuthCall checks the options of a route and resolves the proxy and the
// account to authorize again.
func (p *Plugin) newAuthCall(ctx context.Context, req *pluginv1.HTTPRequest, in authOptions, detached bool) (*authCall, *pluginv1.HTTPResponse) {
	hub, bad := p.managedHub()
	if bad != nil {
		return nil, bad
	}
	if strings.TrimSpace(in.ProxyURL) != "" || strings.TrimSpace(in.ProxyTicket) != "" {
		return nil, pluginsdk.ErrorResponse(http.StatusBadRequest, "proxy_ticket_required",
			"send the proxy as a ticket in the X-Sub2API-Proxy-Ticket header, not in the body / 请通过请求头 X-Sub2API-Proxy-Ticket 传递代理票据，不能在请求体中传入代理")
	}
	payload, bad := in.fields()
	if bad != nil {
		return nil, bad
	}
	proxyURL, bad := subhubclient.ResolveProxyTicket(ctx, req)
	if bad != nil {
		return nil, bad
	}
	c := &authCall{hub: hub, payload: payload, secrets: []string{hub.HubAPIKey, proxyURL}, detached: detached, saved: in.AccountID > 0}
	if bad := p.setTarget(ctx, req, in, c); bad != nil {
		return nil, bad
	}
	hasTicket := strings.TrimSpace(pluginsdk.Header(req, subhubclient.HeaderProxyTicket)) != ""
	switch {
	case proxyURL != "":
		payload["proxy_url"] = proxyURL
	case hasTicket && (payload[keyField] != nil || payload["upsert_by_identity"] == true):
		// Also for an account nobody saved: it may have the proxy of the
		// authorization that made it.
		payload["clear_proxy"] = true
	}
	return c, nil
}

func (in authOptions) fields() (map[string]any, *pluginv1.HTTPResponse) {
	out := map[string]any{}
	for k, v := range map[string]*string{
		agentIDField: in.AgentID, baseURLField: in.BaseURL,
		"client_version": in.ClientVersion, "client_identifier": in.ClientIdentifier, "user_agent": in.UserAgent,
	} {
		if v == nil {
			continue
		}
		if !paramoverride.ValidHeaderValue(*v) {
			return nil, pluginsdk.BadRequest(k, "pattern", k+" must not contain control characters / "+k+" 不能包含控制字符")
		}
		out[k] = strings.TrimSpace(*v)
	}
	if field, code, msg := normalizeAccountFields(out); field != "" {
		return nil, pluginsdk.BadRequest(field, code, msg)
	}
	if name := strings.TrimSpace(in.Name); name != "" {
		out["name"] = name
	}
	return out, nil
}

// setTarget adds the hub's account to authorize again: the saved account's,
// or the one an unsaved form is bound to, which it must prove with the key.
func (p *Plugin) setTarget(ctx context.Context, req *pluginv1.HTTPRequest, in authOptions, c *authCall) *pluginv1.HTTPResponse {
	key, id := subhubclient.CleanSecret(in.AccountAPIKey), max(in.RemoteAccountID, 0)
	if in.AccountID > 0 {
		if denied := pluginsdk.RequireAccounts(ctx, p.host(), req, manifest.AccountsUpdate, in.AccountID); denied != nil {
			return denied
		}
		acc, bad := p.ownAccount(ctx, in.AccountID)
		if bad != nil {
			return bad
		}
		creds, settings, _ := accountform.DecodeAccount(acc)
		if key == "" {
			key = subhubclient.CleanSecret(creds.Str(keyField))
			id, _ = remoteID(creds)
		}
		c.stored = storedAccountFields(acc, creds, settings)
		c.stored["name"] = acc.GetName()
	}
	if key == "" && id > 0 {
		return pluginsdk.ErrorResponse(http.StatusForbidden, "account_key_required",
			"the account key is needed to authorize a Grok Hub account again / 重新授权 Grok Hub 账号需要提供其单号密钥")
	}
	if code, msg := checkKey(key, HubIdentity.AdminKeyPrefix); msg != "" {
		return pluginsdk.BadRequest(keyField, code, "account_api_key "+msg)
	}
	if key == "" || c.detached {
		c.withoutHubAccount()
		return nil
	}
	c.secrets = append(c.secrets, key)
	c.payload[keyField] = key
	if id > 0 {
		c.payload["account_id"] = id
	}
	return nil
}

// withoutHubAccount completes the call for a saved account the hub has no
// account of. The new one gets the parameters stored here, unless the form
// changes them. An earlier authorization may have made it already, when nobody
// saved the form after it: the hub then finds it by the agent_id, which is
// always sent, and still refuses the agent_id of another xAI user. An account
// that is new here gets none of this: without an agent_id the hub would find
// an account of the same login that belongs to another one here, and both
// would share it.
func (c *authCall) withoutHubAccount() {
	if !c.saved {
		return
	}
	for k, v := range c.stored {
		if _, submitted := c.payload[k]; !submitted && v != "" {
			c.payload[k] = v
		}
	}
	c.payload["upsert_by_identity"] = true
}

// post sends the call. When the hub no longer has the account to authorize
// again it is sent once more for a new one.
func (p *Plugin) post(ctx context.Context, c *authCall, path string) (gjson.Result, *pluginv1.HTTPResponse) {
	send := func() (*pluginv1.ExecutionHTTPResponse, error) {
		return subhubclient.SendJSON(ctx, p.host(), subhubclient.Request{
			Method: http.MethodPost, URL: c.hub.HubBaseURL + path, Bearer: c.hub.HubAPIKey, Payload: c.payload,
		})
	}
	r, err := send()
	if err == nil && r.GetStatus() == http.StatusNotFound && c.payload[keyField] != nil {
		if code, _ := subhubclient.ExtractError(r.GetBody()); code == subhubclient.CodeAccountNotFound {
			delete(c.payload, keyField)
			delete(c.payload, "account_id")
			if !c.saved {
				delete(c.payload, "clear_proxy")
			}
			c.detached = true
			c.withoutHubAccount()
			r, err = send()
		}
	}
	if bad := subhubclient.MapHTTPFailure(HubIdentity, r, err, c.secrets...); bad != nil {
		return gjson.Result{}, bad
	}
	return gjson.ParseBytes(subhubclient.UnwrapData(r.GetBody())), nil
}

// authorizedAccount is an authorization that is done: the credentials for the
// account form, and who was authorized. Nothing is stored before the form is
// saved.
type authorizedAccount struct {
	Credentials boundAccount `json:"credentials"`
	Account     accountView  `json:"account"`
}

func readAuthorized(data gjson.Result) (*authorizedAccount, *pluginv1.HTTPResponse) {
	b, ok := hubAccount([]byte(data.Raw))
	if !ok {
		return nil, incompleteAnswer()
	}
	return &authorizedAccount{Credentials: b, Account: viewAccount(data.Get("account"), b.RemoteAccountID)}, nil
}

func incompleteAnswer() *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadGateway, "upstream_error", "the answer of Grok Hub is incomplete / Grok Hub 返回的信息不完整")
}

func (p *Plugin) saveSession(ctx context.Context, req *pluginv1.HTTPRequest, s subhubclient.AuthSession, c *authCall) *pluginv1.HTTPResponse {
	s.UserID = req.GetCaller().GetUserId()
	s.Data, _ = json.Marshal(authSessionData{Detached: c.detached})
	ttl := subhubclient.OAuthSessionTTL
	if s.Flow == flowDevice {
		ttl = subhubclient.DeviceSessionTTL
	}
	return subhubclient.AuthSessionErrorResponse(p.sessions.Save(ctx, s, ttl))
}

// verifySession checks that the caller started the session for the account.
func (p *Plugin) verifySession(ctx context.Context, req *pluginv1.HTTPRequest, flow, sessionID string, accountID int64) (detached bool, bad *pluginv1.HTTPResponse) {
	if strings.TrimSpace(sessionID) == "" {
		return false, pluginsdk.BadRequest("session_id", "required", "session_id is required / 缺少 session_id")
	}
	s, err := p.sessions.Verify(ctx, flow, sessionID, req.GetCaller().GetUserId(), accountID)
	if err != nil {
		return false, subhubclient.AuthSessionErrorResponse(err)
	}
	var data authSessionData
	_ = json.Unmarshal(s.Data, &data)
	return data.Detached, nil
}

func (p *Plugin) endSession(ctx context.Context, flow, sessionID string) {
	if err := p.sessions.Delete(ctx, flow, sessionID); err != nil {
		p.log().WarnContext(ctx, "grok: delete the authorization session", "flow", flow, "error", err.Error())
	}
}
