package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/observation"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
)

// connect is the first turn: schedule like an HTTP request (candidates,
// sticky binding, rankers, rate limits, account slots) and open the upstream
// WebSocket, failing over on handshake errors the plugin classifies so. The
// sticky state of a turn that got its connection is the caller's to finish.
func (s *wsSession) connect(ctx context.Context, cl *call) (func(), *gwError) {
	cl.planRoutes()
	// The types serving the turns over HTTP are the bridge's (decideMode).
	cl.keepRoutes(func(rt *typeRoute) bool { return !bridgedRoute(rt) })
	if len(cl.routeKeys) == 0 {
		return nil, errEndpointNotServed
	}
	// The session's context outlives the client; the sticky read must not.
	if e := cl.loadPool(ctx, s.present, core.ConnectionSession); e != nil {
		return nil, unlessLeft(s.present, e)
	}
	excluded := map[int64]bool{}
	var last *gwError
	var pendingRelease func()
	defer func() {
		if pendingRelease != nil {
			pendingRelease()
		}
	}()
	for cl.rec.Attempts < cl.attemptLimit() {
		ref, release, busy, gwe := cl.pickAttempt(ctx, excluded)
		if gwe != nil {
			return nil, unlessLeft(s.present, gwe)
		}
		if ref == nil {
			if cl.leaveRetry(ctx, cl.rec.Attempts, excluded) {
				continue
			}
			cl.endFailurePolicy("no_eligible_account")
			if s.present.Err() != nil {
				last = canceledErr()
			} else if last == nil {
				last = cl.noAccountErr(busy)
			}
			break
		}
		pendingRelease = release
		cl.accountPicked(ref.ID)
		cl.rec.Attempts++
		stickyAttempt := cl.stickyAttempt(ref.ID)
		cl.startObservationAttempt(ref)
		cl.beginFailureAttempt(ref)
		begun := cl.g.now()
		cl.rec.ErrorMessage = "" // each attempt states its own failure (noteAttempt)
		res := cl.recovering(s.present, func() attemptResult { return s.dial(ctx, cl, ref) })
		cl.noteAttempt(ref.ID, res.err, begun)
		if res.kind == attemptDone {
			s.ref, s.owner = ref, cl.firstAccount
			s.routes = cl.routes
			s.session = cl.session
			s.quotaGeneration = cl.availability[ref.ID].generation()
			pendingRelease = nil
			return release, nil
		}
		release()
		res = cl.planFailure(ctx, ref, res, cl.rec.Attempts, excluded)
		cl.observeAttemptResult(ref, res)
		cl.releaseAccountHold(ctx)
		switch res.kind {
		case attemptFailover:
			last = res.err
			if cl.failOver(ctx, ref, res, excluded, stickyAttempt) {
				cl.finishSticky(s.present, ref.ID, false)
				return nil, last
			}
		default:
			cl.finishSticky(s.present, ref.ID, false)
			return nil, res.err
		}
	}
	cl.finishSticky(s.present, 0, false)
	return nil, finalError(last)
}

