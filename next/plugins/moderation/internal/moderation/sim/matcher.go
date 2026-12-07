package sim

import (
	"context"
	"slices"
	"sync/atomic"
)

// Entry is what indexing one residual text produces: the rows of a
// sim_entries (or sim_negatives) record.
type Entry struct {
	// Shingles is the residual shingle set (sorted, unique, stop shingles
	// removed); stored for exact reranking (EncodeShingles).
	Shingles []uint64
	// Signature is the MinHash of Shingles.
	Signature Signature
}

// Residual is the number of residual shingles.
func (e *Entry) Residual() int { return len(e.Shingles) }

// Fetcher returns the residual shingle sets of entries by id, from the
// positive entries (neg false) or the negative ones (neg true). Ids it
// does not return (deleted since) are skipped.
type Fetcher func(ctx context.Context, neg bool, ids []int64) (map[int64][]uint64, error)

// Matcher ties the configuration, the stop set and the two indexes of one
// node together. Pos holds what was blocked; Neg holds the residuals of
// similar-blocks a person marked as false positives.
type Matcher struct {
	cfg  Config
	stop atomic.Pointer[StopSet]
	Pos  *Index
	Neg  *Index
}

// NewMatcher returns a matcher with empty indexes holding at most capacity
// entries per scope each (<= 0: unbounded).
func NewMatcher(cfg Config, capacity int) (*Matcher, error) {
	pos, err := NewIndex(cfg, capacity)
	if err != nil {
		return nil, err
	}
	neg, _ := NewIndex(cfg, capacity)
	m := &Matcher{cfg: cfg, Pos: pos, Neg: neg}
	m.SetStop(nil)
	return m, nil
}

// Config returns the matcher's configuration.
func (m *Matcher) Config() Config { return m.cfg }

// SetStop replaces the stop set (rebuilt daily). Entries built with an older
// stop set keep their shingles; reranking removes the current stop
// shingles from both sides.
func (m *Matcher) SetStop(s StopSet) {
	if s == nil {
		s = StopSet{}
	}
	m.stop.Store(&s)
}

// Stop returns the current stop set.
func (m *Matcher) Stop() StopSet { return *m.stop.Load() }

// BuildEntry signs a residual text for indexing. ok is false when the
// residual has fewer than MinIndex shingles: such content stays with the
// exact cache only.
func (m *Matcher) BuildEntry(residual string) (Entry, bool) {
	set := SetOf(PositionHashes(Normalize(residual), m.cfg.K), m.Stop())
	if len(set) < m.cfg.MinIndex {
		return Entry{}, false
	}
	sig, _ := Sign(set)
	return Entry{Shingles: set, Signature: sig}, true
}

// Score is one (entry, query window) pair after exact reranking.
type Score struct {
	EntryID  int64
	Strength Strength
	// Window is the index into Query.Windows; Span its rune range.
	Window int
	Span   Window
	// Jaccard and Containment are exact, on residual shingles; Estimate is
	// the signature estimate the candidate was found with.
	Jaccard, Containment, Estimate float64
	// Residual is the entry's residual shingle count.
	Residual int
}

// Query is a prepared query text.
type Query struct {
	// Runes is the normalized length.
	Runes   int
	Windows []Window
	k       int
	hashes  []uint64 // position hashes, stop shingles zeroed out of use by keep
	keep    []bool
	sets    map[int][]uint64
}

// Prepare normalizes and hashes a query text once for all its windows.
func (m *Matcher) Prepare(text string) *Query {
	rs := Normalize(text)
	hs := PositionHashes(rs, m.cfg.K)
	stop := m.Stop()
	keep := make([]bool, len(hs))
	for i, h := range hs {
		keep[i] = !stop.Has(h)
	}
	return &Query{Runes: len(rs), Windows: m.cfg.Windows(len(rs)), k: m.cfg.K, hashes: hs, keep: keep, sets: map[int][]uint64{}}
}

// windowHashes returns the non-stop position hashes of window i (with
// duplicates; fine for Sign).
func (q *Query) windowHashes(i int) []uint64 {
	w := q.Windows[i]
	lo, hi := w.Start, max(w.End-q.k+1, w.Start+1)
	hi = min(hi, len(q.hashes))
	out := make([]uint64, 0, max(hi-lo, 0))
	for j := lo; j < hi; j++ {
		if q.keep[j] {
			out = append(out, q.hashes[j])
		}
	}
	return out
}

// Set returns the residual shingle set of window i.
func (q *Query) Set(i int) []uint64 {
	if s, ok := q.sets[i]; ok {
		return s
	}
	s := SetOf(q.windowHashes(i), nil)
	q.sets[i] = s
	return s
}

