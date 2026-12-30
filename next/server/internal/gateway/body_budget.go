package gateway

import (
	"errors"
	"io"
	"net/http"
	"sync/atomic"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The in-flight request body budget (gateway setting max_inflight_body_mb,
// CONTRACTS §111.6): how many bytes of client request bodies the node holds
// at once. An HTTP request holds what it has read of its body until it ends,
// a WebSocket turn its message until the turn ends; what would exceed the
// budget is refused with 503. Only client requests are counted, where the
// gateway reads them: nothing between the core and a plugin is.

// errBodyBudget ends the reading of a body the budget has no room for.
var errBodyBudget = errors.New("in-flight request body budget exceeded")

// bodyBudgetExceeded is the answer to a request the budget has no room for.
func bodyBudgetExceeded() *gwError {
	e := fromCore(core.ErrUnavailable.WithMessage("gateway in-flight request body budget exceeded"), errTypeInternal)
	e.Headers = http.Header{"Retry-After": {"1"}}
	return e
}

// inFlightBodyBudget counts the bytes held under the budget, all requests of
// the node together. The budget itself is each caller's setting, so a changed
// one takes effect at once.
type inFlightBodyBudget struct{ used atomic.Int64 }

// fits reports whether n more bytes are within the budget limit now.
func (b *inFlightBodyBudget) fits(n, limit int64) bool {
	return n <= limit-b.used.Load()
}

// take counts n more bytes, unless that exceeds limit.
func (b *inFlightBodyBudget) take(n, limit int64) bool {
	for {
		used := b.used.Load()
		if n > limit-used {
			return false
		}
		if b.used.CompareAndSwap(used, used+n) {
			return true
		}
	}
}

// bodyHold is what one request holds of the budget. The zero value holds
// nothing. It belongs to the goroutine serving the request.
type bodyHold struct {
	budget *inFlightBodyBudget
	bytes  int64
}

// add takes n more bytes from budget within limit; a limit of 0 is none and
// counts nothing.
func (h *bodyHold) add(budget *inFlightBodyBudget, n, limit int64) bool {
	if limit <= 0 {
		return true
	}
	if !budget.take(n, limit) {
		return false
	}
	h.budget = budget
	h.bytes += n
	return true
}

// release gives back everything held; releasing again does nothing.
func (h *bodyHold) release() {
	if h.bytes > 0 {
		h.budget.used.Add(-h.bytes)
		h.bytes = 0
	}
}

// holdBody takes the n bytes of a message already read.
func (c *call) holdBody(n int) *gwError {
	if !c.bodyHold.add(&c.g.bodies, int64(n), c.gw.maxInflightBodyBytes()) {
		return bodyBudgetExceeded()
	}
	return nil
}

// budgetedBody is the request body, taking from the budget what is read of
// it. A declared length the budget has no room for is refused before any of
// it is read; one above the request body limit is left to that limit's 413.
func (c *call) budgetedBody() (io.ReadCloser, *gwError) {
	body, limit := c.c.Request.Body, c.gw.maxInflightBodyBytes()
	if limit <= 0 {
		return body, nil
	}
	if n := c.c.Request.ContentLength; n > 0 && n <= c.bodyLimit() && !c.g.bodies.fits(n, limit) {
		return nil, bodyBudgetExceeded()
	}
	return &budgetedReader{ReadCloser: body, call: c, limit: limit}, nil
}

type budgetedReader struct {
	io.ReadCloser
	call  *call
	limit int64
}

func (r *budgetedReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 && !r.call.bodyHold.add(&r.call.g.bodies, int64(n), r.limit) {
		return 0, errBodyBudget
	}
	return n, err
}
