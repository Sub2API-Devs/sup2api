package gateway

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

type attemptKind int

const (
	attemptDone      attemptKind = iota // response delivered (or stream ended)
	attemptFailover                     // try another account
	attemptReturn                       // send the error to the client
	attemptCanceled                     // client went away
	attemptRecovered                    // credentials renewed after a 401: try the same account again (recovery.go)
)

type attemptResult struct {
	kind attemptKind
	err  *gwError
}

// dispatch schedules accounts and forwards the request, failing over up to
// max_attempts times. Once bytes reached the client it never fails over.
func (c *call) dispatch(ctx context.Context) {
	if e := c.loadPool(ctx, ctx, core.RequestSession); e != nil {
		c.fail(unlessLeft(ctx, e))
		return
	}
	excluded := map[int64]bool{}
	var last *gwError
	var lastAccount int64
	attempts := 0
	defer func() {
		c.rec.Attempts = attempts
	}()
	for attempts < c.attemptLimit() {
		ref, release, busy, gwe := c.pickAttempt(ctx, excluded)
		if gwe != nil {
			c.fail(unlessLeft(ctx, gwe))
			return
		}
		if ref == nil {
			if c.leaveRetry(ctx, attempts, excluded) {
				continue
			}
			c.endFailurePolicy("no_eligible_account")
			if ctx.Err() != nil {
				// The client left, say while queueing for an account.
				last = canceledErr()
			} else if last == nil {
				last = c.noAccountErr(busy)
			}
			break
		}
		defer release()
		c.accountPicked(ref.ID)
		// The account is chosen: plugins that decide per account (e.g. one
		// exempt from a check another is not) see it before anything is sent
		// to it, on every attempt (CONTRACTS §85).
		if e := c.runAttemptHooks(ctx, ref); e != nil {
			release()
			c.fail(e)
			c.finishSticky(ctx, 0, false)
			return
		}
		attempts++
		c.rec.Attempts = attempts
		stickyAttempt := c.stickyAttempt(ref.ID)
		c.startObservationAttempt(ref)
		c.beginFailureAttempt(ref)
		begun := c.g.now()
		c.rec.ErrorMessage = "" // each attempt states its own failure (noteAttempt)
		res := func() attemptResult { defer release(); return c.attemptRecovering(c.slotCtx, ref, attempts-1) }()
		c.noteAttempt(ref.ID, res.err, begun)
		res = c.planFailure(ctx, ref, res, attempts, excluded)
		c.observeAttemptResult(ref, res)
		lastAccount = ref.ID
		if res.kind != attemptDone {
			c.releaseAccountHold(ctx)
		}
		switch res.kind {
		case attemptDone:
			c.settleRates(ctx, ref.ID)
			c.finishSticky(ctx, ref.ID, c.rec.Success)
			if c.rec.Success {
				c.g.d.Accounts.TouchLastUsed(context.WithoutCancel(ctx), ref.ID)
			}
			return
		case attemptCanceled:
			c.fail(res.err)
			c.finishSticky(ctx, ref.ID, false)
			return
		case attemptReturn:
			c.fail(res.err)
			c.finishSticky(ctx, ref.ID, false)
			return
		case attemptFailover:
			last = res.err
			if c.failOver(ctx, ref, res, excluded, stickyAttempt) {
				c.fail(last)
				c.finishSticky(ctx, ref.ID, false)
				return
			}
		}
	}
	if lastAccount != 0 && c.rec.AccountID == nil {
		id := lastAccount
		c.rec.AccountID = &id
	}
	c.fail(finalError(last))
	c.finishSticky(ctx, 0, false)
}

// endpointUnserved reports that no account of the group serves the endpoint,
// now or after any cooldown: a 404 rather than an overload the client retries.
func (c *call) endpointUnserved(ctx context.Context) bool {
	has, err := c.g.d.Accounts.GroupHasType(ctx, c.principal.Group.ID, c.routeKeys)
	return err == nil && !has
}

