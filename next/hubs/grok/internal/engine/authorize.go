package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	flowPKCE           = "grok_pkce"
	flowDevice         = "grok_device"
	pkceSessionTTL     = 30 * time.Minute
	billingAfterLogin  = 10 * time.Second
	codeSessionExpired = "session_expired"
)

// FlowError is a refused management request.
type FlowError struct {
	Status  int
	Code    string
	Message string
}

func (e *FlowError) Error() string { return e.Code + ": " + e.Message }

func flowError(status int, code, msg string) error {
	return &FlowError{Status: status, Code: code, Message: msg}
}

// AccountOptions are the account fields every authorization accepts. What a later step of a flow leaves empty comes
// from its first step.
type AccountOptions struct {
	AccountID           int64  `json:"account_id,omitempty"` // authorizes this account again
	Name                string `json:"name,omitempty"`
	ProxyURL            string `json:"proxy_url,omitempty"`
	ClearProxy          bool   `json:"clear_proxy,omitempty"`
	AgentID             string `json:"agent_id,omitempty"`
	BaseURL             string `json:"base_url,omitempty"`
	ClientVersion       string `json:"client_version,omitempty"`
	ClientIdentifier    string `json:"client_identifier,omitempty"`
	UserAgent           string `json:"user_agent,omitempty"`
	ClearClientIdentity bool   `json:"clear_client_identity,omitempty"`
	UpsertByIdentity    bool   `json:"upsert_by_identity,omitempty"`
}

func (o AccountOptions) over(first AccountOptions) AccountOptions {
	return AccountOptions{
		AccountID:           cmp.Or(o.AccountID, first.AccountID),
		Name:                cmp.Or(o.Name, first.Name),
		ProxyURL:            cmp.Or(o.ProxyURL, first.ProxyURL),
		ClearProxy:          o.ClearProxy || (first.ClearProxy && o.ProxyURL == ""),
		AgentID:             cmp.Or(o.AgentID, first.AgentID),
		BaseURL:             cmp.Or(o.BaseURL, first.BaseURL),
		ClientVersion:       cmp.Or(o.ClientVersion, first.ClientVersion),
		ClientIdentifier:    cmp.Or(o.ClientIdentifier, first.ClientIdentifier),
		UserAgent:           cmp.Or(o.UserAgent, first.UserAgent),
		ClearClientIdentity: o.ClearClientIdentity || first.ClearClientIdentity,
		UpsertByIdentity:    o.UpsertByIdentity || first.UpsertByIdentity,
	}
}

func (o AccountOptions) overrides() store.ClientOverrides {
	return store.ClientOverrides{AgentID: o.AgentID, BaseURL: o.BaseURL, ClientVersion: o.ClientVersion, ClientIdentifier: o.ClientIdentifier, UserAgent: o.UserAgent}
}

// NormalizeClientFields validates the client settings of an account in place.
func (e *Engine) NormalizeClientFields(o *store.ClientOverrides) error {
	for _, field := range []*string{&o.AgentID, &o.ClientVersion, &o.ClientIdentifier, &o.UserAgent} {
		*field = strings.TrimSpace(*field)
	}
	if o.AgentID = strings.ToLower(o.AgentID); o.AgentID != "" {
		if _, version, ok := hubcore.ParseUUIDBytes(o.AgentID); !ok || version != 4 {
			return flowError(http.StatusBadRequest, "invalid_agent_id", "agent_id must be a UUID v4 / agent_id 必须是有效的 UUID v4")
		}
	}
	if !(grok.ClientIdentity{Version: o.ClientVersion, Identifier: o.ClientIdentifier, UserAgent: o.UserAgent}).Valid() {
		return flowError(http.StatusBadRequest, "invalid_header_value", "client fields must not contain control characters / 客户端字段不能包含控制字符")
	}
	base, err := e.cfg.Endpoints.NormalizeBaseURL(o.BaseURL)
	if err != nil {
		return flowError(http.StatusBadRequest, "invalid_base_url", err.Error())
	}
	o.BaseURL = base
	return nil
}

// exit is how an authorization reaches xAI: like the account it is for, when there is one.
type exit struct {
	proxyURL string
	client   grok.ClientIdentity
}

