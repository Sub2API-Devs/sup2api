package ikale

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier/ikale/refdata"
)

func p(v float64) *float64 { return &v }

// builtIn is the real detector on the built-in data, decoded once.
var builtIn = sync.OnceValues(LoadBuiltIn)

func detector(t *testing.T) Analyzer {
	t.Helper()
	d, err := builtIn()
	if err != nil {
		t.Fatal(err)
	}
	return d.Analyzer
}

// analyzer answers the analyses of a round in turn and records the outputs
// it saw; the real detector reads single answers (diagnose).
type analyzer struct {
	real    Analyzer
	mu      sync.Mutex
	answers []*lmfpd.Analysis
	seen    [][]lmfpd.Output
}

func (a *analyzer) Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error) {
	if strict {
		return nil, errors.New("strict")
	}
	if len(outputs) == 1 {
		return a.real.Analyze(outputs, strict)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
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
	return func() (*Data, error) { return &Data{Analyzer: a, BuiltAt: "built"}, nil }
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

// testVerifier verifies with an, the real detector reading single answers,
// on a fake clock.
func testVerifier(t *testing.T, an *analyzer) (*Verifier, *fakeClock) {
	an.real = detector(t)
	v := newVerifier([]string{"gpt-6-astra", "claude-x"}, fixed(an))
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
	v, clock := testVerifier(t, an)
	var calls, inflight, peak atomic.Int32
	probe := func(ctx context.Context, prompt string) (verifier.Answer, error) {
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
			return verifier.Answer{}, errors.New("empty prompt")
		}
		return verifier.Answer{Text: answer, FinishReason: "stop"}, nil
	}
	got, err := v.Verify(context.Background(), "gpt-6-astra", 3, probe)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 9 || peak.Load() > 3 || clock.waits() != 0 {
		t.Fatalf("calls %d peak %d waits %d", calls.Load(), peak.Load(), clock.waits())
	}
	if got.Decision != verifier.DecisionMatched || got.Votes != (verifier.Votes{Matched: 2, LowConfidence: 1}) || got.ReferenceVersion != "built" ||
		got.TopModel != "gpt-6-astra" || got.RoundsCompleted != 2 || got.ProbabilityStatus != verifier.ProbabilityCalibrated ||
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
	v, clock := testVerifier(t, an)
	var mu sync.Mutex
	sent, orderOf := map[string]int{}, map[string]int{}
	var calls, inflight, retryPeak atomic.Int32
	var limits []time.Duration // the budget left each probe was bounded by, -1 for none
	probe := func(ctx context.Context, prompt string) (verifier.Answer, error) {
		mu.Lock()
		limit, ok := verifier.ProbeLimit(ctx)
		limits = append(limits, map[bool]time.Duration{true: limit, false: -1}[ok])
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
			return verifier.Answer{}, overloaded
		case n <= 2 && order == 2:
			return verifier.Answer{Text: "1, 2, 3"}, nil // too few numbers, twice
		}
		return verifier.Answer{Text: answer, FinishReason: "stop"}, nil
	}
	got, err := v.Verify(context.Background(), "gpt-6.1-sol", 1, probe)
	if err != nil {
		t.Fatal(err)
	}
	if got.Decision != verifier.DecisionMatched || got.ProbabilityStatus != verifier.ProbabilityCalibrated || got.ValidSamples != 3 || got.Message != "" {
		t.Fatalf("verdict = %+v", got)
	}
	// The trace keeps every send: the overloaded one, the two short answers
	// the detector refused, and the answers it accepted.
	samples := got.Rounds[0].Samples
	attempts := []int{len(samples[0].Attempts), len(samples[1].Attempts), len(samples[2].Attempts)}
	slices.Sort(attempts)
	if !slices.Equal(attempts, []int{1, 2, 3}) || got.Rounds[0].Analysis != "scored" || got.Rounds[0].Vote != verifier.DecisionMatched {
		t.Fatalf("trace = %+v", got.Rounds[0])
	}
	for _, sm := range samples {
		last := sm.Attempts[len(sm.Attempts)-1]
		if last.Diagnostic == nil || !last.Diagnostic.Accepted || last.FinishReason != "stop" || sm.ExpectedCount < 292 {
			t.Fatalf("sample = %+v", sm)
		}
		for _, a := range sm.Attempts[:len(sm.Attempts)-1] {
			if a.ErrorCode == "" && (a.Diagnostic == nil || a.Diagnostic.Accepted || a.Diagnostic.MinimumNumbers < 80 || a.Text != "1, 2, 3") {
				t.Fatalf("refused attempt = %+v %+v", a, a.Diagnostic)
			}
			if a.ErrorCode != "" && (a.ErrorCode != "server_is_overloaded" || a.Status != 200 || a.Diagnostic != nil) {
				t.Fatalf("failed attempt = %+v", a)
			}
		}
	}
	// The first sends have no bound; each re-send is bounded by the budget
	// left, less as the waits go by.
	if !slices.Equal(limits[:3], []time.Duration{-1, -1, -1}) || slices.ContainsFunc(limits[3:], func(d time.Duration) bool {
		return d <= 0 || d >= verifier.DefaultRetry.Budget
	}) {
		t.Fatalf("probe limits = %v", limits)
	}
	if calls.Load() != 6 || retryPeak.Load() != 1 || clock.waits() != 3 {
		t.Fatalf("calls %d, re-sends at once %d, waits %v", calls.Load(), retryPeak.Load(), clock.sleeps)
	}
	if slices.ContainsFunc(an.seen[0], func(o lmfpd.Output) bool { return !diagnose(an.real, o).Accepted }) {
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
	v, clock := testVerifier(t, an)
	var calls atomic.Int32
	probe := func(context.Context, string) (verifier.Answer, error) {
		if calls.Add(1) == 1 {
			return verifier.Answer{Text: answer, FinishReason: "stop"}, nil
		}
		return verifier.Answer{}, overloaded
	}
	got, err := v.Verify(context.Background(), "gpt-6-astra", 1, probe)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 7 || clock.waits() != 4 {
		t.Fatalf("calls %d waits %d", calls.Load(), clock.waits())
	}
	if got.Decision != verifier.DecisionInsufficient || got.TopModel != "gpt-5.6-luna" || got.TopProbability != 0 || got.ValidSamples != 1 ||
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
		v, clock := testVerifier(t, &analyzer{})
		var calls atomic.Int32
		_, err := v.Verify(context.Background(), "m", 2, func(context.Context, string) (verifier.Answer, error) {
			calls.Add(1)
			return verifier.Answer{}, failure
		})
		if err == nil || !strings.Contains(err.Error(), "round 2: no answer") || calls.Load() != 6 || clock.waits() != 0 {
			t.Fatalf("%v: err %v, calls %d, waits %d", failure, err, calls.Load(), clock.waits())
		}
	}
}

