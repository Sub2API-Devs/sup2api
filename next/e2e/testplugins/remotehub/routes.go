package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/sdk/pluginsdk"
)

const (
	// loginNamespace holds the logins under way, for every node to poll.
	loginNamespace = "login"
	// creditsNamespace holds the credits last read of an account.
	creditsNamespace = "credits"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func fail(err error) (*pluginv1.HTTPResponse, error) {
	return pluginsdk.ErrorResponse(http.StatusBadGateway, "hub_error", err.Error()), nil
}

// answer is a console answer: {"data": v}, as the core's own routes give it.
func answer(v map[string]any) *pluginv1.HTTPResponse {
	return pluginsdk.JSONResponse(http.StatusOK, map[string]any{"data": v})
}

// hubAnswer is the JSON of a successful answer.
func hubAnswer(r *pluginv1.ExecutionHTTPResponse, err error) (gjson.Result, error) {
	if err != nil {
		return gjson.Result{}, err
	}
	if r.GetStatus() != http.StatusOK {
		return gjson.Result{}, errHub
	}
	return gjson.ParseBytes(r.GetBody()), nil
}

// asHub calls the hub with the plugin's own key, no account involved.
func (p *Plugin) asHub(ctx context.Context, path string, body any) (gjson.Result, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return gjson.Result{}, err
	}
	s := p.settings.Load()
	return hubAnswer(p.host.SendPluginRequest(ctx, &pluginv1.SendPluginRequestRequest{Method: http.MethodPost, Url: s.BaseURL + path, Body: raw,
		Headers: map[string]string{"authorization": bearer(s.Key), "content-type": "application/json"}}))
}

// asAccount calls the hub with an account's key, through its proxy.
func (p *Plugin) asAccount(ctx context.Context, method, path string, id int64) (gjson.Result, error) {
	acc, err := p.host.Account(ctx, id)
	if err != nil {
		return gjson.Result{}, err
	}
	return hubAnswer(pluginsdk.SendAccountRequest(ctx, p.host, &pluginv1.SendAccountRequestRequest{AccountId: id, Method: method,
		Url: p.settings.Load().BaseURL + path, Headers: map[string]string{"authorization": bearer(accountKey(acc))}}))
}

// status tells what the process was last configured with.
func (p *Plugin) status(context.Context, *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return answer(map[string]any{"hub_base_url": p.settings.Load().BaseURL, "websocket": p.UpstreamWebSocket()}), nil
}

// loginStart starts the login of an account that does not exist yet. The
// proxy chosen in the account form comes as a ticket.
func (p *Plugin) loginStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	ticket, refused := pluginsdk.RouteProxyTicket(req)
	if refused != nil {
		return refused, nil
	}
	proxy, err := p.host.ResolveProxyTicket(ctx, ticket)
	if err != nil {
		return fail(err)
	}
	body := map[string]any{}
	if proxy != nil {
		u := url.URL{Scheme: proxy.GetProtocol(), Host: net.JoinHostPort(proxy.GetHost(), strconv.Itoa(int(proxy.GetPort())))}
		if proxy.GetUsername() != "" {
			u.User = url.UserPassword(proxy.GetUsername(), proxy.GetPassword())
		}
		body["proxy_url"] = u.String()
	}
	a, err := p.asHub(ctx, "/hub/login/start", body)
	if err != nil {
		return fail(err)
	}
	id := a.Get("session_id").String()
	if err := p.host.KV().Set(ctx, loginNamespace, id, []byte(itoa(req.GetCaller().GetUserId())), 10*time.Minute); err != nil {
		return fail(err)
	}
	return answer(map[string]any{"session_id": id}), nil
}

func (p *Plugin) loginPoll(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	id := gjson.GetBytes(req.GetBody(), "session_id").String()
	owner, found, err := p.host.KV().Get(ctx, loginNamespace, id)
	if err != nil {
		return fail(err)
	}
	if !found || string(owner) != itoa(req.GetCaller().GetUserId()) {
		return pluginsdk.ErrorResponse(http.StatusNotFound, "no_such_login", "no such login"), nil
	}
	a, err := p.asHub(ctx, "/hub/login/poll", map[string]any{"session_id": id})
	if err != nil {
		return fail(err)
	}
	out := map[string]any{"status": a.Get("status").String()}
	if key := a.Get("account_key").String(); key != "" {
		out["credentials"] = map[string]any{"account_key": key}
	}
	return answer(out), nil
}

// creditsList reads an account's credits from the hub and keeps the number
// for creditsCounts, which any node answers without the hub.
func (p *Plugin) creditsList(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	id := gjson.GetBytes(req.GetBody(), "account_id").Int()
	a, err := p.asAccount(ctx, http.MethodGet, "/hub/account/credits", id)
	if err != nil {
		return fail(err)
	}
	n := a.Get("available").Int()
	if err := p.host.KV().Set(ctx, creditsNamespace, itoa(id), []byte(itoa(n)), time.Hour); err != nil {
		return fail(err)
	}
	return answer(map[string]any{"available": n}), nil
}

func (p *Plugin) creditsCounts(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	counts := map[string]json.RawMessage{}
	for _, v := range gjson.GetBytes(req.GetBody(), "account_ids").Array() {
		n, found, err := p.host.KV().Get(ctx, creditsNamespace, itoa(v.Int()))
		if err != nil {
			return fail(err)
		}
		if found {
			counts[itoa(v.Int())] = n
		}
	}
	return answer(map[string]any{"counts": counts}), nil
}

// creditsUse spends a credit of a used-up account and puts it back into use.
func (p *Plugin) creditsUse(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	id := gjson.GetBytes(req.GetBody(), "account_id").Int()
	if _, err := p.asAccount(ctx, http.MethodPost, "/hub/account/credits/use", id); err != nil {
		return fail(err)
	}
	r, err := pluginsdk.SetAccountAutomaticState(ctx, p.host, &pluginv1.SetAccountAutomaticStateRequest{AccountId: id,
		State: &pluginv1.AccountAutomaticState{Action: pluginv1.AccountAutomaticState_ACTION_CLEAR, ClearReasonPrefix: limitReason}})
	if err != nil {
		return fail(err)
	}
	return answer(map[string]any{"restored": r.GetChanged()}), nil
}
