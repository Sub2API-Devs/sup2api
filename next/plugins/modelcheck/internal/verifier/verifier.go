// Package verifier is the pluggable part of model verification: a Verifier
// sends its own prompts to an account through a ProbeFunc and tells which
// model most probably answered. The Registry holds the verifiers the plugin
// offers; the first is Ikale's digital fingerprint (package ikale).
package verifier

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// Rounds bounds and default of one verification.
const (
	MinRounds     = 1
	MaxRounds     = 5
	DefaultRounds = 3
	// TopCandidates is how many candidates a verdict keeps.
	TopCandidates = 3
)

// Threshold is the calibrated probability a round's top candidate needs for
// the round to judge the claim, matched or mismatched: the 75% of the Ikale
// site, below which it says the confidence is too low.
const Threshold = 0.75

// Decisions: of one round (matched, mismatched, low_confidence) and of a
// verdict (all four).
const (
	DecisionMatched    = "matched"
	DecisionMismatched = "mismatched"
	// DecisionLowConfidence: a round without a calibrated probability of at
	// least Threshold (or that could not rank); a verdict whose rounds were
	// calibrated but did not reach a majority either way. It judges nothing.
	DecisionLowConfidence = "low_confidence"
	// DecisionInsufficient: a verdict none of whose rounds was calibrated.
	DecisionInsufficient = "insufficient"
)

// Probability statuses of a verdict.
const (
	// ProbabilityCalibrated: TopProbability is the mean calibrated
	// probability of the rounds that had one (shown for reference only:
	// the decision is the vote of the rounds).
	ProbabilityCalibrated = "reference_calibrated"
	// ProbabilityUncalibrated: no round was calibrated (none had enough
	// valid answers); the candidates are ordered by a vote on the rounds'
	// rankings and carry no probability.
	ProbabilityUncalibrated = "uncalibrated"
)

// Answer is what a probe got back. FinishReason and the token counts are
// kept for the history; they may be empty.
type Answer struct {
	Text         string
	FinishReason string
	InputTokens  int64
	OutputTokens int64
}

// ProbeFunc sends one prompt to the account on the claimed model and
// returns its answer. A failed exchange is an error; one the upstream
// answered is a *ProbeError, which tells whether a re-send may pass
// (Retryable). The Answer may carry the finish reason and tokens of a
// failed probe too.
type ProbeFunc func(ctx context.Context, prompt string) (Answer, error)

type probeLimitKey struct{}

// WithProbeLimit bounds the probes sent with ctx to d (a re-send, by what
// is left of the retry budget); the ProbeFunc reads it (ProbeLimit).
func WithProbeLimit(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, probeLimitKey{}, d)
}

// ProbeLimit is the bound WithProbeLimit put on ctx, false without one.
func ProbeLimit(ctx context.Context) (time.Duration, bool) {
	d, ok := ctx.Value(probeLimitKey{}).(time.Duration)
	return d, ok
}

// Candidate is one model of a verdict's ranking.
type Candidate struct {
	Model       string  `json:"model"`
	Probability float64 `json:"probability"`
	Score       float64 `json:"score"`
}

// Votes count the decisions of the rounds of a verdict; together they are
// the rounds run (the configured number).
type Votes struct {
	Matched       int `json:"matched"`
	Mismatched    int `json:"mismatched"`
	LowConfidence int `json:"low_confidence"`
	// MismatchModel is the model the mismatched rounds named most often
	// (their top candidate; a tie goes to the higher round probability),
	// MismatchProbability that round probability; empty without such a
	// round. TopModel stays the mean ranking's top.
	MismatchModel       string  `json:"mismatch_model,omitempty"`
	MismatchProbability float64 `json:"mismatch_probability,omitempty"`
}

// Rounds is how many rounds voted.
func (v Votes) Rounds() int { return v.Matched + v.Mismatched + v.LowConfidence }

// Verdict is the outcome of one verification.
type Verdict struct {
	// Decision is one of the Decision constants.
	Decision          string
	TopModel          string
	TopProbability    float64
	ProbabilityStatus string
	TopCandidates     []Candidate
	RoundsCompleted   int
	// ValidSamples is the most valid answers one ranked round had.
	ValidSamples int
	Votes        Votes
	// ReferenceVersion names the reference data the answers were scored
	// with (Ikale: its built_at).
	ReferenceVersion string
	// Rounds is what every round sent and got, for the history.
	Rounds []RoundTrace
	// Message explains a partial outcome (rounds that failed), or is empty.
	Message string
}

