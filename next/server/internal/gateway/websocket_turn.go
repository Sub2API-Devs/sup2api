package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
)

// refresh authenticates the session's API key again before a turn, so the
// turn runs under the key's present state: a key revoked, disabled or
// refused since the upgrade ends the session, new limits and quota apply at
// once. It is served by the node's authentication cache (apikey/cache.go):
// a turn costs no database read until a change of the key is announced
// (apikey:changed) or its entry expires, and the turn after that reads the
// key again. A non-zero closeCode ends the session with it; an error without one
// fails only this turn (the key store may be back for the next). No usage is
// recorded for a turn refused here, as for a request that fails to
// authenticate on HTTP.
func (s *wsSession) refresh(ctx context.Context) (e *gwError, closeCode websocket.StatusCode) {
	// The session context has no deadline; a key store that hangs must not
	// stop the session loop (pings, drain, the client closing).
	actx, cancel := context.WithTimeout(core.WithClientIP(ctx, s.ip), s.g.ws.auth)
	p, err := s.g.d.Auth.Authenticate(actx, s.key)
	cancel()
	if err != nil {
		e = fromCore(core.AsError(err), "")
		if e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden {
			return e, websocket.StatusPolicyViolation
		}
		slog.WarnContext(ctx, "gateway: websocket turn authentication failed", "request_id", s.id, "err", err)
		return e, 0
	}
	// The upstream connection belongs to an account of the group the first
	// turn ran in; a key moved to another group reconnects to be scheduled there.
	if s.up != nil && p.Group.ID != s.base.principal.Group.ID {
		return &gwError{Status: http.StatusConflict, Code: "api_key_group_changed", Type: "invalid_request_error",
			Message: "the API key moved to another group; reconnect"}, wsCloseRestart
	}
	s.base.principal = p
	return nil, 0
}

// newCall is the per-turn request: a fresh request id (the usage and ledger
// idempotency key), the upgrade request's endpoint and headers, the principal
// as refresh last saw it, and the message as the body.
func (s *wsSession) newCall(body []byte) *call {
	b := s.base
	cl := &call{g: s.g, c: b.c, gen: b.gen, ep: b.ep, plugin: b.plugin, platform: b.platform, pf: b.pf, params: b.params,
		format: b.format, rid: httpapi.NewRequestID(), clientRID: b.clientRID, start: s.g.now(), gw: b.gw, stickyCfg: b.stickyCfg,
		autoDisable: b.autoDisable, scheduling: b.scheduling, failurePolicy: b.failurePolicy, principal: b.principal, body: body, stream: true}
	cl.rec = cl.newRecord()
	cl.rec.Stream = true
	cl.firstAccount = s.owner
	return cl
}

// control writes a client message that is one of the endpoint's control
// messages (manifest controlMessages: response.interrupt, ...) to the
// session's upstream connection as it is, during a turn too, and reports
// that it did (CONTRACTS §157.6). It takes none on a bridged session or one
// without an upstream connection: those go on as any other message. A
// failed write is left to the connection's reader to report.
func (s *wsSession) control(ctx context.Context, m wsMessage) bool {
	allowed := s.base.ep.ControlMessages
	if len(allowed) == 0 || s.mode != wsNative || !utf8.Valid(m.data) || !gjson.ValidBytes(m.data) {
		return false
	}
	msg := gjson.ParseBytes(m.data)
	if !msg.IsObject() || !slices.Contains(allowed, msg.Get("type").String()) || !s.upstreamOpen() {
		return false
	}
	if err := s.up.Write(ctx, m.typ, m.data); err != nil {
		slog.InfoContext(ctx, "gateway: websocket control message not written upstream", "request_id", s.id, "err", err)
	}
	return true
}

