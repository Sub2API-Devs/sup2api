package verifier

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"unicode/utf8"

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
// rounds for the candidates, and judges by the vote of the rounds.
func TestAggregateCalibrated(t *testing.T) {
	rounds := ranked(
		[]Ranked{{Model: "gpt-6-astra", Score: 3, Probability: p(0.9)}, {Model: "gpt-6.1-terra", Score: 2, Probability: p(0.08)}, {Model: "x", Score: 1, Probability: p(0.02)}},
		[]Ranked{{Model: "gpt-6.1-terra", Score: 3, Probability: p(0.5)}, {Model: "gpt-6-astra", Score: 2, Probability: p(0.4)}, {Model: "x", Score: 1, Probability: p(0.1)}},
		nil, // a round without a ranking votes low_confidence
		[]Ranked{{Model: "gpt-6-astra", Score: 4, Probability: p(0.95)}, {Model: "y", Score: 1, Probability: p(0.05)}},
	)
	v, ok := Aggregate(" GPT-6.1-TERRA ", rounds)
	if !ok || v.RoundsCompleted != 3 || v.ProbabilityStatus != ProbabilityCalibrated || v.ValidSamples != 3 {
		t.Fatalf("verdict = %+v", v)
	}
	// Two of four rounds say gpt-6-astra at 75% or more: not a majority.
	if v.Decision != DecisionLowConfidence || v.Votes != (Votes{Mismatched: 2, LowConfidence: 2, MismatchModel: "gpt-6-astra", MismatchProbability: 0.95}) {
		t.Fatalf("decision %s votes %+v", v.Decision, v.Votes)
	}
	if v.TopModel != "gpt-6-astra" || !near(v.TopProbability, 0.75) {
		t.Fatalf("top = %s %v", v.TopModel, v.TopProbability)
	}
	if len(v.TopCandidates) != 3 || v.TopCandidates[1].Model != "gpt-6.1-terra" || !near(v.TopCandidates[1].Probability, 0.58/3) ||
		!near(v.TopCandidates[0].Score, 3) {
		t.Fatalf("candidates = %+v", v.TopCandidates)
	}
	want := []string{DecisionMismatched, DecisionLowConfidence, DecisionLowConfidence, DecisionMismatched}
	for i, r := range v.Rounds {
		if r.Vote != want[i] {
			t.Fatalf("round %d vote %s, want %s", i, r.Vote, want[i])
		}
	}
	if v.Rounds[0].TopModel != "gpt-6-astra" || *v.Rounds[0].TopProbability != 0.9 || v.Rounds[2].TopModel != "" {
		t.Fatalf("traces = %+v", v.Rounds)
	}
	// gpt-6-astra and gpt-6.1-sol are one model to the fingerprint.
	for _, claim := range []string{"Gpt-6-Astra", " GPT-6.1-SOL "} {
		if v, _ := Aggregate(claim, rounds); v.Votes.Matched != 2 || v.Decision != DecisionLowConfidence {
			t.Fatalf("%s: %+v", claim, v.Votes)
		}
		if v, _ := Aggregate(claim, append(rounds[:1:1], rounds[3])); v.Decision != DecisionMatched {
			t.Fatalf("%s: equivalent model not matched: %s", claim, v.Decision)
		}
	}
}

// TestRoundVoteThreshold: a round judges at 75% exactly, not below.
func TestRoundVoteThreshold(t *testing.T) {
	for _, c := range []struct {
		top  string
		prob *float64
		want string
	}{
		{"a", p(0.75), DecisionMatched},
		{"b", p(0.75), DecisionMismatched},
		{"a", p(0.7499), DecisionLowConfidence},
		{"b", p(0.7499), DecisionLowConfidence},
		{"a", nil, DecisionLowConfidence}, // partial: no probability
	} {
		r := Round{Ranking: []Ranked{{Model: c.top, Probability: c.prob}}}
		if got := r.Vote("a"); got != c.want {
			t.Errorf("%s at %v: %s, want %s", c.top, c.prob, got, c.want)
		}
	}
	if got := (Round{}).Vote("a"); got != DecisionLowConfidence {
		t.Errorf("no ranking: %s", got)
	}
}

