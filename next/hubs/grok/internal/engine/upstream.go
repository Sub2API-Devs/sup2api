package engine

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	maxErrorBody = 1 << 20
	maxJSONBody  = 256 << 20
)

// outbound is one request to xAI.
type outbound struct {
	account  *store.AccountRuntime // nil while there is no account yet; nothing is remembered then
	proxyURL string
	method   string
	target   string
	headers  grok.Headers
	body     []byte
}

// callError is a failed call: what the caller is told, what it means for the account, and the operator's detail.
type callError struct {
	*hubcore.HubError
	effect grok.Effect
	detail string
	answer *grok.Failure // the refusal, when xAI answered
}

func (e *callError) Unwrap() error { return e.HubError }

const codeProxyRequired = "proxy_required"

// checkProxy refuses a call without a proxy when the settings demand one.
func (e *Engine) checkProxy(proxyURL string) error {
	if proxyURL != "" || !e.Settings().requireProxy() {
		return nil
	}
	return proxyRequired("禁止无代理直连")
}

// CheckProxyRemoval refuses to take the proxy of an account away when the settings demand one.
func (e *Engine) CheckProxyRemoval() error {
	if !e.Settings().requireProxy() {
		return nil
	}
	return proxyRequired("禁止清除代理直连")
}

func proxyRequired(zh string) error {
	return &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Type: hubcore.TypeInvalidRequest, Code: codeProxyRequired,
		Message: "proxy is required by hub settings (require_proxy=true) / 当前 Hub 已开启强制代理（require_proxy），" + zh}
}

// send makes one request. The error is the bridge's, or that of checkProxy. Like the official client, it neither sends
// nor keeps cookies.
func (e *Engine) send(ctx context.Context, o outbound) (*http.Response, error) {
	if err := e.checkProxy(o.proxyURL); err != nil {
		return nil, err
	}
	spec := bridge.CallSpec{ProxyURL: o.proxyURL, Method: o.method, URL: o.target, HeaderPairs: o.headers, Body: o.body}
	if o.account != nil {
		spec.AccountID, spec.CookieScope = o.account.ID, cookieScopeOf(o.account)
	}
	return e.cfg.Bridge.DoHTTP(ctx, spec)
}

// call sends a request with the account's token. A rejected token is refreshed and the request sent once more. The
// response is always a 2xx; everything else comes back as a *callError, or as the context's error.
func (e *Engine) call(ctx context.Context, acc *store.AccountRuntime, build func(token string) outbound) (*http.Response, error) {
	// Before the token: a refresh that may not be sent would look like an outage of xAI.
	if err := e.checkProxy(acc.ProxyURL); err != nil {
		return nil, e.transportError(ctx, acc, err)
	}
	token, err := e.validToken(ctx, acc)
	if err != nil {
		return nil, e.tokenError(ctx, acc, err)
	}
	for attempt := 0; ; attempt++ {
		resp, err := e.send(ctx, build(token))
		if err != nil {
			return nil, e.transportError(ctx, acc, err)
		}
		if resp.StatusCode/100 == 2 {
			return resp, nil
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		_ = resp.Body.Close()
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if attempt > 0 || !grok.IsAuthFailure(resp.StatusCode, body) {
			return nil, e.refusal(acc, resp, body)
		}
		next, err := e.tokens.Recover(ctx, acc.ID, token)
		if err != nil {
			return nil, e.tokenError(ctx, acc, err)
		}
		token = next.AccessToken
	}
}

func (e *Engine) refusal(acc *store.AccountRuntime, resp *http.Response, body []byte) *callError {
	f := &grok.Failure{Status: resp.StatusCode, Header: resp.Header, Body: body, QuotaResets: quotaResets(acc), Now: e.cfg.Now()}
	hub, effect := grok.Classify(*f)
	hub.Message = e.redact(acc, hub.Message)
	return &callError{HubError: hub, effect: effect, detail: hub.Message, answer: f}
}

// quotaResets is the known end of the account's quota window, or the zero time. PeriodEnd is no substitute: rows of
// earlier versions hold the end of the month there.
func quotaResets(acc *store.AccountRuntime) time.Time {
	if acc.QuotaResetAt != nil {
		return *acc.QuotaResetAt
	}
	return time.Time{}
}

func (e *Engine) tokenError(ctx context.Context, acc *store.AccountRuntime, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if errors.Is(err, store.ErrNotFound) {
		return err
	}
	var refresh *hubcore.RefreshError
	if !errors.As(err, &refresh) {
		refresh = &hubcore.RefreshError{Kind: hubcore.RefreshTransient, AccountID: acc.ID, Message: err.Error()}
	}
	out := &callError{HubError: refresh.HubError(), effect: grok.EffectNote, detail: e.redact(acc, refresh.Message)}
	if refresh.Kind == hubcore.RefreshAuthRejected {
		out.effect = grok.EffectAuthExpired
		out.Message = out.detail
	}
	return out
}

func (e *Engine) transportError(ctx context.Context, acc *store.AccountRuntime, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	hub, effect := describeTransport(err)
	return &callError{HubError: hub, effect: effect, detail: e.redact(acc, err.Error())}
}

// describeTransport tells the Hub's own failure from one on the way to xAI. The answer leaves the address of the proxy
// out: it reaches the end user.
func describeTransport(err error) (*hubcore.HubError, grok.Effect) {
	var refused *hubcore.HubError
	if errors.As(err, &refused) { // by checkProxy; nothing was sent
		return refused, grok.EffectNone
	}
	if errors.Is(err, bridge.ErrLocalTransport) {
		return &hubcore.HubError{HTTPStatus: http.StatusServiceUnavailable, Type: hubcore.TypeServer, Code: hubcore.CodeLocalBridgeUnavailable,
			Message: "The Hub's transport is restarting / Hub 传输进程正在恢复，请稍后重试"}, grok.EffectNone
	}
	if bridge.IsProxyFailure(err, grok.CLIProxyHost) {
		return grok.ProxyError(""), grok.EffectNote
	}
	return &hubcore.HubError{HTTPStatus: http.StatusBadGateway, Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamBadGateway,
		Message: "The connection to xAI broke / 与 xAI 的连接中断"}, grok.EffectNote
}

var redactor = hubcore.NewRedactor(identity.GrokIdentity.SecretPrefixes(), identity.GrokIdentity.BridgeTokenEnv)

// redact removes the account's secrets, and whatever else looks like one, from a text.
func (e *Engine) redact(acc *store.AccountRuntime, text string) string {
	if acc == nil {
		return redactor.Redact(text)
	}
	text = hubcore.RedactSecrets(text, acc.Tokens.AccessToken, acc.Tokens.RefreshToken, acc.Tokens.IDToken, acc.ProxyURL)
	return redactor.Redact(hubcore.ScrubURLCredentials(text, acc.ProxyURL))
}
