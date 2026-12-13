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
	// ProbabilityUncalibrated: no round was calibrated; the ranking is a
	// vote on the rounds' rankings and TopProbability is the top
	// candidate's share of the votes.
	ProbabilityUncalibrated = "uncalibrated"
)

// ProbeFunc sends one prompt to the account on the claimed model and
// returns the text of its answer. A failed exchange is an error.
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
	Matched           bool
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
	// An error means no round produced a ranking.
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

// Ranked is one candidate of one round's ranking, best first.
type Ranked struct {
	Model string
	Score float64
	// Probability is the calibrated probability, nil when the round is
	// not calibrated.
	Probability *float64
}

// Aggregate merges the rankings of the rounds that produced one into a
// verdict for claimedModel. When at least one round is calibrated, the
// candidates are ordered by their mean probability over the calibrated
// rounds; otherwise by a Borda vote over every round (a candidate at rank
// k of n gets (n-k)/n), its probability being its share of the votes.
// Score is a candidate's mean ranking score over the rounds that rank it.
func Aggregate(claimedModel string, rounds [][]Ranked) (Verdict, bool) {
	type acc struct {
		prob, votes, score float64
		scored             int
		first              int // first appearance, a stable tie-break
	}
	byModel := map[string]*acc{}
	calibrated, ranked := 0, 0
	for _, round := range rounds {
		if len(round) == 0 {
			continue
		}
		ranked++
		if round[0].Probability != nil {
			calibrated++
		}
	}
	if ranked == 0 {
		return Verdict{}, false
	}
	seen := 0
	for _, round := range rounds {
		if len(round) == 0 {
			continue
		}
		isCalibrated := round[0].Probability != nil
		for k, c := range round {
			a := byModel[c.Model]
			if a == nil {
				a = &acc{first: seen}
				byModel[c.Model] = a
				seen++
			}
			a.score += c.Score
			a.scored++
			a.votes += float64(len(round)-k) / float64(len(round))
			if isCalibrated && c.Probability != nil {
				a.prob += *c.Probability
			}
		}
	}
	type row struct {
		model string
		value float64
		score float64
		first int
	}
	rows := make([]row, 0, len(byModel))
	var totalVotes float64
	for _, a := range byModel {
		totalVotes += a.votes
	}
	for m, a := range byModel {
		r := row{model: m, score: a.score / float64(a.scored), first: a.first}
		if calibrated > 0 {
			r.value = a.prob / float64(calibrated)
		} else if totalVotes > 0 {
			r.value = a.votes / totalVotes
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
	v := Verdict{RoundsCompleted: ranked, ProbabilityStatus: ProbabilityUncalibrated}
	if calibrated > 0 {
		v.ProbabilityStatus = ProbabilityCalibrated
	}
	for _, r := range rows[:min(TopCandidates, len(rows))] {
		v.TopCandidates = append(v.TopCandidates, Candidate{Model: r.model, Probability: r.value, Score: r.score})
	}
	v.TopModel, v.TopProbability = rows[0].model, rows[0].value
	v.Matched = SameModel(v.TopModel, claimedModel)
	return v, true
}