// noAccountErr is the answer when pickAttempt found no account and no attempt
// has failed yet; busy is what it returned.
func (c *call) noAccountErr(busy bool) *gwError {
	switch {
	case busy:
		return fromCore(core.ErrRateLimited.WithMessage("all accounts are busy or rate limited, please retry later"), errTypeNoAccount)
	case c.pickRefusal != nil && c.poolAvail.unrefused == 0:
		return c.pickRefusal
	case c.unsupportedConversion() != nil:
		// Every candidate was of a type the request does not convert to,
		// or refused by its loss policy (§88).
		return c.unsupportedConversion()
	default:
		return fromCore(core.ErrNoAvailableAccount, errTypeNoAccount)
	}
}

// finalError is the answer of a request that ran out of accounts or attempts:
// last, why its latest attempt failed (whatever left the accounts after it out,
// be it their limits) or, with none, why there was no account (noAccountErr).
// Only what an upstream answered, a request no upstream protocol can express and
// one a plugin's converter failed on (never on a native WebSocket) are worth
// relaying, and a client that left is recorded as such; plugin or account
// problems surface as "no available account".
func finalError(last *gwError) *gwError {
	switch last.RecordType {
	case errTypeUpstream, errTypeInvalidRequest, errTypeModelAvailability, errTypeClientCanceled:
		return last
	}
	if last.Status == http.StatusTooManyRequests || last.Code == codeConverterFailed {
		return last
	}
	return fromCore(core.ErrNoAvailableAccount, errTypeNoAccount)
}

// admissionFailed ends a request whose admission to an account could not be
// decided: that is no refusal, and another account would ask the same store.
func (c *call) admissionFailed(err error) *gwError {
	if c.sticky != nil && c.failureState.same == nil {
		c.sticky.hit = 0
	}
	return fromCore(core.ErrUnavailable.WithMessage("account limits unavailable").WithCause(err), errTypeInternal)
}

// notAdmitted moves the request off ref, picked but then refused by its limits.
// A retry on ref leaves as its failure policy says (leaveRetry). A refusal by
// the session's bound account is one more way for it to have no room: under a
// stick rule the next pick ends the request (stickySession.refused).
func (c *call) notAdmitted(ref *core.AccountRef, excluded map[int64]bool) {
	excluded[ref.ID] = true
	c.skipAccount(ref.ID, core.SchedRateLimited, "")
	if c.failureState.same != nil {
		return
	}
	if s := c.sticky; s != nil {
		s.refused = s.hit == ref.ID && s.rule.OnFailure == onFailureStick
		s.hit = 0
	}
}

// failOver moves the request off ref after a failed attempt (HTTP and a
// WebSocket handshake alike). With a failure policy, planFailure has done
// so already (or kept ref for a retry). Without one ref is excluded, and the
// session's sticky binding to ref and its session slot there are released,
// unless the sticky rule that put the session on ref keeps it there on
// failure ("stick": protect the upstream cache): stick is true and the
// caller ends the request. stickyAttempt says the attempt was the binding's.
// A refusal of the transport bridge's own (gwError.LocalTransport: its
// connection limits full) keeps the binding: this request moves on, the
// session's next one goes back to its account (CONTRACTS §157.9).
func (c *call) failOver(ctx context.Context, ref *core.AccountRef, res attemptResult, excluded map[int64]bool, stickyAttempt bool) (stick bool) {
	c.skipAccount(ref.ID, core.SchedAttemptFailed, attemptFailureDetail(res.err))
	if c.failurePolicy != nil {
		return false
	}
	excluded[ref.ID] = true
	if stickyAttempt && c.sticky.rule.OnFailure == onFailureStick {
		return true
	}
	if res.err != nil && res.err.LocalTransport {
		c.releaseSession(ctx, ref)
		return false
	}
	if err := c.releaseBinding(ctx, ref.ID); err != nil {
		slog.WarnContext(ctx, "gateway: release sticky binding", "err", err)
	}
	c.releaseSession(ctx, ref)
	return false
}

// sessionIdentity is the request's session for the limiter's session caps
// (CONTRACTS §71): the sticky session key when a rule matched, else a new
// session of the request alone (as new-api does), which own names from the
// request ID: RequestSession, or ConnectionSession for a WebSocket.
func (c *call) sessionIdentity(own func(requestID string) string) string {
	if c.sticky != nil {
		return c.sticky.key
	}
	return own(c.rid)
}
