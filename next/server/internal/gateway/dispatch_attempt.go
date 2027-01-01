package gateway

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// attempt runs one upstream attempt on account ref.
func (c *call) attempt(ctx context.Context, ref *core.AccountRef, n int) attemptResult {
	unavailable := func(msg string, err error) attemptResult {
		slog.WarnContext(ctx, "gateway: account unavailable", "account", ref.ID, "reason", msg, "err", err)
		return attemptResult{kind: attemptFailover,
			err: fromCore(core.ErrNoAvailableAccount.WithCause(err), errTypeNoAccount)}
	}
	acc, err := c.g.d.Accounts.Load(ctx, ref.ID)
	if err != nil {
		return unavailable("load account", err)
	}
	if c.failurePolicy != nil && proxyIdentity(acc.ProxyID) != proxyIdentity(ref.ProxyID) {
		return attemptResult{kind: attemptReturn, err: fromCore(core.ErrUnavailable.WithMessage("account proxy changed during selection"), errTypeInternal)}
	}
	rt := c.route(ref)
	if rt == nil || rt.binding.Client == nil {
		return unavailable("account type not enabled", errors.New(ref.PluginKey+"/"+ref.Type))
	}
	c.env = c.environment(&acc.AccountRef)
	id := acc.ID
	c.rec.AccountID = &id
	c.rec.PluginKey, c.rec.PluginVersion = rt.binding.Plugin.Key, rt.binding.Plugin.Version
	c.rec.AccountType = rt.binding.Type.ID
	c.rec.UpstreamProtocol = rt.upstream
	c.rec.UsageSemantics = rt.usage.Semantics
	if c.rec.UsageSemantics == "" {
		c.rec.UsageSemantics = "exclusive"
	}
	c.serveRoute(rt, ref)
	if rt.local {
		return c.countLocally(ctx)
	}
	// The request was converted for the route when the account was picked;
	// the body is final by then, so this only reads that result.
	upBody := c.bodyFor(ctx, rt)
	if rt.conv != nil {
		switch {
		case rt.countFallback && ref.ProtocolRules.Closed(rt.upstream):
			return c.countFallback(ctx, rt, ref, "upstream count disabled")
		case rt.countFallback && !c.convertsFor(ctx, rt, ref):
			return c.countFallback(ctx, rt, ref, "request conversion refused")
		case !c.prepareRoute(ctx, rt, ref):
			return unavailable("request conversion failed", rt.prepared.err)
		}
		upBody = rt.body
	}
	upBody, upModel, failure := c.upstreamBody(ctx, acc, ref, rt, upBody, n)
	if failure != nil {
		return *failure
	}
	if failure := c.guardAvailability(ctx, ref); failure != nil {
		return attemptResult{kind: attemptFailover, err: failure}
	}
	res := c.execute(ctx, rt, acc, upBody, upModel, n)
	if rt.countFallback && (res.kind == attemptFailover || res.kind == attemptReturn) && !c.responseWritten() {
		return c.countFallback(ctx, rt, ref, "upstream count failed")
	}
	return res
}

// countFallback answers a count_tokens request on a converted route with
// the local estimate (typeRoute.countFallback): the request did not
// convert, its losses were refused, or the upstream count failed. The
// client gets the estimate, not an error; the record names the local route.
func (c *call) countFallback(ctx context.Context, rt *typeRoute, ref *core.AccountRef, why string) attemptResult {
	slog.InfoContext(ctx, "gateway: count_tokens answered by the local estimate", "from", c.ep.Protocol, "to", rt.upstream,
		"account", ref.ID, "reason", why, "detail", c.rec.ErrorMessage)
	local := c.localFallback(rt)
	c.serveRoute(local, ref)
	c.rec.UpstreamProtocol = upstreamLocal
	return c.countLocally(ctx)
}

// responseWritten reports whether anything of the response reached the
// client's writer.
func (c *call) responseWritten() bool {
	return c.c != nil && c.c.Writer.Written()
}

// upstreamBody is body as the plugin receives it for attempt n on ref
// (design §4.5): the account's model mapping (CONTRACTS §18; billing and
// hooks saw the client model), the referenced models' mapping, stream: true
// for an upstream that only streams (§83), then the built-in override
// (claude_max_tokens, §84.1) and the account's parameter override (§84),
// which also decide the headers (param_override.go). A body the overrides
// changed gets the forced stream again.
// It returns the body and the model it goes upstream with, or the
// attempt's end.
func (c *call) upstreamBody(ctx context.Context, acc *core.Account, ref *core.AccountRef, rt *typeRoute, body []byte, n int) ([]byte, string, *attemptResult) {
	if c.multipartBody {
		return c.upstreamForm(ctx, acc, ref, rt, body, n)
	}
	var err error
	upModel := ref.MapModel(c.model)
	if upModel != c.model {
		if rt.modelPath != "" && gjson.GetBytes(body, rt.modelPath).Exists() {
			if body, err = sjson.SetBytes(body, rt.modelPath, upModel); err != nil {
				return nil, "", &attemptResult{kind: attemptFailover, err: fromCore(core.ErrInternal.WithCause(err), errTypeInternal)}
			}
		}
		c.rec.UpstreamModel = upModel
	}
	if body, err = c.mapReferencedModels(body, ref, rt); err != nil {
		return nil, "", &attemptResult{kind: attemptFailover, err: invalidModelReference(err.Error())}
	}
	if body, err = c.forceStream(rt, body); err != nil {
		return nil, "", &attemptResult{kind: attemptFailover, err: fromCore(core.ErrInternal.WithCause(err), errTypeInternal)}
	}
	rewritten, upModel, failure := c.rewriteBody(ctx, acc, rt, body, upModel, n)
	if failure != nil {
		return nil, "", failure
	}
	if bytes.Equal(rewritten, body) {
		return body, upModel, nil
	}
	// An override may not undo the forced stream; set it again on what the
	// overrides made of the body.
	if rewritten, err = c.forceStream(rt, rewritten); err != nil {
		return nil, "", &attemptResult{kind: attemptFailover, err: fromCore(core.ErrInternal.WithCause(err), errTypeInternal)}
	}
	return rewritten, upModel, nil
}

