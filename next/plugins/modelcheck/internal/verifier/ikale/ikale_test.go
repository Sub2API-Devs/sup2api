package ikale

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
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

func scored(results ...lmfpd.AnalysisResult) *lmfpd.Analysis {
	return &lmfpd.Analysis{Decision: "scored", Results: results}
}

func fixed(a Analyzer) LoadFunc {
	return func(context.Context) (*Data, error) {
		return &Data{Analyzer: a, Models: []string{"gpt-6-astra", "claude-x"}}, nil
	}
}

// TestVerifyRounds runs three rounds of three challenges each, at most
// three at once, and aggregates the rankings.
func TestVerifyRounds(t *testing.T) {
	an := &analyzer{answers: []*lmfpd.Analysis{
		scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 2, Probability: p(0.9)}, lmfpd.AnalysisResult{Model: "claude-x", Score: 1, Probability: p(0.1)}),
		{Decision: "not_model", Evidence: lmfpd.Evidence{Reason: "not like a model"}},
		scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 3, Probability: p(0.8)}, lmfpd.AnalysisResult{Model: "claude-x", Score: 1, Probability: p(0.2)}),
	}}
	v := New(fixed(an))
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
		return "1, 2, 3", nil
	}
	got, err := v.Verify(context.Background(), "gpt-6-astra", 3, probe)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 9 || peak.Load() > 3 {
		t.Fatalf("calls %d peak %d", calls.Load(), peak.Load())
	}
	if !got.Matched || got.TopModel != "gpt-6-astra" || got.RoundsCompleted != 2 || got.ProbabilityStatus != verifier.ProbabilityCalibrated ||
		!strings.Contains(got.Message, "round 2: not ranked (not_model)") {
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

// TestVerifyFailedProbes: a round whose probes all fail does not rank; a
// round with a failed probe is analyzed on what answered.
func TestVerifyFailedProbes(t *testing.T) {
	an := &analyzer{answers: []*lmfpd.Analysis{
		{Decision: "partial", Results: []lmfpd.AnalysisResult{{Model: "claude-x", Score: 1}}},
	}}
	v := New(fixed(an))
	var n atomic.Int32
	probe := func(context.Context, string) (string, error) {
		if n.Add(1) == 1 {
			return "4 5 6", nil
		}
		return "", errors.New("HTTP 502")
	}
	got, err := v.Verify(context.Background(), "gpt-6-astra", 2, probe)
	if err != nil {
		t.Fatal(err)
	}
	if got.Matched || got.TopModel != "claude-x" || got.ProbabilityStatus != verifier.ProbabilityUncalibrated || got.RoundsCompleted != 1 ||
		!strings.Contains(got.Message, "round 2: no answer: HTTP 502") {
		t.Fatalf("verdict = %+v", got)
	}
	empty := slices.IndexFunc(an.seen[0], func(o lmfpd.Output) bool { return o.Text == "" })
	if len(an.seen[0]) != 3 || empty < 0 {
		t.Fatalf("outputs = %+v", an.seen[0])
	}
	if _, err := v.Verify(context.Background(), "m", 1, func(context.Context, string) (string, error) { return "", errors.New("down") }); err == nil ||
		!strings.Contains(err.Error(), "down") {
		t.Fatalf("all failed: %v", err)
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
	if err != nil || len(r) != 1 || r[0].Model != "a" || *r[0].Probability != 0.7 {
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
