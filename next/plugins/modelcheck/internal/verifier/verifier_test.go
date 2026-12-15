package verifier

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

type stub struct{ id string }

func (s stub) ID() string                   { return s.id }
func (s stub) Name() manifest.LocalizedText { return manifest.LocalizedText{"en": s.id} }
func (s stub) Models() []string             { return nil }
func (s stub) Verify(context.Context, string, int, ProbeFunc) (Verdict, error) {
	return Verdict{}, nil
}

func TestRegistry(t *testing.T) {
	r := NewRegistry(stub{"b"}, stub{"a"})
	r.Register(stub{"b"})
	var ids []string
	for _, v := range r.List() {
		ids = append(ids, v.ID())
	}
	if len(ids) != 2 || ids[0] != "b" || ids[1] != "a" {
		t.Fatalf("list = %v", ids)
	}
	if !r.Has("a") || r.Has("c") {
		t.Fatal("has")
	}
	if _, err := r.Get("c"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("get c = %v", err)
	}
}

func TestClampRounds(t *testing.T) {
	for in, want := range map[int]int{0: 3, -2: 1, 1: 1, 5: 5, 9: 5} {
		if got := ClampRounds(in); got != want {
			t.Errorf("ClampRounds(%d) = %d", in, got)
		}
	}
}

func p(v float64) *float64 { return &v }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// TestAggregateCalibrated averages the probabilities of the calibrated
// rounds and orders by them.
func TestAggregateCalibrated(t *testing.T) {
	rounds := [][]Ranked{
		{{Model: "gpt-6-astra", Score: 3, Probability: p(0.9)}, {Model: "gpt-6.1-terra", Score: 2, Probability: p(0.08)}, {Model: "x", Score: 1, Probability: p(0.02)}},
		{{Model: "gpt-6.1-terra", Score: 3, Probability: p(0.5)}, {Model: "gpt-6-astra", Score: 2, Probability: p(0.4)}, {Model: "x", Score: 1, Probability: p(0.1)}},
		nil, // a round without a ranking does not count
		{{Model: "gpt-6-astra", Score: 4, Probability: p(0.95)}, {Model: "y", Score: 1, Probability: p(0.05)}},
	}
	v, ok := Aggregate(" GPT-6.1-SOL ", rounds)
	if !ok || v.RoundsCompleted != 3 || v.ProbabilityStatus != ProbabilityCalibrated {
		t.Fatalf("verdict = %+v", v)
	}
	if v.TopModel != "gpt-6-astra" || !near(v.TopProbability, 0.75) || v.Matched {
		t.Fatalf("top = %s %v matched %v", v.TopModel, v.TopProbability, v.Matched)
	}
	if len(v.TopCandidates) != 3 || v.TopCandidates[1].Model != "gpt-6.1-terra" || !near(v.TopCandidates[1].Probability, 0.58/3) ||
		!near(v.TopCandidates[0].Score, 3) {
		t.Fatalf("candidates = %+v", v.TopCandidates)
	}
	if v, _ := Aggregate("Gpt-6-Astra", rounds); !v.Matched {
		t.Fatal("same model, other case, not matched")
	}
}

// TestAggregateUncalibrated votes on the rankings when no round has a
// probability.
func TestAggregateUncalibrated(t *testing.T) {
	rounds := [][]Ranked{
		{{Model: "a", Score: 2}, {Model: "b", Score: 1}},
		{{Model: "b", Score: 2}, {Model: "a", Score: 1}},
		{{Model: "a", Score: 3}, {Model: "b", Score: 1}},
	}
	v, ok := Aggregate("a", rounds)
	if !ok || v.ProbabilityStatus != ProbabilityUncalibrated || v.TopModel != "a" || !v.Matched {
		t.Fatalf("verdict = %+v", v)
	}
	// a: 1 + .5 + 1 = 2.5 votes, b: .5 + 1 + .5 = 2; shares of 4.5.
	if !near(v.TopProbability, 2.5/4.5) || !near(v.TopCandidates[1].Probability, 2/4.5) {
		t.Fatalf("candidates = %+v", v.TopCandidates)
	}
	if _, ok := Aggregate("a", [][]Ranked{nil, {}}); ok {
		t.Fatal("no ranking aggregated")
	}
}
