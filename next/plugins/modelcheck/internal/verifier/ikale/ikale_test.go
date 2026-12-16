package ikale

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

func p(v float64) *float64 { return &v }

// analyzer answers the analyses in turn and records the outputs it saw.
type analyzer struct {
	mu      sync.Mutex
	answers []*lmfpd.Analysis
	seen    [][]lmfpd.Output
}

func (a *analyzer) Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if strict {
		return nil, errors.New("strict")
	}
	a.seen = append(a.seen, outputs)
	out := a.answers[0]
	a.answers = a.answers[1:]
	return out, nil
}

// scored is a calibrated analysis on three valid answers.
func scored(results ...lmfpd.AnalysisResult) *lmfpd.Analysis {
	return &lmfpd.Analysis{Decision: "scored", UsedOutputs: 3, Results: results}
}

func fixed(a Analyzer) LoadFunc {
	return func(context.Context) (*Data, error) {
		return &Data{Analyzer: a, Models: []string{"gpt-6-astra", "claude-x"}}, nil
	}
}

// fakeClock advances by the waits instead of sleeping; probes may advance
// it too (advance).
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *fakeClock) waits() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sleeps)
}

// newVerifier is New(fixed(an)) on a fake clock.
func newVerifier(an Analyzer) (*Verifier, *fakeClock) {
	v := New(fixed(an))
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	v.clock = clock
	return v, clock
}

// answer is a valid answer to any challenge: 332 numbers.
var answer = func() string {
	nums := make([]string, 332)
	for i := range nums {
		nums[i] = strconv.Itoa(i%355 + 1)
	}
	return strings.Join(nums, ", ")
}()

var overloaded = &verifier.ProbeError{StatusCode: 200, Code: "server_is_overloaded", Message: "busy"}

// TestVerifyRounds runs three rounds of three challenges each, at most
// three at once, and aggregates the rankings.
func TestVerifyRounds(t *testing.T) {
	an := &analyzer{answers: []*lmfpd.Analysis{
		scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 2, Probability: p(0.9)}, lmfpd.AnalysisResult{Model: "claude-x", Score: 1, Probability: p(0.1)}),
		{Decision: "not_model", Evidence: lmfpd.Evidence{Reason: "not like a model"}},
		scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 3, Probability: p(0.8)}, lmfpd.AnalysisResult{Model: "claude-x", Score: 1, Probability: p(0.2)}),
	}}
	v, clock := newVerifier(an)
	var calls, inflight, peak atomic.Int32
	probe := func(ctx context.Context, prompt string) (string, error) {
		calls.Add(1)
		n := inflight.Add(1)
		for {
			old := peak.Load()
			if n <= old || peak.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		inflight.Add(-1)
		if prompt == "" {
			return "", errors.New("empty prompt")
		}
		return answer, nil
	}
	got, err := v.Verify(context.Background(), "gpt-6-astra", 3, probe)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 9 || peak.Load() > 3 || clock.waits() != 0 {
		t.Fatalf("calls %d peak %d waits %d", calls.Load(), peak.Load(), clock.waits())
	}
	if !got.Matched || got.TopModel != "gpt-6-astra" || got.RoundsCompleted != 2 || got.ProbabilityStatus != verifier.ProbabilityCalibrated ||
		got.ValidSamples != 3 || !strings.Contains(got.Message, "round 2: not ranked (not_model)") {
		t.Fatalf("verdict = %+v", got)
	}
	if d := got.TopProbability - 0.85; d > 1e-9 || d < -1e-9 {
		t.Fatalf("top probability = %v", got.TopProbability)
	}
	for _, outs := range an.seen {
		if len(outs) != 3 || slices.ContainsFunc(outs, func(o lmfpd.Output) bool { return o.ExpectedCount < 292 || o.ExpectedCount > 332 }) {
			t.Fatalf("outputs = %+v", outs)
		}
	}
	if !slices.Equal(v.Models(), []string{"gpt-6-astra", "claude-x"}) {
		t.Fatalf("models = %v", v.Models())
	}
}