// Verifier is one way of verifying a model.
type Verifier interface {
	// ID is the stable id stored in the configuration and the results.
	ID() string
	Name() manifest.LocalizedText
	// Models are the models the verifier can recognize (may be empty
	// until its reference data is loaded).
	Models() []string
	// Verify runs rounds rounds (MinRounds..MaxRounds) of the verifier's
	// prompts through probe and judges the answers against claimedModel.
	// It re-sends the prompts that failed for a passing reason or got too
	// few valid answers (within DefaultRetry). An error means no round
	// produced a ranking, or ctx ended before the last round; the verdict
	// then still carries ReferenceVersion and the Rounds that ran.
	Verify(ctx context.Context, claimedModel string, rounds int, probe ProbeFunc) (Verdict, error)
}

// ErrUnknown is returned for a verifier id that is not registered.
var ErrUnknown = errors.New("unknown verifier")

// Registry holds the verifiers by id, in registration order.
type Registry struct {
	mu    sync.RWMutex
	order []string
	byID  map[string]Verifier
}

// NewRegistry returns a registry holding vs.
func NewRegistry(vs ...Verifier) *Registry {
	r := &Registry{byID: map[string]Verifier{}}
	for _, v := range vs {
		r.Register(v)
	}
	return r
}

// Register adds v, replacing a verifier with the same id.
func (r *Registry) Register(v Verifier) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byID[v.ID()]; !ok {
		r.order = append(r.order, v.ID())
	}
	r.byID[v.ID()] = v
}

// Get returns the verifier id, or ErrUnknown.
func (r *Registry) Get(id string) (Verifier, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if v, ok := r.byID[id]; ok {
		return v, nil
	}
	return nil, fmt.Errorf("%w %q", ErrUnknown, id)
}

// Has reports whether id is registered.
func (r *Registry) Has(id string) bool {
	_, err := r.Get(id)
	return err == nil
}

// List returns the verifiers in registration order.
func (r *Registry) List() []Verifier {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Verifier, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.byID[id])
	}
	return out
}

// ClampRounds puts n within MinRounds..MaxRounds, 0 being DefaultRounds.
func ClampRounds(n int) int {
	if n == 0 {
		return DefaultRounds
	}
	return min(max(n, MinRounds), MaxRounds)
}

// NormalizeModel is the form model names are compared in.
func NormalizeModel(m string) string { return strings.ToLower(strings.TrimSpace(m)) }

// SameModel reports whether two model names are the same model.
func SameModel(a, b string) bool { return NormalizeModel(a) == NormalizeModel(b) }

// equivalentModels are groups of models the fingerprint cannot tell apart
// (Ikale says so of gpt-6-astra and gpt-6.1-sol): a verdict naming one of a
// group matches a claim of another. Names are in NormalizeModel form.
var equivalentModels = [][]string{
	{"gpt-6-astra", "gpt-6.1-sol"},
}

// Equivalent reports whether a verdict of model a matches a claim of model
// b: the same model, or two of one group of equivalentModels.
func Equivalent(a, b string) bool {
	a, b = NormalizeModel(a), NormalizeModel(b)
	return a == b || slices.ContainsFunc(equivalentModels, func(g []string) bool {
		return slices.Contains(g, a) && slices.Contains(g, b)
	})
}

// Ranked is one candidate of one round's ranking, best first.
type Ranked struct {
	Model string
	Score float64
	// Probability is the calibrated probability, nil when the round is
	// not calibrated.
	Probability *float64
}

// Round is what one round produced: its ranking (none when it could not
// rank), how many of its answers were valid, and its trace.
type Round struct {
	Ranking      []Ranked
	ValidSamples int
	Trace        RoundTrace
}

func (r Round) calibrated() bool { return len(r.Ranking) > 0 && r.Ranking[0].Probability != nil }

// Vote is the round's decision on claimedModel: matched or mismatched when
// it is calibrated and its top candidate has at least Threshold (matched
// when that candidate is Equivalent to the claim), else low_confidence.
func (r Round) Vote(claimedModel string) string {
	switch {
	case !r.calibrated() || *r.Ranking[0].Probability < Threshold:
		return DecisionLowConfidence
	case Equivalent(r.Ranking[0].Model, claimedModel):
		return DecisionMatched
	}
	return DecisionMismatched
}

// mismatchTally counts the top candidates of the mismatched rounds, in
// order of appearance, with the highest probability each had.
type mismatchTally []struct {
	model string
	votes int
	prob  float64
}

func (t *mismatchTally) add(c Ranked) {
	p := 0.0
	if c.Probability != nil {
		p = *c.Probability
	}
	for i := range *t {
		if e := &(*t)[i]; e.model == c.Model {
			e.votes, e.prob = e.votes+1, max(e.prob, p)
			return
		}
	}
	*t = append(*t, struct {
		model string
		votes int
		prob  float64
	}{c.Model, 1, p})
}

