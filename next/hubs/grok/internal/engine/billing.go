package engine

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
)

// QueryBilling asks xAI for the usage of an account and saves it. Like the official client it makes one request, for the
// credits; the monthly amounts are the last known ones. The error is a *hubcore.HubError to answer with, or the
// context's error.
func (e *Engine) QueryBilling(ctx context.Context, acc *store.AccountRuntime) (*grok.Billing, error) {
	return e.QueryBillingWithMonthly(ctx, acc, false)
}

// QueryBillingWithMonthly is QueryBilling that, with includeMonthly, asks for the monthly bill too. The official client
// never does, so this is only for somebody who wants to see that bill. One of the two answers is enough.
func (e *Engine) QueryBillingWithMonthly(ctx context.Context, acc *store.AccountRuntime, includeMonthly bool) (*grok.Billing, error) {
	var monthly grok.BillingAnswer
	var monthlyErr error
	var second sync.WaitGroup
	if includeMonthly {
		second.Go(func() { monthly, monthlyErr = e.billingCall(ctx, acc, grok.BillingMonthlyPath) })
	}
	credits, err := e.billingCall(ctx, acc, grok.BillingCreditsPath)
	second.Wait()
	if err != nil && isFinal(err) {
		return nil, e.billingFailed(ctx, acc, err)
	}
	if !credits.Readable() && !monthly.Readable() {
		return nil, e.billingFailed(ctx, acc, errors.Join(err, monthlyErr))
	}
	b := grok.MergeBilling(credits, monthly)
	now := e.cfg.Now().UTC()
	saved := store.BillingUpdate{Plan: b.Plan, CreditsReadable: credits.Readable(), MonthlyReadable: monthly.Readable(), Billing: store.Billing{
		QuotaUsedPercent:  b.UsagePercent,
		MonthlyLimitCents: b.MonthlyLimitCents, MonthlyUsedCents: b.UsedCents, PrepaidBalanceCents: b.PrepaidBalance,
		PeriodStart: b.PeriodStart, PeriodEnd: b.PeriodEnd, BillingUpdatedAt: &now,
	}}
	if b.QuotaWindowKey != "" {
		saved.QuotaWindowKey, saved.QuotaResetAt = b.QuotaWindowKey, b.PeriodEnd
	}
	err = nil
	e.whileCurrent(acc, func() { err = e.saveBilling(ctx, acc, b, saved) })
	if err != nil {
		return nil, err
	}
	if !monthly.Readable() {
		fillMonthly(&b, acc)
	}
	return &b, nil
}

// fillMonthly completes an answer without the monthly bill with what is known from an earlier one.
func fillMonthly(b *grok.Billing, acc *store.AccountRuntime) {
	b.MonthlyLimitCents = acc.MonthlyLimitCents
	b.UsedCents, b.MonthlyUsedCents = acc.MonthlyUsedCents, acc.MonthlyUsedCents
	b.Plan = cmp.Or(b.Plan, acc.PlanType)
	b.PlanType = b.Plan
}

func (e *Engine) saveBilling(ctx context.Context, acc *store.AccountRuntime, b grok.Billing, saved store.BillingUpdate) error {
	if err := e.cfg.Store.SaveBilling(ctx, acc.ID, saved); err != nil {
		return err
	}
	if b.UsagePercent == nil || *b.UsagePercent >= 100 || acc.Status == store.StatusActive {
		return nil
	}
	_, err := e.cfg.Store.TransitionAccountStatus(ctx, acc.ID, store.StatusActive, "", store.StatusRateLimited, store.StatusAuthExpired)
	return err
}

// billingCall returns the answer even of a refusal, next to its error.
func (e *Engine) billingCall(ctx context.Context, acc *store.AccountRuntime, path string) (grok.BillingAnswer, error) {
	target := e.baseURLOf(acc.ClientOverrides, grok.KindBilling) + path
	resp, err := e.call(ctx, acc, func(token string) outbound {
		return outbound{
			account: acc, proxyURL: acc.ProxyURL, method: http.MethodGet, target: target,
			headers: e.cfg.Endpoints.APIHeaders(grok.APICall{
				Kind: grok.KindBilling, Target: target, AccessToken: token, UserID: acc.UserID, Client: e.clientOf(acc.ClientOverrides),
			}),
		}
	})
	var failure *callError
	if errors.As(err, &failure) && failure.answer != nil {
		return grok.BillingAnswer{Status: failure.answer.Status, Body: failure.answer.Body}, err
	}
	if err != nil {
		return grok.BillingAnswer{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return grok.BillingAnswer{Status: resp.StatusCode, Body: body}, err
}

// isFinal reports whether a failure is about the login or the way to xAI, whatever the other query says.
func isFinal(err error) bool {
	var failure *callError
	return !errors.As(err, &failure) || failure.answer == nil || failure.effect == grok.EffectAuthExpired || failure.effect == grok.EffectBanned
}

func (e *Engine) billingFailed(ctx context.Context, acc *store.AccountRuntime, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	var failure *callError
	if !errors.As(err, &failure) {
		if errors.Is(err, store.ErrNotFound) {
			return err
		}
		// Every endpoint asked answered 2xx without anything readable.
		hub, effect := grok.BillingFailure(grok.Failure{Status: http.StatusBadGateway, Header: http.Header{}, Now: e.cfg.Now()})
		failure = &callError{HubError: hub, effect: effect, detail: "unreadable billing answer"}
	} else if failure.answer != nil {
		failure.HubError, failure.effect = grok.BillingFailure(*failure.answer)
		failure.Message = e.redact(acc, failure.Message)
	}
	e.record(ctx, acc, outcome{failure: failure, uncounted: true})
	return failure.HubError
}
