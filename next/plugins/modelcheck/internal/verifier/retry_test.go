package verifier

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// fakeClock advances by the waits instead of sleeping.
type fakeClock struct {
	now    time.Time
	sleeps []time.Duration
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

func TestRetryable(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&ProbeError{StatusCode: 200, Code: "server_is_overloaded"}, true},
		{&ProbeError{StatusCode: 200, Code: "invalid_answer"}, true},
		{&ProbeError{StatusCode: 200, Code: "incomplete_answer"}, true},
		{&ProbeError{StatusCode: 0, Code: "probe_timeout"}, true},
		{&ProbeError{StatusCode: 0, Code: "transport_error"}, true},
		{&ProbeError{StatusCode: 529, Code: "overloaded_error"}, true},
		{&ProbeError{StatusCode: 503}, true},
		{&ProbeError{StatusCode: 429, Code: "rate_limit_exceeded"}, true},
		{&ProbeError{StatusCode: 408}, true},
		{fmt.Errorf("round: %w", &ProbeError{StatusCode: 502}), true},
		{&ProbeError{StatusCode: 401, Code: "invalid_api_key"}, false},
		{&ProbeError{StatusCode: 404, Code: "model_not_found"}, false},
		{&ProbeError{StatusCode: 400, Code: "server_is_overloaded"}, false},
		{&ProbeError{StatusCode: 200, Code: "invalid_prompt"}, false},
		{errors.New("probe: account not found"), false},
		{context.Canceled, false},
	} {
		if got := Retryable(c.err); got != c.want {
			t.Errorf("Retryable(%v) = %v", c.err, got)
		}
	}
}

// TestRetrierWait: re-sends wait about Base, then Factor times longer, up
// to Attempts sends of a challenge, and none past the budget.
func TestRetrierWait(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	r := DefaultRetry.Start(clock)
	ctx := context.Background()
	if !r.Wait(ctx, 1) || !r.Wait(ctx, 2) || r.Wait(ctx, 3) || r.Wait(ctx, 0) {
		t.Fatal("attempts")
	}
	if len(clock.sleeps) != 2 || clock.sleeps[0] < 1600*time.Millisecond || clock.sleeps[0] > 2400*time.Millisecond ||
		clock.sleeps[1] < 4*time.Second || clock.sleeps[1] > 6*time.Second {
		t.Fatalf("sleeps = %v", clock.sleeps)
	}
	clock.now = clock.now.Add(DefaultRetry.Budget - 2*time.Second)
	if r.Wait(ctx, 1) || len(clock.sleeps) != 2 {
		t.Fatalf("waited past the budget: %v", clock.sleeps)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if DefaultRetry.Start(clock).Wait(cancelled, 1) {
		t.Fatal("waited on a cancelled context")
	}
}

func TestSystemClockSleep(t *testing.T) {
	if err := SystemClock.Sleep(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := SystemClock.Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("sleep = %v", err)
	}
}
