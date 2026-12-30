package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// ErrBodyBudget is the failure to read a request body or take a WebSocket turn the in-flight body budget
// (<PREFIX>_MAX_INFLIGHT_BODY_MB) has no room for. Answer it with BodyBudgetError.
var ErrBodyBudget = errors.New("in-flight request body budget exceeded")

// BodyBudgetError is the answer to a request refused with ErrBodyBudget. local_capacity tells the thin plugins that
// the account is healthy: they try another one and do not cool this one down.
func BodyBudgetError() *hubcore.HubError {
	return &hubcore.HubError{HTTPStatus: http.StatusServiceUnavailable, RetryAfterSec: 1, Type: hubcore.TypeServer,
		Code: hubcore.CodeLocalCapacity, Message: ErrBodyBudget.Error()}
}

type bodyBudgetKey struct{}

// bodyBudget counts the bytes all data-plane requests hold together.
type bodyBudget struct {
	limit int64
	used  atomic.Int64
}

func (b *bodyBudget) take(n int64) bool {
	for {
		used := b.used.Load()
		if n > b.limit-used {
			return false
		}
		if b.used.CompareAndSwap(used, used+n) {
			return true
		}
	}
}

// LimitInflightBodies serves h within the in-flight body budget of cfg, or returns h when there is none. An HTTP
// request holds what was read of its body until it is answered; a WebSocket handler takes its turns from
// HoldBody. The management API below /api is not counted: its bodies are small, and it must work when the budget is
// used up.
func LimitInflightBodies(h http.Handler, cfg *config.Config) http.Handler {
	if cfg.MaxInflightBodyMB <= 0 {
		return h
	}
	budget, maxBody := &bodyBudget{limit: int64(cfg.MaxInflightBodyMB) << 20}, int64(cfg.MaxBodyMB)<<20
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isBelow(r.URL.Path, "/api") {
			h.ServeHTTP(w, r)
			return
		}
		// A declared length without room is refused unread; one above the body limit is left to that limit's 413.
		if n := r.ContentLength; n > 0 && n <= maxBody && n > budget.limit-budget.used.Load() {
			writeBodyBudgetError(w)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), bodyBudgetKey{}, budget))
		if r.Body != nil {
			hold := &BodyHold{budget: budget}
			defer hold.Release()
			r.Body = &budgetedBody{ReadCloser: r.Body, hold: hold}
		}
		h.ServeHTTP(w, r)
	})
}

func writeBodyBudgetError(w http.ResponseWriter) {
	e := BodyBudgetError()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Retry-After", strconv.Itoa(e.RetryAfterSec))
	w.WriteHeader(e.HTTPStatus)
	_, _ = w.Write(e.Envelope())
}

type budgetedBody struct {
	io.ReadCloser
	hold *BodyHold
}

func (b *budgetedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 && b.hold.add(int64(n)) != nil {
		return 0, ErrBodyBudget
	}
	return n, err
}

// BodyHold is the share of the budget one goroutine holds.
type BodyHold struct {
	budget *bodyBudget // nil without a budget
	bytes  int64
}

// HoldBody returns an empty hold on the budget the request of ctx is served within.
func HoldBody(ctx context.Context) *BodyHold {
	budget, _ := ctx.Value(bodyBudgetKey{}).(*bodyBudget)
	return &BodyHold{budget: budget}
}

// Take holds n bytes instead of what h held before, or nothing and returns ErrBodyBudget.
func (h *BodyHold) Take(n int) error {
	h.Release()
	return h.add(int64(n))
}

func (h *BodyHold) add(n int64) error {
	if h.budget == nil {
		return nil
	}
	if !h.budget.take(n) {
		return ErrBodyBudget
	}
	h.bytes += n
	return nil
}

// Release gives back what h holds; releasing again does nothing.
func (h *BodyHold) Release() {
	if h.budget != nil {
		h.budget.used.Add(-h.bytes)
		h.bytes = 0
	}
}
