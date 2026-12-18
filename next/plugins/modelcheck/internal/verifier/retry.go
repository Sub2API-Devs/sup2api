package verifier

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"time"
)

// ProbeError is a probe the upstream answered with a failure (a
// ProbeAccountModel answer with ok false).
type ProbeError struct {
	// StatusCode is the upstream HTTP status, 0 when nothing came back.
	StatusCode int
	Code       string
	Message    string
}

func (e *ProbeError) Error() string {
	return fmt.Sprintf("probe failed (HTTP %d %s): %s", e.StatusCode, e.Code, e.Message)
}

// transientCodes are the error codes of failures that a re-send may pass:
// the upstream was busy, or the answer broke off on the way.
var transientCodes = map[string]bool{
	"server_is_overloaded": true, // OpenAI, in the answer stream after a 200
	"overloaded_error":     true, // Anthropic (HTTP 529)
	"rate_limit_exceeded":  true,
	"rate_limit_error":     true,
	"server_error":         true,
	"api_error":            true,
	"transport_error":      true, // nothing, or a cut answer, came back
	"invalid_answer":       true, // the core could not decode the answer stream (truncated)
	"incomplete_answer":    true, // the answer did not finish normally (length, content filter, refusal, ...)
	"probe_timeout":        true, // the probe ran past its timeout
}

// Retryable reports whether sending the prompt again may succeed: a busy or
// failing upstream (408, 429, 5xx including 529) or a transient error code.
// Any other 4xx (credentials, an unsupported model, a refused prompt) fails
// again and is not.
func (e *ProbeError) Retryable() bool {
	switch s := e.StatusCode; {
	case s == http.StatusRequestTimeout, s == http.StatusTooManyRequests, s >= http.StatusInternalServerError:
		return true
	case s >= http.StatusBadRequest:
		return false
	}
	return transientCodes[e.Code]
}

// Retryable reports whether err is a probe failure worth sending again.
func Retryable(err error) bool {
	var pe *ProbeError
	return errors.As(err, &pe) && pe.Retryable()
}

// Clock is the time a verification waits on; tests replace it.
type Clock interface {
	Now() time.Time
	// Sleep waits d, or until ctx ends (returning its error).
	Sleep(ctx context.Context, d time.Duration) error
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

func (systemClock) Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// SystemClock is the real clock.
var SystemClock Clock = systemClock{}

// Retry bounds the re-sends of the challenges of one round.
type Retry struct {
	// Attempts is how many times one challenge is sent at most, the first
	// send included.
	Attempts int
	// Base is the wait before the first re-send of a challenge; each
	// further re-send waits Factor times longer.
	Base   time.Duration
	Factor float64
	// Jitter scales every wait by a random factor in [1-Jitter, 1+Jitter],
	// so that the accounts of a batch do not retry in step.
	Jitter float64
	// Budget is how long after a round's first sends ended a re-send of
	// that round may still start; later the round goes on with the answers
	// it has. Every round has a budget of its own (Start), so a round that
	// spent its budget does not stop the re-sends of the rounds after it.
	Budget time.Duration
}

// DefaultRetry: a challenge is sent up to 3 times, the re-sends after about
// 2 s and 5 s. A probe waits for the complete answer, up to the plugin's
// 3-minute limit, and a re-send is bounded by what is left of its round's
// budget. The budget of 4 minutes is one probe's limit plus a minute: after
// the backoff, one re-send that takes the whole limit (an answer that would
// not stop) still fits, and so do the quick re-sends of the round's other
// challenges (busy, cut, too few numbers), while a round never takes more
// than probeTimeoutMax + Budget (the batch run's window, runWindow, counts
// on that).
var DefaultRetry = Retry{Attempts: 3, Base: 2 * time.Second, Factor: 2.5, Jitter: 0.2, Budget: 4 * time.Minute}

// Start begins the retry budget of one round, when its first sends ended.
func (r Retry) Start(clock Clock) *Retrier {
	return &Retrier{Retry: r, clock: clock, deadline: clock.Now().Add(r.Budget)}
}

// Retrier spaces the re-sends of one round (Retry.Start).
type Retrier struct {
	Retry
	clock    Clock
	deadline time.Time
}

// Left is what is left of the budget, 0 once it is spent.
func (r *Retrier) Left() time.Duration {
	return max(r.deadline.Sub(r.clock.Now()), 0)
}

// Wait waits before re-send n (1 for the first re-send of a challenge) and
// reports whether it may go: not once the challenge has used its attempts,
// when the wait would end past the budget, or when ctx ends.
func (r *Retrier) Wait(ctx context.Context, n int) bool {
	if n < 1 || n >= r.Attempts {
		return false
	}
	d := r.delay(n)
	if r.clock.Now().Add(d).After(r.deadline) {
		return false
	}
	return r.clock.Sleep(ctx, d) == nil
}

// delay is the wait before re-send n: Base·Factor^(n-1), jittered.
func (r *Retrier) delay(n int) time.Duration {
	d := float64(r.Base) * math.Pow(r.Factor, float64(n-1))
	return time.Duration(d * (1 + r.Jitter*(2*rand.Float64()-1)))
}
