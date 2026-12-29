package engine

import (
	"bufio"
	"compress/flate"
	"compress/zlib"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/session"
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

// send makes one request. The error is the bridge's.
func (e *Engine) send(ctx context.Context, o outbound) (*http.Response, error) {
	target, err := url.Parse(o.target)
	if err != nil {
		return nil, err
	}
	spec := bridge.CallSpec{ProxyURL: o.proxyURL, Method: o.method, URL: o.target, HeaderPairs: o.headers, Body: o.body}
	keepCookies := o.account != nil && e.cfg.Endpoints.KeepsCookies(target)
	var jar session.CookieScope
	if o.account != nil {
		spec.AccountID, spec.CookieScope = o.account.ID, cookieScopeOf(o.account)
	}
	if keepCookies {
		jar = session.CookieScope{AccountID: o.account.ID, ProxyURL: o.proxyURL, UserID: o.account.UserID, Host: target.Host}
		if cookies := e.sessions.CookieHeader(ctx, jar); cookies != "" {
			spec.HeaderPairs = append(o.headers[:len(o.headers):len(o.headers)], [2]string{"cookie", cookies})
		}
	}
	resp, err := e.cfg.Bridge.DoHTTP(ctx, spec)
	if err != nil {
		return nil, err
	}
	if keepCookies {
		e.whileCurrent(o.account, func() { err = e.sessions.RecordCookies(ctx, jar, resp.Header) })
		if err != nil {
			e.log.Warn("grok-hub: save cookies", "account_id", o.account.ID, "error", err.Error())
		}
	}
	decodeDeflate(resp)
	return resp, nil
}

// call sends a request with the account's token. A rejected token is refreshed and the request sent once more. The
// response is always a 2xx; everything else comes back as a *callError, or as the context's error.
func (e *Engine) call(ctx context.Context, acc *store.AccountRuntime, build func(token string) outbound) (*http.Response, error) {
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

// quotaResets is the later of the known ends of the account's quota window and billing period.
func quotaResets(acc *store.AccountRuntime) time.Time {
	var out time.Time
	for _, t := range []*time.Time{acc.QuotaResetAt, acc.PeriodEnd} {
		if t != nil && t.After(out) {
			out = *t
		}
	}
	return out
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
	if errors.Is(err, bridge.ErrLocalTransport) {
		return &hubcore.HubError{HTTPStatus: http.StatusServiceUnavailable, Type: hubcore.TypeServer, Code: hubcore.CodeLocalBridgeUnavailable,
			Message: "The Hub's transport is restarting / Hub 传输进程正在恢复，请稍后重试"}, grok.EffectNone
	}
	// The host name of the CLI's backend is not a hint at a proxy.
	text := strings.ReplaceAll(strings.ToLower(err.Error()), grok.CLIProxyHost, "")
	for _, sign := range []string{"connect failed:", "proxy", "socks", "restricted_network"} {
		if strings.Contains(text, sign) {
			return grok.ProxyError(""), grok.EffectNote
		}
	}
	return &hubcore.HubError{HTTPStatus: http.StatusBadGateway, Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamBadGateway,
		Message: "The connection to xAI broke / 与 xAI 的连接中断"}, grok.EffectNote
}

// redact removes the account's secrets from a text.
func (e *Engine) redact(acc *store.AccountRuntime, text string) string {
	if acc == nil {
		return text
	}
	text = hubcore.RedactSecrets(text, acc.Tokens.AccessToken, acc.Tokens.RefreshToken, acc.Tokens.IDToken, acc.ProxyURL)
	return hubcore.ScrubURLCredentials(text, acc.ProxyURL)
}

// decodeDeflate undoes the one encoding the bridge client leaves alone. Servers send it with or without a zlib header.
func decodeDeflate(resp *http.Response) {
	if !strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "deflate") {
		return
	}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	resp.Body = &deflateBody{src: resp.Body}
}

// deflateBody picks the decoder at the first read: before that a stream may not have sent anything yet.
type deflateBody struct {
	src io.ReadCloser
	dec io.Reader
}

func (b *deflateBody) Read(p []byte) (int, error) {
	if b.dec == nil {
		r := bufio.NewReader(b.src)
		head, err := r.Peek(2)
		if len(head) == 0 {
			return 0, err
		}
		if len(head) == 2 && head[0]&0x0f == 8 && (uint(head[0])<<8|uint(head[1]))%31 == 0 {
			if b.dec, err = zlib.NewReader(r); err != nil {
				return 0, err
			}
		} else {
			b.dec = flate.NewReader(r)
		}
	}
	return b.dec.Read(p)
}

func (b *deflateBody) Close() error { return b.src.Close() }
