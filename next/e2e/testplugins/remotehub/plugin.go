package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/sdk/pluginsdk"
)

// Plugin is the hub_key account type and its console routes.
type Plugin struct {
	*pluginsdk.Router
	host     pluginsdk.Host
	settings atomic.Pointer[settings]
	quota    []manifest.QuotaHeader
}

// settings are the plugin's settings: where the hub is, and whether a
// Responses WebSocket goes to the hub's own.
type settings struct {
	BaseURL   string `json:"hub_base_url"`
	Key       string `json:"hub_api_key"`
	WebSocket *bool  `json:"native_websocket_enabled"`
}

// New returns the plugin without a hub.
func New() *Plugin {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		panic(err)
	}
	p := &Plugin{Router: pluginsdk.NewRouter(), quota: m.AccountTypes[0].Quota.Headers}
	p.settings.Store(&settings{})
	p.Handle(http.MethodGet, "/status", p.status)
	p.Handle(http.MethodPost, "/login/start", p.loginStart)
	p.Handle(http.MethodPost, "/login/poll", p.loginPoll)
	p.Handle(http.MethodPost, "/credits/list", p.creditsList)
	p.Handle(http.MethodPost, "/credits/counts", p.creditsCounts)
	p.Handle(http.MethodPost, "/credits/use", p.creditsUse)
	return p
}

func (p *Plugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.host = h
	return nil
}

func parseSettings(raw json.RawMessage) (*settings, error) {
	s := &settings{}
	if err := json.Unmarshal(raw, s); err != nil {
		return nil, err
	}
	s.BaseURL = strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if s.BaseURL != "" && !strings.Contains(s.BaseURL, "://") {
		s.BaseURL = "http://" + s.BaseURL
	}
	return s, nil
}

func (p *Plugin) Configure(_ context.Context, cfg pluginsdk.Config) error {
	s, err := parseSettings(cfg.JSON)
	if err == nil {
		p.settings.Store(s)
	}
	return err
}

// ValidateSettings stores the address as a URL: a bare host:port is http.
func (p *Plugin) ValidateSettings(_ context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	s, err := parseSettings(cfg.JSON)
	if err != nil {
		return nil, err
	}
	return json.Marshal(s)
}

// UpstreamWebSocket: on unless the setting turns it off.
func (p *Plugin) UpstreamWebSocket() bool {
	ws := p.settings.Load().WebSocket
	return ws == nil || *ws
}

func accountKey(acc *pluginv1.Account) string {
	return gjson.Get(acc.GetCredentialsJson(), "account_key").String()
}

// proxyURL is p as a URL, "" for no proxy.
func proxyURL(p *pluginv1.AccountProxy) string {
	if p == nil {
		return ""
	}
	u := url.URL{Scheme: p.GetProtocol(), Host: net.JoinHostPort(p.GetHost(), strconv.Itoa(int(p.GetPort())))}
	if p.GetUsername() != "" {
		u.User = url.UserPassword(p.GetUsername(), p.GetPassword())
	}
	return u.String()
}

// accountHeaders are what the hub needs to know of an account: its key and
// the proxy it goes out through. The core calls a plugin whose only upstream
// is the one of its settings directly: the proxy is the hub's to use.
func accountHeaders(acc *pluginv1.Account) map[string]string {
	h := map[string]string{"authorization": bearer(accountKey(acc))}
	if p := proxyURL(acc.GetProxy()); p != "" {
		h["x-hub-proxy-url"] = p
	}
	return h
}

func bearer(key string) string { return "Bearer " + key }

// BuildUpstream sends the request to the hub with the account's key.
func (p *Plugin) BuildUpstream(_ context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	meta, base := in.GetMeta(), p.settings.Load().BaseURL
	if base == "" {
		return nil, pluginsdk.Classified(&pluginv1.ClassifyErrorResponse{Reason: "the plugin settings name no hub"})
	}
	var u *pluginsdk.Upstream
	switch meta.GetProtocol() {
	case "openai.responses":
		u = pluginsdk.NewUpstream(http.MethodPost, base+"/v1/responses")
	case "openai.responses_ws":
		u = pluginsdk.NewUpstream(http.MethodGet, pluginsdk.WebSocketURL(base+"/v1/responses"))
	case "openai.images":
		path := "/v1/images/generations"
		if meta.GetUpstreamEndpoint() == "images_edits" {
			path = "/v1/images/edits"
		}
		u = pluginsdk.NewUpstream(http.MethodPost, base+path)
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", meta.GetProtocol())
	}
	for k, v := range in.GetInboundHeaders() {
		u.DefaultHeader(k, v)
	}
	if meta.GetProtocol() != "openai.responses_ws" {
		u.DefaultHeader("content-type", "application/json")
	}
	for k, v := range accountHeaders(in.GetAccount()) {
		u.Header(k, v)
	}
	u.DefaultHeader("x-hub-client-protocol", meta.GetClientProtocol()).
		DefaultHeader("x-hub-upstream-model", meta.GetModel())
	return u.Body(in.GetBody()).Model(pluginsdk.RequestModel(in)).Build()
}

func (p *Plugin) BuildTestRequest(_ context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	protocol, path, body := "openai.responses", "/v1/responses", map[string]any{"model": in.GetModel(), "input": "hi", "stream": true}
	if ps := in.GetProtocols(); len(ps) > 0 && !slices.Contains(ps, protocol) && slices.Contains(ps, "openai.images") {
		protocol, path, body = "openai.images", "/v1/images/generations", map[string]any{"model": in.GetModel(), "prompt": "a dot"}
	}
	raw, err := json.Marshal(body)
	return &pluginv1.BuildTestRequestResponse{
		Method: http.MethodPost, Url: p.settings.Load().BaseURL + path, BodyJson: string(raw), Model: in.GetModel(), UsageProtocol: protocol,
		Headers: map[string]string{"authorization": bearer(accountKey(in.GetAccount())), "content-type": "application/json", "x-hub-is-probe": "1"},
	}, err
}

