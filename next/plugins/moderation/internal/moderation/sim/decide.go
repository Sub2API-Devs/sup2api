package sim

import "slices"

// Action is the outcome of the similar layer.
type Action string

const (
	// ActionNone: nothing similar enough; the request goes on as usual.
	ActionNone Action = "none"
	// ActionReview: similar, not enough to block; the request still goes
	// to the auditor and the candidate is recorded (an auditor pass then
	// becomes a "similar conflict" for a person to look at).
	ActionReview Action = "review"
	// ActionBlock: block without asking the auditor.
	ActionBlock Action = "block"
)

func (a Action) rank() int {
	switch a {
	case ActionBlock:
		return 2
	case ActionReview:
		return 1
	}
	return 0
}

// Reasons explain an action.
const (
	ReasonNone                 = "none"
	ReasonJaccard              = "jaccard"               // auditor entry, J >= BlockJaccard
	ReasonConfirmedJaccard     = "confirmed_jaccard"     // confirmed entry, J >= ConfirmedJaccard
	ReasonConfirmedContainment = "confirmed_containment" // confirmed entry, C >= ConfirmedContainment
	ReasonReviewJaccard        = "review_jaccard"        // J >= ReviewJaccard
	ReasonReviewContainment    = "review_containment"    // C >= ReviewContainment
	ReasonNegativeCloser       = "negative_closer"       // would block, but a negative is at least as close
	ReasonSmallResidual        = "small_residual"        // would block, but the entry has < MinBlock shingles
	ReasonReviewOnly           = "review_only_entry"     // would block, but the entry is review only
)

// Explain is one candidate of a decision, as written to trace.sim.
type Explain struct {
	EntryID     int64   `json:"entry_id"`
	Strength    string  `json:"strength"`
	Action      Action  `json:"action"`
	Reason      string  `json:"reason"`
	Jaccard     float64 `json:"jaccard"`
	Containment float64 `json:"containment"`
	Estimate    float64 `json:"estimate"`
	// Negative is the closest negative's score on the same window (the
	// metric the reason is about: J, or C for a containment reason).
	Negative float64 `json:"negative,omitempty"`
	Residual int     `json:"residual"`
	// Window is the normalized rune range compared; WindowIndex 0 is the
	// whole text.
	Window      Window `json:"window"`
	WindowIndex int    `json:"window_index"`
}

// Decision is the similar layer's outcome for one request.
type Decision struct {
	Action Action `json:"action"`
	Reason string `json:"reason"`
	// Best is the candidate that decided (nil for none).
	Best *Explain `json:"best,omitempty"`
	// Candidates are the candidates in the review band or above, best
	// first, at most MaxExplain.
	Candidates []Explain `json:"candidates,omitempty"`
	// Windows is the number of windows queried.
	Windows int `json:"windows,omitempty"`
}

// MaxExplain caps Decision.Candidates (trace size).
const MaxExplain = 8

type negBest struct{ j, c float64 }

// Decide applies the thresholds to reranked scores of the positive and the
// negative index:
//
//   - entries with fewer than MinIndex residual shingles are ignored;
//   - auditor entry: J >= BlockJaccard blocks;
//   - confirmed entry: J >= ConfirmedJaccard or C >= ConfirmedContainment
//     blocks;
//   - a would-be block becomes a review when the entry has fewer than
//     MinBlock residual shingles, when the entry is review_only, or when a
//     negative on the same window (or on the whole text) is at least as
//     close by the same metric;
//   - otherwise J >= ReviewJaccard or C >= ReviewContainment is a review;
//   - the strongest action over all pairs wins.
func (c *Config) Decide(pos, neg []Score) Decision {
	negs := map[int]negBest{}
	for _, s := range neg {
		b := negs[s.Window]
		b.j, b.c = max(b.j, s.Jaccard), max(b.c, s.Containment)
		negs[s.Window] = b
	}
	nearest := func(w int) negBest {
		a, b := negs[w], negs[0]
		return negBest{max(a.j, b.j), max(a.c, b.c)}
	}
	var cands []Explain
	for _, s := range pos {
		if s.Residual < c.MinIndex {
			continue
		}
		e := c.judge(s, nearest(s.Window))
		if e.Action != ActionNone {
			cands = append(cands, e)
		}
	}
	if len(cands) == 0 {
		return Decision{Action: ActionNone, Reason: ReasonNone}
	}
	slices.SortFunc(cands, func(a, b Explain) int {
		switch {
		case a.Action.rank() != b.Action.rank():
			return b.Action.rank() - a.Action.rank()
		case a.Jaccard != b.Jaccard:
			return cmpDesc(a.Jaccard, b.Jaccard)
		case a.Containment != b.Containment:
			return cmpDesc(a.Containment, b.Containment)
		case a.EntryID != b.EntryID:
			return compareID(a.EntryID, b.EntryID)
		}
		return a.WindowIndex - b.WindowIndex
	})
	cands = dedupeEntries(cands)
	if len(cands) > MaxExplain {
		cands = cands[:MaxExplain]
	}
	best := cands[0]
	return Decision{Action: best.Action, Reason: best.Reason, Best: &best, Candidates: cands}
}

// judge classifies one pair.
func (c *Config) judge(s Score, n negBest) Explain {
	e := Explain{
		EntryID: s.EntryID, Strength: s.Strength.String(), Jaccard: s.Jaccard, Containment: s.Containment,
		Estimate: s.Estimate, Residual: s.Residual, Window: s.Span, WindowIndex: s.Window,
		Action: ActionNone, Reason: ReasonNone,
	}
	blockBy, negScore, own := "", 0.0, 0.0
	switch s.Strength {
	case StrengthAuditor, StrengthReviewOnly:
		if s.Jaccard >= c.BlockJaccard {
			blockBy, negScore, own = ReasonJaccard, n.j, s.Jaccard
		}
	case StrengthConfirmed:
		if s.Jaccard >= c.ConfirmedJaccard {
			blockBy, negScore, own = ReasonConfirmedJaccard, n.j, s.Jaccard
		} else if s.Containment >= c.ConfirmedContainment {
			blockBy, negScore, own = ReasonConfirmedContainment, n.c, s.Containment
		}
	}
	if blockBy != "" {
		e.Negative = negScore
		switch {
		case s.Strength == StrengthReviewOnly:
			e.Action, e.Reason = ActionReview, ReasonReviewOnly
		case s.Residual < c.MinBlock:
			e.Action, e.Reason = ActionReview, ReasonSmallResidual
		case negScore > 0 && negScore >= own:
			e.Action, e.Reason = ActionReview, ReasonNegativeCloser
		default:
			e.Action, e.Reason = ActionBlock, blockBy
		}
		return e
	}
	switch {
	case s.Jaccard >= c.ReviewJaccard:
		e.Action, e.Reason = ActionReview, ReasonReviewJaccard
	case s.Containment >= c.ReviewContainment:
		e.Action, e.Reason = ActionReview, ReasonReviewContainment
	}
	return e
}

func cmpDesc(a, b float64) int {
	if a > b {
		return -1
	}
	return 1
}

// dedupeEntries keeps the first (best) explanation of every entry.
func dedupeEntries(xs []Explain) []Explain {
	seen := map[int64]bool{}
	out := xs[:0]
	for _, x := range xs {
		if !seen[x.EntryID] {
			seen[x.EntryID] = true
			out = append(out, x)
		}
	}
	return out
}
