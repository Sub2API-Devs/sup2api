package subhubclient

import (
	"sync"
	"testing"
	"time"
)

func cooldownOf(t *testing.T, c *Classifier, id int64, st int, body string, headers map[string]string, now time.Time) time.Duration {
	t.Helper()
	in := classifyRequest(st, body, headers)
	in.Account.Id = id
	return time.Unix(c.Classify(t.Context(), in, now).GetCooldownUntilUnix(), 0).Sub(now)
}

func TestClassifierBacksOff(t *testing.T) {
	proxy, rate := errorBody(CodeProxyError, "p"), errorBody(CodeRateLimited, "r")
	for name, tc := range map[string]struct {
		status int
		body   string
		ladder []time.Duration
	}{
		"proxy": {502, proxy, []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 30 * time.Minute}},
		"rate":  {429, rate, []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 5 * time.Minute}},
	} {
		t.Run(name, func(t *testing.T) {
			c, now := &Classifier{Identity: newID}, testNow
			for i, want := range tc.ladder {
				if got := cooldownOf(t, c, 7, tc.status, tc.body, nil, now); got != want {
					t.Fatalf("failure %d: %v, want %v", i, got, want)
				}
				// Another request that was under way does not count.
				if got := cooldownOf(t, c, 7, tc.status, tc.body, nil, now.Add(time.Second)); got != want-time.Second {
					t.Fatalf("failure %d, in the cooldown: %v", i, got)
				}
				now = now.Add(want)
			}
			if got := cooldownOf(t, c, 8, tc.status, tc.body, nil, now); got != tc.ladder[0] {
				t.Errorf("another account: %v", got)
			}
			c.ForgetAccount(7)
			if got := cooldownOf(t, c, 7, tc.status, tc.body, nil, now); got != tc.ladder[0] {
				t.Errorf("after ForgetAccount: %v", got)
			}
			// The account worked for a while after its cooldown.
			now = now.Add(tc.ladder[0] + tc.ladder[1])
			if got := cooldownOf(t, c, 7, tc.status, tc.body, nil, now); got != tc.ladder[0] {
				t.Errorf("after a quiet time: %v", got)
			}
		})
	}
}

func TestClassifierBackoffAndRetryAfter(t *testing.T) {
	after := func(v string) map[string]string { return map[string]string{"Retry-After": v} }
	proxy, rate := errorBody(CodeProxyError, "p"), errorBody(CodeRateLimited, "r")
	c := &Classifier{Identity: newID}
	for i, tc := range []struct {
		status  int
		body    string
		headers map[string]string
		want    time.Duration
	}{
		{502, proxy, after("10"), time.Minute},
		{502, proxy, after("600"), 10 * time.Minute},
		{502, proxy, after("999999"), 30 * time.Minute},
		// The hub's own time counts, longer or shorter, and is no step.
		{429, rate, after("3"), 3 * time.Second},
		{429, rate, after("999999"), time.Hour},
		{429, `{"error":{"code":"rate_limited","resets_in_seconds":7}}`, nil, 7 * time.Second},
		{429, rate, nil, 15 * time.Second},
	} {
		if got := cooldownOf(t, c, 7, tc.status, tc.body, tc.headers, testNow); got != tc.want {
			t.Errorf("%d: %v, want %v", i, got, tc.want)
		}
	}
}

func TestBackoffConcurrent(t *testing.T) {
	b, k := newBackoff(), backoffKey{7, backoffProxy}
	b.next(k, proxyBackoff, time.Time{}, testNow)
	now := testNow.Add(time.Minute)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if until := b.next(k, proxyBackoff, time.Time{}, now); until != now.Add(2*time.Minute) {
				t.Errorf("until %v", until)
			}
			b.forget(8)
		})
	}
	wg.Wait()
}
