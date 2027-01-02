package gateway

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// rateTracker is what one request, or one turn of a WebSocket session, holds
// of the caps it runs under. admitCaller takes what the caller is limited by
// and admitAccountRate the windows of the account tried; settleRates replaces
// the reservations by the tokens used; closeRates gives back what is left.
type rateTracker struct {
	// callerSlots frees the slots of every caller dimension, nil when none
	// are held.
	callerSlots func()
	// caller is the hold in the minute windows of the caller dimensions and
	// account that of the account last admitted, until they settle
	// (CONTRACTS §78).
	caller, account *core.RateHold
}

// concurrencyRetryAfter is what a caller at its concurrency cap is told to
// wait: nobody knows when a request in flight ends.
const concurrencyRetryAfter = 5 * time.Second

// admitCaller admits the request at every caller dimension (CallerDimensions):
// it takes a slot of each and counts the request in the minute windows of
// each, or takes and counts nothing when one of them is at a cap. The HTTP
// pipeline and the turns of a native WebSocket session both come in here. The
// dimensions depend on the key alone, so a capped request is refused before any
// hook runs (as new-api rate-limits before moderation). Token counting uses
// nothing and a task snapshot is read locally: neither is counted. The context
// ends when the slots are freed.
func (c *call) admitCaller(ctx context.Context) (context.Context, *gwError) {
	if c.ep.TaskQuery() || c.tokenCounting() {
		return ctx, nil
	}
	targets := callerTargets(c.g.callers, c.principal)
	leased, release, ok, err := core.AcquireSlots(ctx, c.g.d.Slots, slotTargets(targets), c.rid)
	if err != nil {
		return ctx, fromCore(core.ErrUnavailable.WithCause(err), errTypeInternal)
	}
	if !ok {
		return ctx, callerLimited("too many concurrent requests", concurrencyRetryAfter)
	}
	c.rates.callerSlots = release
	if e := c.reserveCaller(ctx, targets); e != nil {
		c.releaseCallerSlots()
		return ctx, e
	}
	return leased, nil
}

// reserveCaller counts the request in the minute windows of targets and
// reserves its estimated tokens where one has a TPM cap.
func (c *call) reserveCaller(ctx context.Context, targets []core.RateTarget) *gwError {
	w := c.g.d.KeyWindows
	if w == nil {
		return nil
	}
	tokens := int64(0)
	for _, t := range targets {
		if t.TPM > 0 {
			tokens = c.rateTokens(ctx)
			break
		}
	}
	hold, ok, retry, err := w.ReserveTargets(ctx, targets, tokens)
	if err != nil {
		return fromCore(core.ErrUnavailable.WithMessage("rate limits unavailable").WithCause(err), errTypeInternal)
	}
	if !ok {
		return callerLimited("rate limit exceeded: too many requests or tokens per minute", retry)
	}
	c.rates.caller = &hold
	return nil
}

// callerLimited is the 429 of a caller at a cap. It does not say whose cap it
// was: a key's holder need not know how its owner is limited (CONTRACTS §60.5).
func callerLimited(msg string, retry time.Duration) *gwError {
	e := fromCore(core.ErrRateLimited.WithMessage(msg), errTypeRateLimited)
	e.Headers = http.Header{"Retry-After": {itoa(int64(max((retry+time.Second-1)/time.Second, 1)))}}
	return e
}

// releaseCallerSlots frees the slots of the caller dimensions.
func (c *call) releaseCallerSlots() {
	if release := c.rates.callerSlots; release != nil {
		c.rates.callerSlots = nil
		release()
	}
}

// admitAccountRate asks the limiter to admit one request of the call's model
// and session on ref, reserving its estimated tokens where a TPM cap applies,
// and keeps the hold its tokens settle against.
func (c *call) admitAccountRate(ref *core.AccountRef) (bool, error) {
	if c.g.d.Limiter == nil || c.tokenCounting() {
		return true, nil
	}
	c.releaseAccountHold(c.slotCtx)
	tokens := int64(0)
	if l := ref.ModelLimitFor(c.model); ref.TPMLimit > 0 || (l != nil && l.TPMLimit > 0) {
		tokens = c.rateTokens(c.slotCtx)
	}
	hold, ok, err := c.g.d.Limiter.Reserve(c.slotCtx, *ref, c.model, c.session, tokens)
	if ok && err == nil {
		c.rates.account, c.sessionAt = &hold, hold.At
	}
	return ok, err
}

// releaseAccountHold gives back what the account's hold still reserves: its
// attempt ended with no tokens to count. The request stays counted in RPM.
func (c *call) releaseAccountHold(ctx context.Context) {
	if h := c.rates.account; h != nil {
		c.rates.account = nil
		if lim := c.g.d.Limiter; lim != nil {
			lim.Settle(context.WithoutCancel(ctx), *h, 0)
		}
	}
}

// settleRates counts the tokens the request used, once its record holds them,
// at every caller dimension and on accountID, the account that served it:
// both at the same time.
func (c *call) settleRates(ctx context.Context, accountID int64) {
	n := c.tokensToCount()
	ctx = context.WithoutCancel(ctx)
	var caller sync.WaitGroup
	if h := c.rates.caller; h != nil {
		c.rates.caller = nil
		caller.Go(func() { c.g.d.KeyWindows.Settle(ctx, *h, n) })
	}
	c.settleAccount(ctx, accountID, n)
	caller.Wait()
}

// settleAccount counts n tokens on the account, against the hold it was
// admitted with when there is one, and for the model's own breakdown.
func (c *call) settleAccount(ctx context.Context, accountID, n int64) {
	lim := c.g.d.Limiter
	if lim == nil || accountID == 0 {
		return
	}
	if h := c.rates.account; h != nil && h.Subject == accountID {
		c.rates.account = nil
		lim.Settle(ctx, *h, n)
	} else if n > 0 {
		lim.AddTokens(ctx, accountID, "", n)
	}
	lim.CountModelTokens(ctx, accountID, c.model, n)
}

// closeRates gives back whatever the request still holds: the caller's slots
// and every reservation that did not settle. Calling it again does nothing.
func (c *call) closeRates(ctx context.Context) {
	c.releaseCallerSlots()
	c.releaseAccountHold(ctx)
	if h := c.rates.caller; h != nil {
		c.rates.caller = nil
		c.g.d.KeyWindows.Settle(context.WithoutCancel(ctx), *h, 0)
	}
}

// tokensToCount is what the request counts against the token windows: its
// usage with its replacement and additional items.
func (c *call) tokensToCount() int64 {
	n := c.rec.Tokens.Throughput(c.rec.UsageSemantics)
	if len(c.rec.Replacement) > 0 {
		n = 0
		for _, item := range c.rec.Replacement {
			n += item.Tokens.Throughput(item.UsageSemantics)
		}
	}
	for _, item := range c.rec.Additional {
		n += item.Tokens.Throughput(item.UsageSemantics)
	}
	// A stream cut before its usage event: count the prompt, so that hanging
	// up does not escape the caps that made this estimate necessary. A request
	// that succeeded without usage (count_tokens) used nothing to count.
	if n <= 0 && !c.rec.Success {
		n = c.rateEstimate.prompt
	}
	return n
}