type pair struct {
	window int
	cand   Candidate
}

// lookup queries one index over every window and keeps the pairs of the
// MaxCandidates entries with the best estimates.
func (m *Matcher) lookup(x *Index, scope string, q *Query, sigs []*Signature) ([]pair, []int64) {
	var pairs []pair
	best := map[int64]float64{}
	for i, sig := range sigs {
		if sig == nil {
			continue
		}
		for _, c := range x.Query(scope, sig, 0) {
			pairs = append(pairs, pair{i, c})
			if e, ok := best[c.ID]; !ok || c.Estimate > e {
				best[c.ID] = c.Estimate
			}
		}
	}
	ids := make([]int64, 0, len(best))
	for id := range best {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int64) int {
		if best[a] != best[b] {
			if best[a] > best[b] {
				return -1
			}
			return 1
		}
		return compareID(a, b)
	})
	if len(ids) > m.cfg.MaxCandidates {
		ids = ids[:m.cfg.MaxCandidates]
	}
	return pairs, ids
}

// widen keeps the pairs of the kept entries and adds, for each, the
// windows overlapping the window the entry was found in: a candidate found
// through one window size is then also compared with the windows of the
// other sizes around it (the one that contains the entry best may have
// missed the LSH by chance). Bounded by a few windows per size per pair.
func (q *Query) widen(pairs []pair, keep map[int64][]uint64) []pair {
	type key struct {
		w  int
		id int64
	}
	seen := map[key]bool{}
	var out []pair
	add := func(p pair) {
		k := key{p.window, p.cand.ID}
		if !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	for _, p := range pairs {
		if _, ok := keep[p.cand.ID]; !ok {
			continue
		}
		add(p)
		if p.window == 0 {
			continue
		}
		span := q.Windows[p.window]
		for i := 1; i < len(q.Windows); i++ {
			if w := q.Windows[i]; w.Start < span.End && span.Start < w.End {
				add(pair{i, p.cand})
			}
		}
	}
	return out
}

// rerank computes exact scores of the kept pairs.
func (m *Matcher) rerank(q *Query, pairs []pair, sets map[int64][]uint64) []Score {
	stop := m.Stop()
	clean := map[int64][]uint64{}
	var out []Score
	for _, p := range pairs {
		raw, ok := sets[p.cand.ID]
		if !ok {
			continue
		}
		es, ok := clean[p.cand.ID]
		if !ok {
			es = SetOf(raw, stop)
			clean[p.cand.ID] = es
		}
		qs := q.Set(p.window)
		out = append(out, Score{
			EntryID: p.cand.ID, Strength: p.cand.Strength, Window: p.window, Span: q.Windows[p.window],
			Jaccard: Jaccard(es, qs), Containment: Containment(es, qs), Estimate: p.cand.Estimate, Residual: len(es),
		})
	}
	return out
}

// Scores runs the lookup and the exact rerank of a prepared query against
// both indexes of scope.
func (m *Matcher) Scores(ctx context.Context, scope string, q *Query, fetch Fetcher) (pos, neg []Score, err error) {
	sigs := make([]*Signature, len(q.Windows))
	any := false
	for i := range q.Windows {
		if sig, ok := Sign(q.windowHashes(i)); ok {
			sigs[i], any = &sig, true
		}
	}
	if !any {
		return nil, nil, nil
	}
	for _, side := range []struct {
		x   *Index
		neg bool
		out *[]Score
	}{{m.Pos, false, &pos}, {m.Neg, true, &neg}} {
		pairs, ids := m.lookup(side.x, scope, q, sigs)
		if len(ids) == 0 {
			continue
		}
		sets, err := fetch(ctx, side.neg, ids)
		if err != nil {
			return nil, nil, err
		}
		keep := make(map[int64][]uint64, len(ids))
		for _, id := range ids {
			if s, ok := sets[id]; ok {
				keep[id] = s
			}
		}
		*side.out = m.rerank(q, q.widen(pairs, keep), keep)
	}
	return pos, neg, nil
}

// Match checks one residual query text (see Residual) against scope and
// decides. The caller marks the deciding entry hit (Pos.Touch) when it
// acts on the decision.
func (m *Matcher) Match(ctx context.Context, scope, residual string, fetch Fetcher) (Decision, error) {
	q := m.Prepare(residual)
	pos, neg, err := m.Scores(ctx, scope, q, fetch)
	if err != nil {
		return Decision{Action: ActionNone}, err
	}
	d := m.cfg.Decide(pos, neg)
	d.Windows = len(q.Windows)
	return d, nil
}
