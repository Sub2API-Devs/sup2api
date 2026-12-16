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

func ranked(rs ...[]Ranked) []Round {
	out := make([]Round, len(rs))
	for i, r := range rs {
		out[i] = Round{Ranking: r, ValidSamples: 3}
		if len(r) > 0 && r[0].Probability == nil {
			out[i].ValidSamples = 2
		}
	}
	return out
}

// TestAggregateCalibrated averages the probabilities of the calibrated
// rounds and orders by them.
func TestAggregateCalibrated(t *testing.T) {
	rounds := ranked(
		[]Ranked{{Model: "gpt-6-astra", Score: 3, Probability: p(0.9)}, {Model: "gpt-6.1-terra", Score: 2, Probability: p(0.08)}, {Model: "x", Score: 1, Probability: p(0.02)}},
		[]Ranked{{Model: "gpt-6.1-terra", Score: 3, Probability: p(0.5)}, {Model: "gpt-6-astra", Score: 2, Probability: p(0.4)}, {Model: "x", Score: 1, Probability: p(0.1)}},
		nil, // a round without a ranking does not count
		[]Ranked{{Model: "gpt-6-astra", Score: 4, Probability: p(0.95)}, {Model: "y", Score: 1, Probability: p(0.05)}},
	)
	v, ok := Aggregate(" GPT-6.1-TERRA ", rounds)
	if !ok || v.RoundsCompleted != 3 || v.ProbabilityStatus != ProbabilityCalibrated || v.Insufficient || v.ValidSamples != 3 {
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
	// gpt-6-astra and gpt-6.1-sol are one model to the fingerprint.
	if v, _ := Aggregate(" GPT-6.1-SOL ", rounds); !v.Matched {
		t.Fatal("equivalent model not matched")
	}
}

func TestEquivalent(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"gpt-6-astra", "gpt-6.1-sol", true},
		{"GPT-6.1-SOL", " gpt-6-astra", true},
		{"gpt-6-astra", "gpt-6-astra", true},
		{"gpt-6-astra", "gpt-6.1-terra", false},
		{"gpt-6.1-sol", "gpt-6-sol", false},
	} {
		if got := Equivalent(c.a, c.b); got != c.want {
			t.Errorf("Equivalent(%q, %q) = %v", c.a, c.b, got)
		}
	}
	// The rules compare names only: equivalence is for verdicts.
	if SameModel("gpt-6-astra", "gpt-6.1-sol") {
		t.Error("SameModel follows the equivalence")
	}
}

// TestAggregateInsufficient: without a calibrated round the vote orders the
// candidates, which carry no probability, and nothing is judged.
func TestAggregateInsufficient(t *testing.T) {
	rounds := ranked(
		[]Ranked{{Model: "a", Score: 2}, {Model: "b", Score: 1}},
		[]Ranked{{Model: "b", Score: 2}, {Model: "a", Score: 1}},
		[]Ranked{{Model: "a", Score: 3}, {Model: "b", Score: 1}},
	)
	rounds[1].ValidSamples = 1
	v, ok := Aggregate("a", rounds)
	if !ok || v.ProbabilityStatus != ProbabilityUncalibrated || !v.Insufficient || v.Matched || v.TopModel != "a" ||
		v.TopProbability != 0 || v.ValidSamples != 2 || v.RoundsCompleted != 3 {
		t.Fatalf("verdict = %+v", v)
	}
	if len(v.TopCandidates) != 2 || v.TopCandidates[1].Model != "b" || v.TopCandidates[0].Probability != 0 || v.TopCandidates[1].Probability != 0 {
		t.Fatalf("candidates = %+v", v.TopCandidates)
	}
	if _, ok := Aggregate("a", []Round{{}, {Ranking: []Ranked{}}}); ok {
		t.Fatal("no ranking aggregated")
	}
}
