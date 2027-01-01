package ratelimit

import (
	"context"
	"errors"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// errMixedScopes refuses sets whose IDs, the keys of the answer, could name
// subjects of different scopes.
var errMixedScopes = errors.New("ratelimit: Reached requires sets of one scope")

// Usage returns the counters of ids.
func (m *Minute) Usage(ctx context.Context, ids []int64) (map[int64]core.RateUsage, error) {
	sets := make([]Limits, len(ids))
	for i, id := range ids {
		sets[i] = Limits{ID: id}
	}
	used, err := m.UsageOf(ctx, sets)
	out := make(map[int64]core.RateUsage, len(ids))
	for i, id := range ids {
		if used != nil {
			out[id] = used[i]
		}
	}
	return out, err
}

// UsageOf returns the counters of each set (caps ignored), in order; nil
// when they cannot be read.
func (m *Minute) UsageOf(ctx context.Context, sets []Limits) ([]core.RateUsage, error) {
	if m.rdb == nil || len(sets) == 0 {
		return make([]core.RateUsage, len(sets)), nil
	}
	wins, err := m.read(ctx, sets)
	if err != nil {
		return nil, err
	}
	out := make([]core.RateUsage, len(sets))
	for i, w := range wins {
		out[i] = core.RateUsage{RPM: w.requests, TPM: w.tokens, Sessions: w.sessions}
	}
	return out, nil
}

// Reached returns the ids of which a set reached one of its caps for a
// request with session (Key "" = none). A set at its SPM counts as reached
// even when it holds the session: that is the session's own question, which
// ReachedNow asks. Sets without caps are never read. The answer names subjects
// by ID alone, so all sets must be of one scope: limits of two are an error.
func (m *Minute) Reached(ctx context.Context, limits []Limits, session Session) (map[int64]bool, error) {
	out, atSPM, err := m.reached(ctx, limits, session, m.read)
	for _, l := range atSPM {
		out[l.ID] = true
	}
	return out, err
}

// ReachedNow is Reached by counters read after the call, which on a Shared
// copy the callers of the moment still read together, and a set at its SPM
// passes a session it holds. Like Reached it takes the sets of one scope.
func (m *Minute) ReachedNow(ctx context.Context, limits []Limits, session Session) (map[int64]bool, error) {
	out, atSPM, err := m.reached(ctx, limits, session, m.readNow)
	if err != nil {
		return out, err
	}
	held := make([]bool, len(atSPM))
	if !session.Once && len(atSPM) > 0 {
		if held, err = m.holding(ctx, atSPM, session.Key); err != nil {
			return map[int64]bool{}, err
		}
	}
	for i, l := range atSPM {
		if !held[i] {
			out[l.ID] = true
		}
	}
	return out, nil
}

// reached returns the ids at their RPM or TPM by what read finds, and the
// other sets that are at the SPM session is checked against.
func (m *Minute) reached(ctx context.Context, limits []Limits, session Session, read func(context.Context, []Limits) ([]counts, error)) (map[int64]bool, []Limits, error) {
	out := map[int64]bool{}
	for _, l := range limits {
		if m.scopeOf(l.Scope) != m.scopeOf(limits[0].Scope) {
			return out, nil, errMixedScopes
		}
	}
	var capped, atSPM []Limits
	for _, l := range limits {
		if l.RPM > 0 || l.TPM > 0 || (session.Key != "" && l.SPM > 0) {
			capped = append(capped, l)
		}
	}
	if m.rdb == nil || len(capped) == 0 {
		return out, nil, nil
	}
	used, err := read(ctx, capped)
	if err != nil {
		return out, nil, err
	}
	for i, l := range capped {
		w := used[i]
		switch {
		case (l.RPM > 0 && w.requests >= int64(l.RPM)) || (l.TPM > 0 && w.tokens >= l.TPM):
			out[l.ID] = true
		case session.Key != "" && l.SPM > 0 && w.sessions >= int64(l.SPM):
			atSPM = append(atSPM, l)
		}
	}
	return out, atSPM, nil
}

// holding reports which of sets remember session inside their session window,
// by the rule of held in the scripts.
func (m *Minute) holding(ctx context.Context, sets []Limits, session string) ([]bool, error) {
	var clock *redis.TimeCmd
	seen := make([]*redis.FloatCmd, len(sets))
	_, err := m.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		clock = p.Time(ctx)
		for i, l := range sets {
			_, members := SessionKeys(m.scopeOf(l.Scope), l.ID, l.Sub, l.sessionWindow())
			seen[i] = p.ZScore(ctx, members, session)
		}
		return nil
	})
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	now := clock.Val().UnixMilli()
	if m.Now != nil {
		now = m.clock()
	}
	out := make([]bool, len(sets))
	for i, l := range sets {
		segment, err := seen[i].Result()
		if errors.Is(err, redis.Nil) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[i] = int64(segment) >= now/(l.sessionMs()/Segments)-Segments
	}
	return out, nil
}

// counts is what load found for one set.
type counts struct {
	requests, tokens int64
	sessions         int64 // sessions of the session window
}

// read returns the counters of each set, shared when m is a Shared copy.
func (m *Minute) read(ctx context.Context, sets []Limits) ([]counts, error) {
	if m.shared == nil {
		return m.load(ctx, sets)
	}
	return m.shared.Get(ctx, m.countersOf(sets))
}

// readNow is read of counters read after the call.
func (m *Minute) readNow(ctx context.Context, sets []Limits) ([]counts, error) {
	if m.shared == nil {
		return m.load(ctx, sets)
	}
	return m.shared.Fresh(ctx, m.countersOf(sets))
}

// load reads the counters of each set. Each batch takes its own time: a set
// is read whole in one batch and never compared with another, so a segment
// that ends between two batches makes no set's counts wrong.
func (m *Minute) load(ctx context.Context, sets []Limits) ([]counts, error) {
	out := make([]counts, 0, len(sets))
	for start := 0; start < len(sets); start += readBatch {
		batch := sets[start:min(start+readBatch, len(sets))]
		keys := make([]string, 0, 3*len(batch))
		args := make([]any, 0, 2+len(batch))
		args = append(args, m.clock(), rateWindow.Milliseconds())
		for _, l := range batch {
			keys = append(keys, m.keys(l)[:3]...)
			args = append(args, l.sessionMs())
		}
		res, err := readWindows.Run(ctx, m.rdb, keys, args...).Int64Slice()
		if err != nil {
			return nil, err
		}
		for i := range batch {
			out = append(out, counts{requests: res[3*i], tokens: res[3*i+1], sessions: res[3*i+2]})
		}
	}
	return out, nil
}
