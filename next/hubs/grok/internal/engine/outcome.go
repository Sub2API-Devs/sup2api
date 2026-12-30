package engine

import (
	"context"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const maxStoredError = 500

// outcome is how a call of an account ended.
type outcome struct {
	failure   *callError
	completed bool // the whole answer arrived
	uncounted bool // a gateway's health check: not part of the account's usage
}

// record updates what the console shows about the account. It is information only: no status ever blocks a call. How a
// call of the account's former login ended says nothing about the present one.
func (e *Engine) record(ctx context.Context, acc *store.AccountRuntime, o outcome) {
	e.whileCurrent(acc, func() { e.saveOutcome(ctx, acc, o) })
}

func (e *Engine) saveOutcome(ctx context.Context, acc *store.AccountRuntime, o outcome) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
	defer cancel()
	var status, text string
	if f := o.failure; f != nil && f.effect != grok.EffectNone {
		text = textutil.Clip(f.Code+": "+f.detail, maxStoredError)
		status = statusFor(f.effect)
	} else if o.completed && acc.Status != store.StatusActive {
		status = store.StatusActive
	}
	if o.uncounted && o.completed {
		if err := e.cfg.Store.ClearAccountLastError(ctx, acc.ID); err != nil {
			e.log.Warn("grok-hub: clear last error", "account_id", acc.ID, "error", err.Error())
		}
	}
	if !o.uncounted {
		if err := e.cfg.Store.RecordAccountCallOutcome(ctx, acc.ID, text, o.completed, e.cfg.Now()); err != nil {
			e.log.Warn("grok-hub: record call", "account_id", acc.ID, "error", err.Error())
		}
	}
	if status == "" {
		return
	}
	if _, err := e.cfg.Store.TransitionAccountStatus(ctx, acc.ID, status, text); err != nil {
		e.log.Warn("grok-hub: record account status", "account_id", acc.ID, "error", err.Error())
	}
}

func statusFor(effect grok.Effect) string {
	switch effect {
	case grok.EffectAuthExpired:
		return store.StatusAuthExpired
	case grok.EffectBanned:
		return store.StatusError
	case grok.EffectQuotaExhausted:
		return store.StatusRateLimited
	}
	return ""
}