// begin starts a turn for a message wsMessageError accepted, or answers why
// it cannot run and records that. An upstream connection that cannot take
// the turn's message is dropped; the next turn connects again.
func (s *wsSession) begin(ctx context.Context, m wsMessage) *wsTurn {
	reject := func(cl *call, e *gwError) *wsTurn {
		if cl != nil {
			cl.fail(e)
			cl.submit()
		}
		s.sendError(ctx, e)
		return nil
	}
	cl := s.newCall(m.data)
	handedOff := false // the turn, or its bridge, runs on and releases what it holds
	defer func() {
		if !handedOff {
			cl.bodyHold.release()
		}
	}()
	if e := cl.holdBody(len(m.data)); e != nil {
		return reject(cl, e)
	}
	if e := cl.checkModel(ctx); e != nil {
		return reject(cl, e)
	}
	// A native session that never opened an upstream connection (s.rt is
	// set by the first handshake) has nothing to keep: its routes are judged
	// again. So one whose first handshakes the transport bridge refused
	// locally, its native switch turned off or its helper restarting between
	// the decision and the dial (§157.5, §157.9), goes to the HTTP bridge
	// instead of staying native with no account able to dial.
	if s.mode == wsUndecided || s.mode == wsNative && s.rt == nil {
		s.mode = s.decideMode(ctx, cl)
	}
	if s.mode == wsBridged {
		handedOff = true
		s.startBridging(cl)
		return nil
	}
	p := cl.principal
	// Each turn is one request of the API key (CONTRACTS §60), capped
	// before the hooks run, as on HTTP.
	tokens := int64(0)
	if p.KeyLimits.TPM > 0 {
		tokens = cl.rateTokens(ctx)
	}
	_, releaseKey, keyHold, ke := s.g.admitKey(ctx, p, cl.rid, tokens)
	if ke != nil {
		return reject(cl, ke)
	}
	cl.keyHold = keyHold
	var releaseAccount func()
	defer func() {
		if !handedOff {
			cl.releaseHolds(ctx)
			if releaseAccount != nil {
				releaseAccount()
			}
			releaseKey()
		}
	}()
	cl.sessionFP = cl.sessionFingerprint(ctx)
	if e := cl.runHooks(ctx); e != nil {
		return reject(cl, e)
	}
	if e := cl.checkModel(ctx); e != nil {
		return reject(cl, e)
	}
	if e := cl.prepareBilling(ctx); e != nil {
		return reject(cl, e)
	}
	var e *gwError
	opensUpstream := !s.upstreamOpen() // this turn opens the upstream connection
	if opensUpstream {
		releaseAccount, e = s.connect(ctx, cl)
	} else {
		releaseAccount, e = s.reuse(ctx, cl)
	}
	if e != nil {
		releaseKey()
		return reject(cl, e)
	}
	// The turn goes to the connection's account (CONTRACTS §85). A refusal
	// takes back the binding made for the turn that opened the connection;
	// later turns have none.
	e = cl.runAttemptHooks(ctx, s.ref)
	cl.hookFieldCache = nil // no more hooks: not kept while the turn streams
	cl.finishSticky(s.present, s.ref.ID, e == nil)
	if e != nil {
		return reject(cl, e)
	}
	// Quota observations of this turn go under the connection's generation
	// only; a connection opened without one never writes any.
	cl.quotaPinned, cl.quotaPin = true, s.quotaGeneration
	t := &wsTurn{cl: cl, lease: cl.slotCtx, release: func() { releaseAccount(); releaseKey(); cl.bodyHold.release() }}
	if t.lease == nil {
		t.lease = ctx
	}
	t.usage = newUsageAcc(s.rt.usage).WithLog("request_id", cl.rid, "plugin", s.rt.binding.Plugin.Key,
		"platform", s.rt.platform, "protocol", s.rt.upstream)
	// The message the plugin relayed for this turn: the handshake's for the
	// turn that opened the connection, a fresh Execute for any other. A turn
	// it cannot be had for fails on its own.
	payload := s.opening
	s.opening = nil
	if !opensUpstream {
		_, req, _, res := s.executeTurn(ctx, cl, s.ref, s.acc, s.rt)
		if req == nil {
			return reject(cl, res.err)
		}
		payload = req.GetBody()
	}
	err := s.up.Write(ctx, websocket.MessageText, payload)
	if err != nil {
		s.finish(ctx, t, wsOutcome{status: http.StatusBadGateway, errType: errTypeUpstream, msg: "upstream write failed: " + err.Error()})
		s.sendError(ctx, &gwError{Status: http.StatusBadGateway, Code: codeUpstreamError, Message: "upstream connection failed"})
		s.dropUpstream()
		return nil
	}
	handedOff = true
	return t
}