func (p *Plugin) ValidateCredentials(_ context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	if gjson.Get(in.GetCredentialsJson(), "account_key").String() == "" {
		return &pluginv1.ValidateCredentialsResponse{Errors: []*pluginv1.FieldError{{Field: "account_key", Code: "required", Message: "account_key is required"}}}, nil
	}
	return &pluginv1.ValidateCredentialsResponse{}, nil
}

// limitReason starts the reason of the disable a used-up account gets, and
// is what creditsUse lifts.
const limitReason = "Hub usage limit reached"

// cooldownNamespace holds the models an account may not serve for now.
const cooldownNamespace = "model_cooldown"

func cooldownKey(account int64, model string) string { return itoa(account) + "/" + model }

// ClassifyError judges by the hub's error code: the account's limit disables
// it until the limit resets, a model's limit blocks that model alone, a full
// WebSocket pool and everything else only move the request on.
func (p *Plugin) ClassifyError(ctx context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	e := gjson.GetBytes(in.GetBodyPrefix(), "error")
	out := &pluginv1.ClassifyErrorResponse{Action: pluginv1.ClassifyErrorResponse_ACTION_FAILOVER, Reason: "hub: " + e.Get("code").String()}
	now := time.Now()
	switch code := e.Get("code").String(); {
	case code == "account_quota_exhausted":
		until := now.Add(time.Hour)
		get := func(name string) string { return in.GetHeaders()[strings.ToLower(name)] }
		for _, w := range manifest.ReadQuotaHeaders(p.quota, get, now) {
			if w.Utilization >= 100 && w.ResetsAt != nil {
				until = *w.ResetsAt
			}
		}
		out.AccountEffect, out.Reason = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE, limitReason
		out.AutomaticState = &pluginv1.AccountAutomaticState{Action: pluginv1.AccountAutomaticState_ACTION_DISABLE, Reason: limitReason,
			Release: &pluginv1.AccountAutomaticState_UntilUnix{UntilUnix: until.Unix()}}
	case code == "model_quota_exhausted":
		// The meta's model is the client's; the availability check asks about
		// the one the account maps it to.
		model := in.GetMeta().GetModel()
		if to := in.GetAccount().GetProperties().GetModelMapping()[model]; to != "" {
			model = to
		}
		if m := e.Get("model").String(); m != "" {
			model = m
		}
		return out, p.host.KV().Set(ctx, cooldownNamespace, cooldownKey(in.GetAccount().GetId(), model), []byte("1"), time.Minute)
	case in.GetStatus() == http.StatusUpgradeRequired:
		out.LocalFailure = true
	case in.GetStatus() == http.StatusUnauthorized, in.GetStatus() == http.StatusTooManyRequests:
		out.AccountEffect, out.CooldownUntilUnix = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN, now.Add(time.Minute).Unix()
	}
	return out, nil
}

func (p *Plugin) CheckModelAvailability(ctx context.Context, in *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
	out := &pluginv1.CheckModelAvailabilityResponse{}
	for _, c := range in.GetCandidates() {
		r := &pluginv1.ModelAvailability{AccountId: c.GetAccountId(), Model: c.GetModel(), State: pluginv1.ModelAvailability_AVAILABLE}
		_, blocked, err := p.host.KV().Get(ctx, cooldownNamespace, cooldownKey(c.GetAccountId(), c.GetModel()))
		if err != nil {
			return nil, err
		}
		if blocked {
			r.State, r.Reason = pluginv1.ModelAvailability_UNAVAILABLE, "model_quota_exhausted"
		}
		out.Results = append(out.Results, r)
	}
	return out, nil
}

func (p *Plugin) BuildQuotaRequest(_ context.Context, in *pluginv1.BuildQuotaRequestRequest) (*pluginv1.BuildQuotaRequestResponse, error) {
	return &pluginv1.BuildQuotaRequestResponse{Url: p.settings.Load().BaseURL + "/hub/account/usage",
		Headers: accountHeaders(in.GetAccount())}, nil
}

func (p *Plugin) ParseQuotaResponse(_ context.Context, in *pluginv1.ParseQuotaResponseRequest) (*pluginv1.QuotaResult, error) {
	if in.GetStatus() != http.StatusOK {
		return &pluginv1.QuotaResult{ErrorType: pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, ErrorMessage: "the hub did not answer"}, nil
	}
	out := &pluginv1.QuotaResult{}
	for _, w := range gjson.GetBytes(in.GetBody(), "windows").Array() {
		out.Windows = append(out.Windows, &pluginv1.QuotaWindow{Key: w.Get("key").String(), Utilization: w.Get("used_percent").Float(), ResetsAtUnix: w.Get("reset_at").Int()})
	}
	return out, nil
}

var errHub = errors.New("the hub refused the request")

var (
	_ pluginsdk.Platform                  = (*Plugin)(nil)
	_ pluginsdk.UpstreamBuilder           = (*Plugin)(nil)
	_ pluginsdk.UpstreamWebSocketReporter = (*Plugin)(nil)
	_ pluginsdk.ModelAvailabilityChecker  = (*Plugin)(nil)
	_ pluginsdk.QuotaReader               = (*Plugin)(nil)
	_ pluginsdk.HTTP                      = (*Plugin)(nil)
	_ pluginsdk.Initializer               = (*Plugin)(nil)
	_ pluginsdk.Configurer                = (*Plugin)(nil)
	_ pluginsdk.SettingsValidator         = (*Plugin)(nil)
)