// TestAggregateVotes: the decision is a majority of the rounds run.
func TestAggregateVotes(t *testing.T) {
	match := []Ranked{{Model: "a", Probability: p(0.9)}, {Model: "b", Probability: p(0.1)}}
	mismatch := []Ranked{{Model: "b", Probability: p(0.8)}, {Model: "a", Probability: p(0.2)}}
	low := []Ranked{{Model: "a", Probability: p(0.6)}, {Model: "b", Probability: p(0.4)}}
	partial := []Ranked{{Model: "a"}, {Model: "b"}}
	for _, c := range []struct {
		name   string
		rounds []Round
		want   string
		votes  Votes
	}{
		{"2 match 1 partial", ranked(match, match, partial), DecisionMatched, Votes{Matched: 2, LowConfidence: 1}},
		{"2 match 1 failed", ranked(match, nil, match), DecisionMatched, Votes{Matched: 2, LowConfidence: 1}},
		{"1 match 1 mismatch 1 low", ranked(match, mismatch, low), DecisionLowConfidence, Votes{Matched: 1, Mismatched: 1, LowConfidence: 1, MismatchModel: "b", MismatchProbability: 0.8}},
		{"2 mismatch 1 match", ranked(mismatch, match, mismatch), DecisionMismatched, Votes{Matched: 1, Mismatched: 2, MismatchModel: "b", MismatchProbability: 0.8}},
		{"1 match 2 failed", ranked(match, nil, nil), DecisionLowConfidence, Votes{Matched: 1, LowConfidence: 2}},
		{"3 low", ranked(low, low, low), DecisionLowConfidence, Votes{LowConfidence: 3}},
		{"1 of 1", ranked(match), DecisionMatched, Votes{Matched: 1}},
		{"2 of 4", ranked(match, match, low, low), DecisionLowConfidence, Votes{Matched: 2, LowConfidence: 2}},
		{"3 of 5", ranked(match, low, match, nil, match), DecisionMatched, Votes{Matched: 3, LowConfidence: 2}},
		{"partial only", ranked(partial, partial, nil), DecisionInsufficient, Votes{LowConfidence: 3}},
	} {
		v, ok := Aggregate("a", c.rounds)
		if !ok || v.Decision != c.want || v.Votes != c.votes || len(v.Rounds) != len(c.rounds) || v.Votes.Rounds() != len(c.rounds) {
			t.Errorf("%s: %s %+v (ok %v)", c.name, v.Decision, v.Votes, ok)
		}
	}
}

// TestMismatchModel: the mismatched rounds name the model with the most
// votes, a tie going to the higher round probability, whatever the mean
// ranking's top (TopModel).
func TestMismatchModel(t *testing.T) {
	b := func(prob float64) []Ranked {
		return []Ranked{{Model: "b", Probability: p(prob)}, {Model: "a", Probability: p(1 - prob)}}
	}
	c := func(prob float64) []Ranked {
		return []Ranked{{Model: "c", Probability: p(prob)}, {Model: "a", Probability: p(1 - prob)}}
	}
	match := []Ranked{{Model: "a", Probability: p(0.99)}}
	for _, tc := range []struct {
		name   string
		rounds []Round
		model  string
		prob   float64
	}{
		{"most votes", ranked(b(0.8), c(0.99), b(0.76)), "b", 0.8},
		{"a tie to the higher probability", ranked(b(0.8), c(0.9), match), "c", 0.9},
		{"no mismatched round", ranked(match, match, match), "", 0},
	} {
		v, ok := Aggregate("a", tc.rounds)
		if !ok || v.Votes.MismatchModel != tc.model || !near(v.Votes.MismatchProbability, tc.prob) {
			t.Errorf("%s: %+v", tc.name, v.Votes)
		}
	}
	// The mean ranking may put another model first: TopModel keeps it.
	cb := []Ranked{{Model: "c", Probability: p(0.76)}, {Model: "b", Probability: p(0.24)}}
	lowB := []Ranked{{Model: "b", Probability: p(0.74)}, {Model: "a", Probability: p(0.26)}}
	v, _ := Aggregate("a", ranked(cb, cb, lowB, lowB))
	if v.TopModel != "b" || v.Votes.MismatchModel != "c" || v.Votes.Mismatched != 2 {
		t.Errorf("top %s mismatch %s", v.TopModel, v.Votes.MismatchModel)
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
	if !ok || v.ProbabilityStatus != ProbabilityUncalibrated || v.Decision != DecisionInsufficient || v.TopModel != "a" ||
		v.TopProbability != 0 || v.ValidSamples != 2 || v.RoundsCompleted != 3 {
		t.Fatalf("verdict = %+v", v)
	}
	if len(v.TopCandidates) != 2 || v.TopCandidates[1].Model != "b" || v.TopCandidates[0].Probability != 0 || v.TopCandidates[1].Probability != 0 {
		t.Fatalf("candidates = %+v", v.TopCandidates)
	}
	if v, ok := Aggregate("a", []Round{{}, {Ranking: []Ranked{}}}); ok || len(v.Rounds) != 2 || v.Votes.LowConfidence != 2 {
		t.Fatalf("no ranking aggregated: %v %+v", ok, v)
	}
}

func TestNewAttempt(t *testing.T) {
	a := NewAttempt(Answer{Text: "1, 2", FinishReason: "stop", OutputTokens: 9}, nil)
	if a.Text != "1, 2" || a.TextBytes != 4 || a.FinishReason != "stop" || a.OutputTokens != 9 || a.Error != "" {
		t.Fatalf("attempt = %+v", a)
	}
	a = NewAttempt(Answer{FinishReason: "length"}, &ProbeError{StatusCode: 200, Code: "incomplete_answer", Message: "cut"})
	if a.Status != 200 || a.ErrorCode != "incomplete_answer" || a.Error != "cut" || a.FinishReason != "length" {
		t.Fatalf("failed attempt = %+v", a)
	}
	if a = NewAttempt(Answer{}, errors.New("probe: gone")); a.Error != "probe: gone" || a.ErrorCode != "" {
		t.Fatalf("plain error = %+v", a)
	}
	long := strings.Repeat("é", MaxStoredText) // 2 bytes each
	if a = NewAttempt(Answer{Text: long}, nil); len(a.Text) != MaxStoredText || a.TextBytes != 2*MaxStoredText || !utf8.ValidString(a.Text) {
		t.Fatalf("clipped to %d of %d", len(a.Text), a.TextBytes)
	}
	if got := Clip("aé", 2); got != "a" {
		t.Fatalf("Clip = %q", got)
	}
}