// TestVerifyRetryBudget: no re-send starts past its round's budget, which
// begins when the round's first sends ended; the next round has a budget of
// its own.
func TestVerifyRetryBudget(t *testing.T) {
	v, clock := testVerifier(t, &analyzer{})
	var calls atomic.Int32
	probe := func(context.Context, string) (verifier.Answer, error) {
		calls.Add(1)
		clock.advance(3 * time.Minute)
		return verifier.Answer{}, &verifier.ProbeError{StatusCode: 529, Code: "overloaded_error"}
	}
	_, err := v.Verify(context.Background(), "m", 2, probe)
	// Each round: 3 sends, then two re-sends of the first challenge (the
	// second starts about 3 min into the 4-minute budget); the next
	// challenge's wait would end past the budget.
	if err == nil || calls.Load() != 10 || clock.waits() != 4 {
		t.Fatalf("err %v, calls %d, waits %d", err, calls.Load(), clock.waits())
	}
}

// TestVerifyRetryBudgetPerRound: an answer that would not stop uses up the
// first round's re-send budget; the second round still sends its
// overloaded challenge again and ranks on three valid answers.
func TestVerifyRetryBudgetPerRound(t *testing.T) {
	an := &analyzer{answers: []*lmfpd.Analysis{
		{Decision: "partial", UsedOutputs: 2, Results: []lmfpd.AnalysisResult{{Model: "gpt-6-astra", Score: 1}}},
		scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 2, Probability: p(0.95)}),
	}}
	v, clock := testVerifier(t, an)
	var mu sync.Mutex
	sent := map[string]int{}
	var stuck, busy string // the first challenge of round 1 and of round 2
	var resendLimits []time.Duration
	probe := func(ctx context.Context, prompt string) (verifier.Answer, error) {
		mu.Lock()
		sent[prompt]++
		n := sent[prompt]
		switch {
		case stuck == "":
			stuck = prompt
		case busy == "" && n == 1 && len(sent) == 4:
			busy = prompt
		}
		isStuck, isBusy := prompt == stuck, prompt == busy
		limit, bounded := verifier.ProbeLimit(ctx)
		if isBusy && n > 1 {
			resendLimits = append(resendLimits, limit)
		}
		mu.Unlock()
		switch {
		case isStuck:
			// Runs until it is cut: the probe's 3 minutes, a re-send its
			// round's budget left.
			d := 3 * time.Minute
			if bounded {
				d = limit
			}
			clock.advance(d)
			return verifier.Answer{}, &verifier.ProbeError{Code: "probe_timeout", Message: "cut"}
		case isBusy && n == 1:
			return verifier.Answer{}, overloaded
		}
		return verifier.Answer{Text: answer, FinishReason: "stop"}, nil
	}
	got, err := v.Verify(context.Background(), "gpt-6-astra", 2, probe)
	if err != nil {
		t.Fatal(err)
	}
	if sent[stuck] < 2 || sent[busy] != 2 {
		t.Fatalf("sends: stuck %d, overloaded %d", sent[stuck], sent[busy])
	}
	if len(resendLimits) != 1 || resendLimits[0] <= 0 || resendLimits[0] > verifier.DefaultRetry.Budget {
		t.Fatalf("round 2 re-send limits = %v", resendLimits)
	}
	if len(got.Rounds) != 2 || got.Rounds[1].ValidSamples != 3 || got.Rounds[1].Vote != verifier.DecisionMatched {
		t.Fatalf("rounds = %+v", got.Rounds)
	}
	if len(an.seen) != 2 || slices.ContainsFunc(an.seen[1], func(o lmfpd.Output) bool { return !diagnose(an.real, o).Accepted }) {
		t.Fatalf("round 2 analyzed %+v", an.seen)
	}
}

