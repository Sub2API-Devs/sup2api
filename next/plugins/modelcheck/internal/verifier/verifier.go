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

// Probability statuses of a verdict.
const (
	// ProbabilityCalibrated: TopProbability is the mean calibrated
	// probability of the rounds that had one.
	ProbabilityCalibrated = "reference_calibrated"
	// ProbabilityUncalibrated: no round was calibrated (none had enough
	// valid answers); the candidates are ordered by a vote on the rounds'
	// rankings and carry no probability (Verdict.Insufficient).
	ProbabilityUncalibrated = "uncalibrated"
)

// ProbeFunc sends one prompt to the account on the claimed model and
// returns the text of its answer. A failed exchange is an error; one the
// upstream answered is a *ProbeError, which tells whether a re-send may
// pass (Retryable).
type ProbeFunc func(ctx context.Context, prompt string) (string, error)

// Candidate is one model of a verdict's ranking.
type Candidate struct {
	Model       string  `json:"model"`
	Probability float64 `json:"probability"`
	Score       float64 `json:"score"`
}

// Verdict is the outcome of one verification.
type Verdict struct {
	TopModel          string
	TopProbability    float64
	ProbabilityStatus string
	TopCandidates     []Candidate
	RoundsCompleted   int
	// ValidSamples is the most valid answers one ranked round had.
	ValidSamples int
	Matched      bool
	// Insufficient: no round was calibrated, so the verdict has no
	// probability and judges nothing (Matched is false); TopModel is only
	// the likeliest candidate of the vote.
	Insufficient bool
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
	// produced a ranking.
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
// rank) and how many of its answers were valid.
type Round struct {
	Ranking      []Ranked
	ValidSamples int
}

func (r Round) calibrated() bool { return len(r.Ranking) > 0 && r.Ranking[0].Probability != nil }

// Aggregate merges the rounds that ranked into a verdict for claimedModel.
// When at least one round is calibrated, the candidates are ordered by
// their mean probability over the calibrated rounds and the top one is
// judged against the claim (Equivalent). Otherwise the verdict is
// Insufficient: the candidates are ordered by a Borda vote over the rounds
// (a candidate at rank k of n gets (n-k)/n) and carry no probability, as a
// vote share is none. Score is a candidate's mean ranking score over the
// rounds that rank it.
func Aggregate(claimedModel string, rounds []Round) (Verdict, bool) {
	type acc struct {
		prob, votes, score float64
		scored             int
		first              int // first appearance, a stable tie-break
	}
	byModel := map[string]*acc{}
	v := Verdict{ProbabilityStatus: ProbabilityUncalibrated}
	calibrated := 0
	for _, round := range rounds {
		if len(round.Ranking) == 0 {
			continue
		}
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
		return Verdict{}, false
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
		v.Insufficient = true
		return v, true
	}
	v.ProbabilityStatus = ProbabilityCalibrated
	v.Matched = Equivalent(v.TopModel, claimedModel)
	return v, true
}