func (e *Engine) exitFor(ctx context.Context, o AccountOptions) (exit, error) {
	proxyURL := ""
	if !o.ClearProxy && o.ProxyURL != "" {
		norm, _, err := crypto.ValidateAndMaskProxyURL(o.ProxyURL)
		if err != nil {
			return exit{}, flowError(http.StatusBadRequest, "invalid_proxy_url", err.Error())
		}
		proxyURL = norm
	}
	own := o.overrides()
	if o.AccountID > 0 {
		acc, err := e.cfg.Store.GetAccountRuntime(ctx, o.AccountID)
		if err != nil {
			return exit{}, err
		}
		if proxyURL == "" && !o.ClearProxy {
			proxyURL = acc.ProxyURL
		}
		if !o.ClearClientIdentity {
			own.ClientVersion = cmp.Or(own.ClientVersion, acc.ClientVersion)
			own.ClientIdentifier = cmp.Or(own.ClientIdentifier, acc.ClientIdentifier)
			own.UserAgent = cmp.Or(own.UserAgent, acc.UserAgent)
		}
	}
	return exit{proxyURL: proxyURL, client: e.clientOf(own)}, nil
}

// authPost sends a form of an authorization flow. Nothing of it is remembered.
func (e *Engine) authPost(ctx context.Context, x exit, path string, headers grok.Headers, form url.Values) (int, []byte, error) {
	status, body, err := e.postForm(ctx, nil, x.proxyURL, path, headers, form)
	if err != nil {
		return 0, nil, e.unreachable(ctx, x, err)
	}
	return status, body, nil
}

func (e *Engine) unreachable(ctx context.Context, x exit, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	e.log.Warn("grok-hub: authorization request failed", "error", hubcore.ScrubURLCredentials(hubcore.RedactSecrets(err.Error(), x.proxyURL), x.proxyURL))
	hub, _ := describeTransport(err)
	return hub
}

// saveFlow and loadFlow keep the state of a flow in Valkey, encrypted: it holds the proxy and the code verifier.
func (e *Engine) saveFlow(ctx context.Context, flow, id string, state any, ttl time.Duration) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	sealed, err := e.cfg.Store.OAuthSessions().Seal(flow, id, raw)
	if err != nil {
		return err
	}
	return e.cfg.Valkey.SaveOAuthSession(ctx, flow, id, sealed, ttl)
}

func (e *Engine) loadFlow(ctx context.Context, flow, id string, state any) error {
	expired := flowError(http.StatusBadRequest, codeSessionExpired, "The authorization expired; start again / 授权会话已过期，请重新发起")
	if id == "" {
		return flowError(http.StatusBadRequest, "missing_session_id", "session_id is required / 缺少 session_id")
	}
	sealed, err := e.cfg.Valkey.GetOAuthSession(ctx, flow, id)
	if errors.Is(err, valkey.ErrNotFound) {
		return expired
	}
	if err != nil {
		return err
	}
	raw, err := e.cfg.Store.OAuthSessions().Unseal(flow, id, sealed)
	if err != nil || json.Unmarshal(raw, state) != nil {
		return expired
	}
	return nil
}

func (e *Engine) dropFlow(ctx context.Context, flow, id string) {
	_ = e.cfg.Valkey.DeleteOAuthSession(ctx, flow, id)
}

type pkceState struct {
	Authorization grok.Authorization `json:"authorization"`
	Options       AccountOptions     `json:"options"`
}

// PKCEStart is a browser authorization to finish with ExchangePKCE.
type PKCEStart struct {
	SessionID    string `json:"session_id"`
	AuthorizeURL string `json:"authorize_url"`
	RedirectURI  string `json:"redirect_uri"`
	ExpiresIn    int    `json:"expires_in"`
}

// StartPKCE starts a browser authorization.
func (e *Engine) StartPKCE(ctx context.Context, o AccountOptions, redirectURI string, team bool) (*PKCEStart, error) {
	if redirectURI = strings.TrimSpace(redirectURI); redirectURI != "" && !grok.ValidRedirectURI(redirectURI) {
		return nil, flowError(http.StatusBadRequest, "invalid_redirect_uri", "redirect_uri must be an http://127.0.0.1 or http://localhost URL / redirect_uri 必须是本机回环地址")
	}
	auth, page := e.cfg.Endpoints.NewAuthorization(redirectURI, team)
	id := oauthutil.RandomToken(24)
	if err := e.saveFlow(ctx, flowPKCE, id, pkceState{Authorization: auth, Options: o}, pkceSessionTTL); err != nil {
		return nil, err
	}
	return &PKCEStart{SessionID: id, AuthorizeURL: page, RedirectURI: auth.RedirectURI, ExpiresIn: int(pkceSessionTTL / time.Second)}, nil
}