// TestVerifyRetriesToCalibrated: an overloaded probe and an answer with too
// few numbers are sent again, one after the other, after a backoff, until
// the round has three valid answers and a calibrated ranking.
func TestVerifyRetriesToCalibrated(t *testing.T) {
	an := &analyzer{answers: []*lmfpd.Analysis{scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 2, Probability: p(0.97)})}}
	v, clock := newVerifier(an)
	var mu sync.Mutex
	sent, orderOf := map[string]int{}, map[string]int{}
	var calls, inflight, retryPeak atomic.Int32
	probe := func(_ context.Context, prompt string) (string, error) {
		mu.Lock()
		if _, ok := orderOf[prompt]; !ok {
			orderOf[prompt] = len(orderOf) + 1
		}
		sent[prompt]++
		n, order := sent[prompt], orderOf[prompt]
		mu.Unlock()
		if calls.Add(1) > 3 {
			retryPeak.Store(max(retryPeak.Load(), inflight.Add(1)))
			defer inflight.Add(-1)
		}
		switch {
		case n == 1 && order == 1:
			return "", overloaded
		case n <= 2 && order == 2:
			return "1, 2, 3", nil // too few numbers, twice
		}
		return answer, nil
	}
	got, err := v.Verify(context.Background(), "gpt-6.1-sol", 1, probe)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Matched || got.Insufficient || got.ProbabilityStatus != verifier.ProbabilityCalibrated || got.ValidSamples != 3 || got.Message != "" {
		t.Fatalf("verdict = %+v", got)
	}
	if calls.Load() != 6 || retryPeak.Load() != 1 || clock.waits() != 3 {
		t.Fatalf("calls %d, re-sends at once %d, waits %v", calls.Load(), retryPeak.Load(), clock.sleeps)
	}
	if slices.ContainsFunc(an.seen[0], func(o lmfpd.Output) bool { return !valid(o) }) {
		t.Fatalf("analyzed %+v", an.seen[0])
	}
}

// TestVerifyNeverEnough: challenges that stay overloaded are sent 3 times
// each; the round ranks on what answered, with no probability, and the
// verdict is insufficient.
func TestVerifyNeverEnough(t *testing.T) {
	an := &analyzer{answers: []*lmfpd.Analysis{
		{Decision: "partial", UsedOutputs: 1, Results: []lmfpd.AnalysisResult{{Model: "gpt-5.6-luna", Score: 1}, {Model: "gpt-6-astra", Score: 0.5}}},
	}}
	v, clock := newVerifier(an)
	var calls atomic.Int32
	probe := func(context.Context, string) (string, error) {
		if calls.Add(1) == 1 {
			return answer, nil
		}
		return "", overloaded
	}
	got, err := v.Verify(context.Background(), "gpt-6-astra", 1, probe)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 7 || clock.waits() != 4 {
		t.Fatalf("calls %d waits %d", calls.Load(), clock.waits())
	}
	if !got.Insufficient || got.Matched || got.TopModel != "gpt-5.6-luna" || got.TopProbability != 0 || got.ValidSamples != 1 ||
		got.ProbabilityStatus != verifier.ProbabilityUncalibrated || !strings.Contains(got.Message, "round 1: 1/3 valid answers: probe failed (HTTP 200 server_is_overloaded)") {
		t.Fatalf("verdict = %+v", got)
	}
	if empty := slices.IndexFunc(an.seen[0], func(o lmfpd.Output) bool { return o.Text == "" }); len(an.seen[0]) != 3 || empty < 0 {
		t.Fatalf("outputs = %+v", an.seen[0])
	}
}

// TestVerifyNotRetryable: a refused probe (a 4xx, or a failure that is not
// the upstream's) is not sent again.
func TestVerifyNotRetryable(t *testing.T) {
	for _, failure := range []error{&verifier.ProbeError{StatusCode: 401, Code: "invalid_api_key"}, errors.New("probe: account not found")} {
		v, clock := newVerifier(&analyzer{})
		var calls atomic.Int32
		_, err := v.Verify(context.Background(), "m", 2, func(context.Context, string) (string, error) { calls.Add(1); return "", failure })
		if err == nil || !strings.Contains(err.Error(), "round 2: no answer") || calls.Load() != 6 || clock.waits() != 0 {
			t.Fatalf("%v: err %v, calls %d, waits %d", failure, err, calls.Load(), clock.waits())
		}
	}
}

// TestVerifyRetryBudget: no re-send starts past the budget; the rounds left
// still run, without re-sends.
func TestVerifyRetryBudget(t *testing.T) {
	v, clock := newVerifier(&analyzer{})
	var calls atomic.Int32
	probe := func(context.Context, string) (string, error) {
		calls.Add(1)
		clock.advance(time.Minute)
		return "", &verifier.ProbeError{StatusCode: 529, Code: "overloaded_error"}
	}
	start := clock.Now()
	_, err := v.Verify(context.Background(), "m", 2, probe)
	// Round 1: 3 sends (3 min), one re-send (ends past 4 min); round 2: 3 sends.
	if err == nil || calls.Load() != 7 || clock.waits() != 1 || clock.Now().Sub(start) > 8*time.Minute {
		t.Fatalf("err %v, calls %d, waits %d", err, calls.Load(), clock.waits())
	}
}

