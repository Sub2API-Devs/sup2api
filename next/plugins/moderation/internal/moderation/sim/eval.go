package sim

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// MemoryStore keeps entry shingles in memory; its Fetch is a Fetcher.
// Used by the offline evaluation and by tests.
type MemoryStore struct {
	Pos, Neg map[int64][]uint64
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{Pos: map[int64][]uint64{}, Neg: map[int64][]uint64{}}
}

// Fetch implements Fetcher.
func (s *MemoryStore) Fetch(_ context.Context, neg bool, ids []int64) (map[int64][]uint64, error) {
	src := s.Pos
	if neg {
		src = s.Neg
	}
	out := make(map[int64][]uint64, len(ids))
	for _, id := range ids {
		if v, ok := src[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

// Sample is one labeled record of an offline evaluation.
type Sample struct {
	Text string
	// Hit: the auditor (or a person) blocked it.
	Hit bool
	// Time orders the samples; ties keep input order.
	Time int64
}

// ThresholdStat counts, for one Jaccard threshold, the queried samples
// whose best exact Jaccard reached it.
type ThresholdStat struct {
	Threshold float64 `json:"threshold"`
	// Matched: reached the threshold; TruePos of them were hits, FalsePos
	// were passes (would be wrongly blocked).
	Matched  int `json:"matched"`
	TruePos  int `json:"true_pos"`
	FalsePos int `json:"false_pos"`
}

// EvalReport is the result of Evaluate.
type EvalReport struct {
	Indexed int `json:"indexed"` // hits of the training part that made an entry
	Skipped int `json:"skipped"` // hits of the training part with too small a residual
	Queried int `json:"queried"`
	Hits    int `json:"hits"`   // queried samples labeled hit
	Passes  int `json:"passes"` // queried samples labeled pass
	// Thresholds: per Jaccard threshold.
	Thresholds []ThresholdStat `json:"thresholds"`
	// Actions counts Decide's actions with the configured thresholds, by
	// label: "block/hit", "block/pass", "review/hit", ...
	Actions map[string]int `json:"actions"`
}

// String renders the report as a small table.
func (r EvalReport) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "indexed=%d skipped=%d queried=%d (hits=%d passes=%d)\n", r.Indexed, r.Skipped, r.Queried, r.Hits, r.Passes)
	fmt.Fprintf(&b, "%-9s %8s %8s %8s\n", "J>=", "matched", "truepos", "falsepos")
	for _, t := range r.Thresholds {
		fmt.Fprintf(&b, "%-9.2f %8d %8d %8d\n", t.Threshold, t.Matched, t.TruePos, t.FalsePos)
	}
	keys := make([]string, 0, len(r.Actions))
	for k := range r.Actions {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%d ", k, r.Actions[k])
	}
	return strings.TrimSpace(b.String())
}

// DefaultEvalThresholds are the Jaccard thresholds Evaluate reports when
// given none.
var DefaultEvalThresholds = []float64{0.5, 0.6, 0.7, 0.8, 0.85, 0.9, 0.95}

// Evaluate replays labeled samples offline, without any external service:
// samples are ordered by time, the first trainFrac of them build the index
// (hits become auditor entries; passes, when buildStop is set, feed the stop
// set by document frequency), and every later sample is queried. For each
// threshold it counts the matched samples and how many of them were passes
// (false blocks); Actions counts what Decide would do.
func Evaluate(cfg Config, samples []Sample, trainFrac float64, thresholds []float64, stop StopSet) (EvalReport, error) {
	m, err := NewMatcher(cfg, 0)
	if err != nil {
		return EvalReport{}, err
	}
	m.SetStop(stop)
	if len(thresholds) == 0 {
		thresholds = DefaultEvalThresholds
	}
	ordered := slices.Clone(samples)
	slices.SortStableFunc(ordered, func(a, b Sample) int { return compareID(a.Time, b.Time) })
	split := int(trainFrac * float64(len(ordered)))
	split = min(max(split, 0), len(ordered))

	rep := EvalReport{Actions: map[string]int{}}
	store := NewMemoryStore()
	const scope = "eval"
	for i, s := range ordered[:split] {
		if !s.Hit {
			continue
		}
		e, ok := m.BuildEntry(s.Text)
		if !ok {
			rep.Skipped++
			continue
		}
		id := int64(i + 1)
		store.Pos[id] = e.Shingles
		m.Pos.Add(scope, id, &e.Signature, StrengthAuditor)
		rep.Indexed++
	}
	rep.Thresholds = make([]ThresholdStat, len(thresholds))
	for i, t := range thresholds {
		rep.Thresholds[i].Threshold = t
	}
	ctx := context.Background()
	for _, s := range ordered[split:] {
		rep.Queried++
		label := "pass"
		if s.Hit {
			rep.Hits++
			label = "hit"
		} else {
			rep.Passes++
		}
		q := m.Prepare(s.Text)
		pos, neg, err := m.Scores(ctx, scope, q, store.Fetch)
		if err != nil {
			return rep, err
		}
		best := 0.0
		for _, p := range pos {
			if p.Residual >= cfg.MinIndex {
				best = max(best, p.Jaccard)
			}
		}
		for i := range rep.Thresholds {
			t := &rep.Thresholds[i]
			if best >= t.Threshold && best > 0 {
				t.Matched++
				if s.Hit {
					t.TruePos++
				} else {
					t.FalsePos++
				}
			}
		}
		d := cfg.Decide(pos, neg)
		rep.Actions[string(d.Action)+"/"+label]++
	}
	return rep, nil
}