// ExchangePKCE finishes a browser authorization with the URL the browser ended up at.
func (e *Engine) ExchangePKCE(ctx context.Context, sessionID, callbackURL string, o AccountOptions) (*store.UpsertResult, error) {
	var state pkceState
	if err := e.loadFlow(ctx, flowPKCE, sessionID, &state); err != nil {
		return nil, err
	}
	cb, err := grok.ParseCallback(callbackURL)
	if err != nil {
		return nil, flowError(http.StatusBadRequest, "invalid_callback_url", "The callback URL cannot be read / 回调地址无效")
	}
	if cb.State == "" || cb.State != state.Authorization.State {
		return nil, flowError(http.StatusBadRequest, "state_mismatch", "The callback belongs to another authorization; paste the whole URL / 回调与本次授权不匹配，请粘贴完整的回调地址")
	}
	if cb.Error != "" {
		e.dropFlow(ctx, flowPKCE, sessionID)
		return nil, flowError(http.StatusBadRequest, "oauth_denied", "xAI did not authorize the login / xAI 未授权: "+strings.TrimSpace(cb.Error+" "+cb.ErrorDescription))
	}
	if cb.Code == "" {
		return nil, flowError(http.StatusBadRequest, "missing_code", "The callback URL has no code / 回调地址缺少授权码")
	}
	o = o.over(state.Options)
	x, err := e.exitFor(ctx, o)
	if err != nil {
		return nil, err
	}
	status, body, err := e.authPost(ctx, x, "/oauth2/token", grok.TokenHeaders(x.client), state.Authorization.CodeForm(cb.Code))
	if err != nil {
		return nil, err
	}
	if status/100 != 2 {
		return nil, tokenRefused(status, body)
	}
	e.dropFlow(ctx, flowPKCE, sessionID)
	return e.finishLogin(ctx, body, grok.AuthTypeOAuth, o)
}

func tokenRefused(status int, body []byte) error {
	return flowError(http.StatusBadGateway, "token_exchange_failed", "xAI issued no token / xAI 未签发令牌: "+grok.DescribeOAuthError(status, body))
}

func (e *Engine) finishLogin(ctx context.Context, tokenAnswer []byte, authType string, o AccountOptions) (*store.UpsertResult, error) {
	t, err := grok.ParseTokenAnswer(tokenAnswer, e.cfg.Now())
	if err != nil {
		return nil, flowError(http.StatusBadGateway, "invalid_token_response", err.Error()+" / 令牌响应无效")
	}
	return e.SaveLogin(ctx, t, authType, o)
}

// SaveLogin stores a login as a new account or on an existing one, then asks for its usage once. A failure of that
// query does not matter: the login itself worked.
func (e *Engine) SaveLogin(ctx context.Context, t grok.TokenSet, authType string, o AccountOptions) (*store.UpsertResult, error) {
	return e.saveLogin(ctx, t, authType, o, false)
}

// ImportLogin is SaveLogin for tokens that were in use elsewhere. Importing the same ones again, with
// o.UpsertByIdentity, leaves the tokens the account has since then alone.
func (e *Engine) ImportLogin(ctx context.Context, t grok.TokenSet, authType string, o AccountOptions) (*store.UpsertResult, error) {
	return e.saveLogin(ctx, t, authType, o, true)
}

func (e *Engine) saveLogin(ctx context.Context, t grok.TokenSet, authType string, o AccountOptions, imported bool) (*store.UpsertResult, error) {
	res, err := e.cfg.Store.UpsertAccount(ctx, store.UpsertInput{
		AccountID: o.AccountID, UpsertByIdentity: o.UpsertByIdentity, IsImport: imported, Name: o.Name, AuthType: authType,
		Email: t.Identity.Email, Profile: profileOf(t.Identity),
		Tokens: store.Tokens{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, IDToken: t.IDToken, ExpiresAt: t.ExpiresAt},
		Client: o.overrides(), ClearClientIdentity: o.ClearClientIdentity, ProxyURL: o.ProxyURL, ClearProxy: o.ClearProxy,
	})
	if err != nil {
		return nil, err
	}
	id := res.Account.ID
	e.AccountChanged(ctx, id, res.SessionReset)
	if res.KeptExistingTokens {
		return res, nil // nothing new to ask xAI about
	}

	billingCtx, cancel := context.WithTimeout(ctx, billingAfterLogin)
	defer cancel()
	acc, err := e.LoadAccount(ctx, id)
	if err != nil {
		return nil, err
	}
	if _, err := e.QueryBilling(billingCtx, acc); err != nil {
		e.log.Info("grok-hub: first usage query failed", "account_id", id, "error", err.Error())
	}
	view, err := e.cfg.Store.GetAccountView(ctx, id)
	if err != nil {
		return nil, err
	}
	res.Account = *view
	return res, nil
}