// top is the model with the most votes, a tie to the higher probability,
// then to the first seen.
func (t mismatchTally) top() (string, float64) {
	if len(t) == 0 {
		return "", 0
	}
	best := t[0]
	for _, e := range t[1:] {
		if e.votes > best.votes || e.votes == best.votes && e.prob > best.prob {
			best = e
		}
	}
	return best.model, best.prob
}

// Aggregate judges claimedModel on rounds, every round the verification
// ran (the configured number, those that could not rank included), as the
// Ikale CLI does: each round votes (Round.Vote) and a decision needs a
// majority of the rounds run, more than half of them: 2 of 3, 3 of 5, 1 of
// 1. A round that could not rank votes low_confidence. Without a majority
// the verdict is low_confidence, and without any calibrated round it is
// insufficient.
//
// The candidates are shown for reference: ordered by their mean probability
// over the calibrated rounds, or, when none is, by a Borda vote over the
// ranked rounds (a candidate at rank k of n gets (n-k)/n) with no
// probability, as a vote share is none. Score is a candidate's mean ranking
// score over the rounds that rank it. ok is false when no round ranked; the
// verdict then holds only the votes and the traces.
func Aggregate(claimedModel string, rounds []Round) (v Verdict, ok bool) {
	type acc struct {
		prob, votes, score float64
		scored             int
		first              int // first appearance, a stable tie-break
	}
	byModel := map[string]*acc{}
	var mismatches mismatchTally
	defer func() { v.Votes.MismatchModel, v.Votes.MismatchProbability = mismatches.top() }()
	v = Verdict{Decision: DecisionInsufficient, ProbabilityStatus: ProbabilityUncalibrated, Rounds: make([]RoundTrace, len(rounds))}
	calibrated := 0
	for i, round := range rounds {
		v.Rounds[i] = round.Trace
		v.Rounds[i].Vote = round.Vote(claimedModel)
		switch v.Rounds[i].Vote {
		case DecisionMatched:
			v.Votes.Matched++
		case DecisionMismatched:
			v.Votes.Mismatched++
			mismatches.add(round.Ranking[0])
		default:
			v.Votes.LowConfidence++
		}
		if len(round.Ranking) == 0 {
			continue
		}
		v.Rounds[i].TopModel, v.Rounds[i].TopProbability = round.Ranking[0].Model, round.Ranking[0].Probability
		v.RoundsCompleted++
		v.ValidSamples = max(v.ValidSamples, round.ValidSamples)
		isCalibrated := round.calibrated()
		if isCalibrated {
			calibrated++
		}
		n := float64(len(round.Ranking))
		for k, c := range round.Ranking {
			a := byModel[c.Model]
			if a == nil {
				a = &acc{first: len(byModel)}
				byModel[c.Model] = a
			}
			a.score += c.Score
			a.scored++
			a.votes += (n - float64(k)) / n
			if isCalibrated && c.Probability != nil {
				a.prob += *c.Probability
			}
		}
	}
	if v.RoundsCompleted == 0 {
		return v, false
	}
	type row struct {
		model        string
		value, score float64
		first        int
	}
	rows := make([]row, 0, len(byModel))
	for m, a := range byModel {
		r := row{model: m, value: a.votes, score: a.score / float64(a.scored), first: a.first}
		if calibrated > 0 {
			r.value = a.prob / float64(calibrated)
		}
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(x, y row) int {
		if c := cmp.Compare(y.value, x.value); c != 0 {
			return c
		}
		if c := cmp.Compare(y.score, x.score); c != 0 {
			return c
		}
		return cmp.Compare(x.first, y.first)
	})
	for _, r := range rows[:min(TopCandidates, len(rows))] {
		c := Candidate{Model: r.model, Score: r.score}
		if calibrated > 0 {
			c.Probability = r.value
		}
		v.TopCandidates = append(v.TopCandidates, c)
	}
	v.TopModel, v.TopProbability = v.TopCandidates[0].Model, v.TopCandidates[0].Probability
	if calibrated == 0 {
		return v, true
	}
	v.ProbabilityStatus = ProbabilityCalibrated
	majority := len(rounds)/2 + 1
	switch {
	case v.Votes.Matched >= majority:
		v.Decision = DecisionMatched
	case v.Votes.Mismatched >= majority:
		v.Decision = DecisionMismatched
	default:
		v.Decision = DecisionLowConfidence
	}
	return v, true
}