func TestValid(t *testing.T) {
	short := strings.Join(strings.Split(answer, ", ")[:160], ", ")
	for _, c := range []struct {
		text     string
		expected int
		want     bool
	}{
		{answer, 332, true},
		{short, 290, true},  // ceil(290*0.55) = 160
		{short, 292, false}, // ceil(292*0.55) = 161
		{"", 300, false},
	} {
		if got := valid(lmfpd.Output{Text: c.text, ExpectedCount: c.expected}); got != c.want {
			t.Errorf("valid(%d numbers of %d) = %v", len(lmfpd.ParseNumbers(c.text)), c.expected, got)
		}
	}
}

// TestReference loads once, keeps the data for a day, keeps it when a
// refresh fails and waits before retrying a failed first load.
func TestReference(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var loads atomic.Int32
	fail := false
	v := New(func(context.Context) (*Data, error) {
		loads.Add(1)
		if fail {
			return nil, errors.New("offline")
		}
		return &Data{Models: []string{"m"}}, nil
	})
	v.now = func() time.Time { return now }
	if len(v.Models()) != 0 {
		t.Fatal("models before a load")
	}
	for range 2 {
		if _, err := v.reference(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if loads.Load() != 1 {
		t.Fatalf("loads = %d", loads.Load())
	}
	now, fail = now.Add(25*time.Hour), true
	if d, err := v.reference(context.Background()); err != nil || d == nil || loads.Load() != 2 {
		t.Fatalf("stale refresh: %v %v loads %d", d, err, loads.Load())
	}

	cold := New(func(context.Context) (*Data, error) { loads.Add(1); return nil, errors.New("offline") })
	cold.now = v.now
	loads.Store(0)
	for range 2 {
		if _, err := cold.reference(context.Background()); err == nil {
			t.Fatal("no data, no error")
		}
	}
	if loads.Load() != 1 {
		t.Fatalf("retried at once: %d loads", loads.Load())
	}
}

// TestLmfpdOffline runs the real SDK pieces that need no reference data:
// the challenges and the number parsing the detector scores.
func TestLmfpdOffline(t *testing.T) {
	cs, err := lmfpd.GenerateChallenges(challengesPerRound)
	if err != nil || len(cs) != 3 {
		t.Fatalf("challenges: %v %d", err, len(cs))
	}
	counts := map[int]bool{}
	for _, c := range cs {
		if c.Prompt == "" || c.ExpectedCount < 292 || c.ExpectedCount > 332 || counts[c.ExpectedCount] {
			t.Fatalf("challenge = %+v", c)
		}
		counts[c.ExpectedCount] = true
	}
	if _, err := lmfpd.GenerateChallenges(4); err == nil {
		t.Fatal("4 challenges")
	}
	if got := lmfpd.ParseNumbers("Sure! 12, 7, 300, 355\nthanks 9"); !slices.Equal(got, []int{12, 7, 300, 355}) {
		t.Fatalf("ParseNumbers = %v", got)
	}
}

func TestRanking(t *testing.T) {
	r, err := Ranking(scored(lmfpd.AnalysisResult{Model: "a", Score: 1.5, Probability: p(0.7)}))
	if err != nil || len(r.Ranking) != 1 || r.Ranking[0].Model != "a" || *r.Ranking[0].Probability != 0.7 || r.ValidSamples != 3 {
		t.Fatalf("ranking = %+v %v", r, err)
	}
	if _, err := Ranking(&lmfpd.Analysis{Decision: "unscorable"}); err == nil || !strings.Contains(err.Error(), "unscorable") {
		t.Fatalf("unscorable: %v", err)
	}
}

func TestParseBundleModels(t *testing.T) {
	got, err := ParseBundleModels(strings.NewReader(`{"schema":"lmfpd-data-v1","models":[{"id":"gpt-6-astra"},{"id":""},{"id":"claude-x"}]}`))
	if err != nil || !slices.Equal(got, []string{"gpt-6-astra", "claude-x"}) {
		t.Fatalf("models = %v %v", got, err)
	}
	if _, err := ParseBundleModels(strings.NewReader(`{"models":[]}`)); err == nil {
		t.Fatal("no model")
	}
}

// TestNoCacheNeverTouchesDisk: the cache path lmfpd.Load gets can be
// neither read nor created.
func TestNoCacheNeverTouchesDisk(t *testing.T) {
	if !strings.HasPrefix(noCache, "/dev/null/") {
		t.Skip("not a Unix device path")
	}
	if err := writeProbe(noCache); err == nil {
		t.Fatal("the cache path is writable")
	}
}

func writeProbe(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o644)
}