// TestDiagnoseFollowsSDK: whether an answer is re-sent is the detector's
// call: at least max(80, ceil(0.55 x expected)) numbers in SDK v0.2.2.
func TestDiagnoseFollowsSDK(t *testing.T) {
	det := detector(t)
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
		d := diagnose(det, lmfpd.Output{Text: c.text, ExpectedCount: c.expected})
		if d == nil || d.Accepted != c.want {
			t.Errorf("diagnose(%d numbers of %d) = %+v", len(lmfpd.ParseNumbers(c.text)), c.expected, d)
		}
	}
	if d := diagnose(det, lmfpd.Output{Text: answer}); d != nil {
		t.Errorf("no expected count: %+v", d)
	}
}

// TestBuiltInData: the data built into the plugin is the one version.json
// names, loads, and scores three answers.
func TestBuiltInData(t *testing.T) {
	info := refdata.Info()
	sum := sha256.Sum256(refdata.Detector)
	if hex.EncodeToString(sum[:]) != info.CompressedSHA256 || len(refdata.Detector) != info.CompressedBytes || info.BuiltAt == "" ||
		!bytes.Contains(refdata.Bundle, []byte(info.DetectorSHA256)) {
		t.Fatalf("version.json %+v does not describe the data", info)
	}
	d, err := builtIn()
	if err != nil || d.BuiltAt != info.BuiltAt {
		t.Fatalf("load: %v, built_at %q", err, d.BuiltAt)
	}
	v := New()
	if models := v.Models(); len(models) < 10 || !slices.Contains(models, "gpt-6-astra") {
		t.Fatalf("models = %v", models)
	}
	a, err := d.Analyzer.Analyze([]lmfpd.Output{{Text: answer, ExpectedCount: 332}, {Text: answer, ExpectedCount: 320}, {Text: answer, ExpectedCount: 300}}, false)
	if err != nil || len(a.Diagnostics) != 3 || !a.Diagnostics[2].Accepted {
		t.Fatalf("analysis = %+v %v", a, err)
	}
	if _, err := lmfpd.LoadBundle(refdata.Bundle, refdata.Detector[:len(refdata.Detector)-1]); err == nil {
		t.Fatal("a cut detector loaded")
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

// TestVerifyKeepsRoundsWhenCancelled: a run whose context ends between
// rounds still returns the rounds it ran, with the context's error.
func TestVerifyKeepsRoundsWhenCancelled(t *testing.T) {
	an := &analyzer{answers: []*lmfpd.Analysis{scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 2, Probability: p(0.97)})}}
	v, _ := testVerifier(t, an)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	probe := func(context.Context, string) (verifier.Answer, error) {
		if calls.Add(1) == 3 {
			cancel() // the run ends once the first round has its answers
		}
		return verifier.Answer{Text: answer, FinishReason: "stop"}, nil
	}
	got, err := v.Verify(ctx, "gpt-6-astra", 3, probe)
	if !errors.Is(err, context.Canceled) || len(got.Rounds) != 1 || got.Rounds[0].Vote != verifier.DecisionMatched ||
		got.ReferenceVersion != "built" || calls.Load() != 3 {
		t.Fatalf("verdict = %+v, err %v, calls %d", got, err, calls.Load())
	}
}
