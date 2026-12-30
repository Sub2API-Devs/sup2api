package grokbuild

import (
	"context"
	"strings"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/accountform"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// authOptions is what every authorization route takes: which account it is
// for and the parameters to authorize it with. A parameter left out keeps what
// the hub has.
type authOptions struct {
	subhubclient.AuthTarget
	Name string `json:"name"`

	AgentID          *string `json:"agent_id"`
	BaseURL          *string `json:"base_url"`
	ClientVersion    *string `json:"client_version"`
	ClientIdentifier *string `json:"client_identifier"`
	UserAgent        *string `json:"user_agent"`
}

// beginAuth checks the options of a route and resolves the proxy and the
// account to authorize again.
func (p *Plugin) beginAuth(ctx context.Context, req *pluginv1.HTTPRequest, in authOptions, s subhubclient.AuthSession) (*subhubclient.AuthCall, *pluginv1.HTTPResponse) {
	payload, bad := in.fields()
	if bad != nil {
		return nil, bad
	}
	return p.auth.Begin(ctx, req, in.AuthTarget, payload, s)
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

// withoutHubAccount completes the call for a saved account the hub has no
// account of. The new one gets the parameters stored here, unless the form
// changes them. An earlier authorization may have made it already, when nobody
// saved the form after it: the hub then finds it by the agent_id, which is
// always sent, and still refuses the agent_id of another xAI user. An account
// that is new here gets none of this: without an agent_id the hub would find
// an account of the same login that belongs to another one here, and both
// would share it.
func withoutHubAccount(c *subhubclient.AuthCall) {
	creds, settings, _ := accountform.DecodeAccount(c.Account)
	stored := storedAccountFields(c.Account, creds, settings)
	stored["name"] = c.Account.GetName()
	for k, v := range stored {
		if _, submitted := c.Payload[k]; !submitted && v != "" {
			c.Payload[k] = v
		}
	}
	c.Payload["upsert_by_identity"] = true
}

// postAuth sends the call and returns the data of the answer.
func postAuth(ctx context.Context, c *subhubclient.AuthCall, path string) (gjson.Result, *pluginv1.HTTPResponse) {
	r, bad := c.Post(ctx, path)
	if bad != nil {
		return gjson.Result{}, bad
	}
	return hubData(r), nil
}

func hubData(r *pluginv1.ExecutionHTTPResponse) gjson.Result {
	return gjson.ParseBytes(subhubclient.UnwrapData(r.GetBody()))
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

func incompleteAnswer() *pluginv1.HTTPResponse { return subhubclient.IncompleteAnswer(HubIdentity) }