// upstreamForm is upstreamBody for a multipart form: the body goes on as it
// is, and what would be written into it reaches the plugin in the call (the
// mapped model in meta.model). The account's overrides still decide the
// headers; their operations on the body find an empty one and change nothing.
func (c *call) upstreamForm(ctx context.Context, acc *core.Account, ref *core.AccountRef, rt *typeRoute, form []byte, n int) ([]byte, string, *attemptResult) {
	upModel := ref.MapModel(c.model)
	if upModel != c.model {
		c.rec.UpstreamModel = upModel
	}
	c.upstreamPrimaryModel, c.upstreamRefs = upModel, nil
	if _, _, failure := c.rewriteBody(ctx, acc, rt, []byte("{}"), upModel, n); failure != nil {
		return nil, "", failure
	}
	// An operation that set a model set it in the discarded body.
	c.paramOverride.model = ""
	return form, upModel, nil
}

// forceStream sets stream: true on body for an upstream that only streams
// (forcesStream); any other body is returned as it is.
func (c *call) forceStream(rt *typeRoute, body []byte) ([]byte, error) {
	if !c.forcesStream(rt) {
		return body, nil
	}
	return forceStreamPath(body, rt.streamPath)
}

// layerHeaders writes the headers of a plugin's relay onto h in the layers
// of CONTRACTS §112.4, each over the one before: the plugin's default
// headers, then operator (the operator's layers), then its authoritative
// headers, where an empty value removes the header so that it is not sent
// at all (§112.17). Names owned reports are left to the transport (nil:
// none). The transport's own headers, Host among them, never get here: the
// runtime refuses a relay naming them, so a request always goes to, and
// names, the host of its checked URL.
func layerHeaders(h http.Header, req *pluginv1.UpstreamRequest, operator func(http.Header), owned func(name string) bool) {
	for k, v := range req.GetDefaultHeaders() {
		if owned == nil || !owned(k) {
			h.Set(k, v)
		}
	}
	operator(h)
	for k, v := range req.GetHeaders() {
		switch {
		case owned != nil && owned(k):
		case v == "":
			h.Del(k)
		default:
			h.Set(k, v)
		}
	}
}

// passthroughHeaders fills in the client headers the account's passthrough
// (CONTRACTS §81), the passthrough keys of its header override (§108) and
// the matched sticky rule on a native route (§5.6; the built-in Claude Code
// rule forwards the session and sub-agent headers, suppressed when a protocol
// converter translates the request onto another protocol) forward, where h has
// none yet.
func (c *call) passthroughHeaders(ctx context.Context, h http.Header, acc *core.Account, rt *typeRoute) {
	if c.c == nil || c.c.Request == nil {
		return
	}
	var accID int64
	var rules [][]string
	if acc != nil {
		accID = acc.ID
		rules = append(rules, acc.HeaderPassthrough, acc.HeaderOverride.Passthrough())
	}
	if c.sticky != nil && (rt == nil || (!rt.cross && rt.conv == nil)) {
		rules = append(rules, c.sticky.rule.PassHeaders)
	}
	for _, r := range rules {
		for k, vs := range core.PassthroughHeaders(r, c.c.Request.Header) {
			if !c.allowPassthroughBoundHeader(ctx, rt, accID, k, vs) {
				continue
			}
			if _, set := h[k]; !set {
				h[k] = vs
			}
		}
	}
}

// upstreamRequest is the plugin's relay as it goes upstream, the body its
// bytes as they are. Headers in layers (CONTRACTS §86.5, layerHeaders):
// the plugin's default headers; the client headers passed through, which
// only fill what is unset; the account's header override (§108) and
// parameter override (§84), which may replace or remove; the plugin's
// authoritative headers, which always win (an empty one removes); then a
// Content-Type when none.
func (c *call) upstreamRequest(ctx context.Context, req *pluginv1.UpstreamRequest, target *url.URL, acc *core.Account, rt *typeRoute) (*http.Request, error) {
	method := cmp.Or(strings.ToUpper(req.GetMethod()), http.MethodPost)
	var body io.Reader
	if method != http.MethodGet && method != http.MethodHead {
		body = bytes.NewReader(req.GetBody())
	}
	r, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, err
	}
	layerHeaders(r.Header, req, func(h http.Header) {
		if c.multipartBody && bytes.Equal(req.GetBody(), c.body) {
			// A form the plugin left alone is only readable by the boundary
			// it came with, whatever type the plugin gives bodies by default.
			h.Set("Content-Type", c.c.GetHeader("Content-Type"))
		}
		c.passthroughHeaders(ctx, h, acc, rt)
		c.paramOverride.headers.Apply(h)
	}, nil)
	if r.Header.Get("Content-Type") == "" && body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	return r, nil
}