// dial asks the account type's plugin for the upstream handshake and opens
// it through the account's proxy.
func (s *wsSession) dial(ctx context.Context, cl *call, ref *core.AccountRef) attemptResult {
	unavailable := func(msg string, err error) attemptResult {
		slog.WarnContext(ctx, "gateway: websocket account unavailable", "account", ref.ID, "reason", msg, "err", err)
		return attemptResult{kind: attemptFailover, err: fromCore(core.ErrNoAvailableAccount.WithCause(err), errTypeNoAccount)}
	}
	acc, err := s.g.d.Accounts.Load(ctx, ref.ID)
	if err != nil {
		return unavailable("load account", err)
	}
	rt := cl.route(ref)
	if rt == nil || rt.binding.Client == nil {
		return unavailable("account type not enabled", errors.New(ref.PluginKey+"/"+ref.Type))
	}
	s.recordAccount(cl, acc.ID, rt)
	cl.env = cl.environment(&acc.AccountRef)
	x, req, target, res := s.executeTurn(ctx, cl, ref, acc, rt)
	if req == nil {
		return res
	}
	client, pacct := x.egress.Client, x.acct
	// The handshake's headers in the layers of an HTTP request
	// (layerHeaders) without the passthrough: the plugin's defaults, the
	// account's header override (§108) and parameter override, the plugin's
	// authoritative headers. The handshake ends with the client leaving
	// (present) and has no deadline of its own; its dial context is released
	// once it is done, so the connection itself lives as long as the session.
	header := http.Header{}
	layerHeaders(header, req, cl.paramOverride.headers.Apply, handshakeOwned)
	dctx, dcancel := context.WithCancel(s.present)
	up, resp, err := websocket.Dial(dctx, target.String(), &websocket.DialOptions{HTTPClient: execfetch.NoRedirects(client), HTTPHeader: header,
		CompressionMode: websocket.CompressionContextTakeover})
	dcancel()
	if resp != nil {
		s.g.observeQuota(rt, acc.ID, resp.StatusCode, resp.Header)
		s.g.recordBoundHeaders(ctx, rt, acc.ID, resp.Header)
	}
	if err != nil {
		if s.present.Err() != nil {
			return attemptResult{kind: attemptCanceled, err: canceledErr()}
		}
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			// The rejection is the upstream's answer; an accepted
			// handshake leaves it to the turn's first message.
			started := *cl.rec
			started.StatusCode = resp.StatusCode
			cl.observeRequest(observation.ResponseStarted, &started)
			var raw []byte
			if resp.Body != nil {
				raw, _ = io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
			}
			return cl.classify(ctx, rt, pacct, resp.StatusCode, resp.Header, raw, "")
		}
		if errors.Is(err, core.ErrUpstreamTransportLocal) {
			// The transport bridge's own limits or switch, not the
			// account: another account, nothing cooled down (§157.9).
			return localTransportFailure(ctx, cl, ref.ID, err)
		}
		return cl.classify(ctx, rt, pacct, 0, nil, nil, err.Error())
	}
	up.SetReadLimit(-1) // an upstream message of any size (the library's default is 32 KiB)
	s.up, s.acc, s.rt, s.pacct = up, acc, rt, pacct
	s.opening = req.GetBody()
	s.watchUpstream(ctx, up)
	return attemptResult{kind: attemptDone}
}

// executeTurn asks the session's plugin for the turn of cl on ref: the
// message after the rewrites of an HTTP body (upstreamBody), the
// availability guard, then Execute. It returns the execution, whose egress
// the handshake goes out by, and the relay with the address check accepted
// for it (the handshake's, on the turn opening the connection), or, without
// one, the result saying why. It is always Execute, never ExecuteStream: a
// turn's answer is the upstream's frames, relayed (call.answersByPlugin).
func (s *wsSession) executeTurn(ctx context.Context, cl *call, ref *core.AccountRef, acc *core.Account, rt *typeRoute) (*execution, *pluginv1.UpstreamRequest, *url.URL, attemptResult) {
	n := max(0, cl.rec.Attempts-1)
	body, upModel, failure := cl.upstreamBody(ctx, acc, ref, rt, cl.body, n)
	if failure != nil {
		return nil, nil, nil, *failure
	}
	if e := cl.guardAvailability(ctx, ref); e != nil {
		return nil, nil, nil, attemptResult{kind: attemptFailover, err: e}
	}
	x, failed := cl.newExecution(ctx, rt, acc, body)
	if failed != nil {
		return nil, nil, nil, *failed
	}
	x.turn, x.opens = true, s.up == nil
	if !x.opens {
		// The turn's frame goes out over the session's connection: the
		// plugin is shown the account as it was handed when that opened,
		// with the proxy the connection goes through. The turn's fetches
		// still take the account's egress as it stands now (§123).
		x.acct = s.pacct
	}
	res, err := x.run(ctx, upModel, n)
	if err != nil || res.Relay == nil {
		return x, nil, nil, x.unrelayed(ctx, res, err)
	}
	target, refused := x.targetOf(ctx, res.Relay)
	if refused != nil {
		return x, nil, nil, attemptResult{kind: attemptFailover, err: refused}
	}
	if m := res.Relay.GetUpstreamModel(); m != "" && m != cl.model {
		cl.rec.UpstreamModel = m
	}
	return x, res.Relay, target, attemptResult{}
}

// reuse admits a later turn on the session's account: it must still serve
// the turn's model, and its slot and rate limits must allow the turn, after
// waiting a little for them.
func (s *wsSession) reuse(ctx context.Context, cl *call) (func(), *gwError) {
	cl.routes = s.routes
	cl.session = s.session
	cl.rec.Attempts = 1
	cl.env = cl.environment(s.ref)
	s.recordAccount(cl, s.ref.ID, s.rt)
	if s.rt.binding.Type.ModelAvailability {
		refs, err := s.g.d.Accounts.Candidates(ctx, cl.principal.Group.ID, []core.AccountTypeKey{{PluginKey: s.ref.PluginKey, Type: s.ref.Type}})
		if err != nil {
			return nil, fromCore(core.ErrUnavailable.WithCause(err), errTypeNoAccount)
		}
		var current *core.AccountRef
		for i := range refs {
			if refs[i].ID == s.ref.ID {
				current = &refs[i]
				break
			}
		}
		if current == nil {
			return nil, fromCore(core.ErrNoAvailableAccount, errTypeNoAccount)
		}
		s.ref = current
	}
	if !cl.candidateEligible(s.ref) {
		return nil, &gwError{Status: http.StatusBadRequest, Code: core.ErrInvalidArgument.Code, RecordType: errTypeInvalidRequest,
			Message: "the account of this connection does not serve model " + strconvQuote(cl.model) + "; open a new connection for it"}
	}
	if _, failure := cl.filterAvailability(ctx, []core.AccountRef{*s.ref}); failure != nil {
		return nil, failure
	}
	// The connection stays on the identity it was opened with: a changed
	// generation is a reauthorized account (CONTRACTS §44.7). An unknown one
	// on either side is not adopted later either (applyQuotaObservation).
	if !sameQuotaGeneration(s.quotaGeneration, cl.availability[s.ref.ID].generation()) {
		return nil, cl.guardBlocked(ctx, s.ref, availReasonIdentity, "", cl.model, 0, availabilityFailure(false))
	}
	deadline := time.Now().Add(s.g.ws.slotWait)
	var pendingRelease func()
	defer func() {
		if pendingRelease != nil {
			pendingRelease()
		}
	}()
	for {
		var failed error // why the limits could not be read, nil when they were
		// The connection cannot move to another account, so its turns do not
		// give way to requests queueing for this one. Each try is a new
		// claim: a released one may still be retried away in the background.
		claim := cl.accountClaim(s.ref)
		claim.IgnoreQueue = true
		release, adm, _ := cl.admit(ctx, claim)
		ok := adm.Verdict == core.AdmissionGranted
		if ok {
			pendingRelease = release
			admitted, err := cl.admitAccountRate(s.ref)
			if failed = err; err != nil || !admitted {
				release()
				ok = false
			}
		}
		if ok {
			cl.startObservationAttempt(s.ref)
			pendingRelease = nil
			return release, nil
		}
		if time.Now().After(deadline) {
			if failed != nil {
				return nil, unlessLeft(s.present, cl.admissionFailed(failed))
			}
			return nil, fromCore(core.ErrRateLimited.WithMessage("the account of this connection is busy or rate limited, please retry later"), errTypeRateLimited)
		}
		select {
		case <-ctx.Done():
			return nil, canceledErr()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (s *wsSession) recordAccount(cl *call, id int64, rt *typeRoute) {
	cl.rec.AccountID = &id
	cl.rec.PluginKey, cl.rec.PluginVersion = rt.binding.Plugin.Key, rt.binding.Plugin.Version
	cl.rec.AccountType = rt.binding.Type.ID
	cl.rec.UpstreamProtocol = rt.upstream
	cl.rec.UsageSemantics = rt.usage.Semantics
	if cl.rec.UsageSemantics == "" {
		cl.rec.UsageSemantics = "exclusive"
	}
}
