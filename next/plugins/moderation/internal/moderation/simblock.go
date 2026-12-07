package moderation

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/moderation/sim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

// The similarity block (CONTRACTS §72.19, thread 33 plan §3): content close
// enough to a residual an auditor or a person judged a hit is blocked
// without asking the auditors again (sim_mode enforce), only noted (shadow),
// or put in the review band: it still goes to the auditors and a pass is
// marked as a similarity conflict for a person to look at.
//
// The algorithm is package sim. This file ties it to the plugin:
//
//   - Entries. A record of a hit the auditors decided (not a replay, not a
//     similarity block: nothing similar is ever learned from a similarity
//     decision) carries the residual of its verdict chunk - user turns, tool
//     results and documents that the exact cache had not passed and that
//     few hit sets share (sim.ResidualConfig) - signed with the node's stop
//     set (simPending). Once the record is written, the entry is inserted
//     with the record's id (afterWrite → simStore), one per hit set and
//     scope; a residual below sim MinIndex shingles makes none. A chunk
//     with images or a run that errored makes none either.
//   - Scope. The verdict cache's (snapshot.scopeOf: clear counter, flow,
//     fingerprint): a clear or a change of the flow's auditors leaves the
//     old entries behind, and they expire with the verdict cache TTL
//     (verdict_cache_days).
//   - Nodes. PostgreSQL holds the entries; every node keeps the signatures
//     of the scopes of the bindings with a sim_mode in an in-memory LSH
//     index (sim.Matcher), loaded in full when the scopes change, the stop
//     set changes or every simReloadEvery, and followed in between by
//     updated_at (simSync): with every refresh tick, and at once on the
//     sim.changed broadcast. The request path reads PostgreSQL only to
//     rerank the candidates the index found (simFetch).
//   - Requests. After the exact cache and before the auditors (pre: in the
//     hook; post: in the worker), with the binding's sim_mode (simQuery):
//     the residual of the request - segments the exact cache passed are
//     left out, so a passed segment is never blocked by similarity - is
//     matched and decided with the thresholds of the settings.
//   - Reviews. simReviewed: see there.
//
// sim_enabled off, or moderation off: no entry is written, nothing is
// matched, the node holds no index.

// TopicSimChanged tells the other nodes that sim_entries or sim_negatives
// changed: they poll at once (simSync). It carries nothing.
const TopicSimChanged = "sim.changed"

const (
	// simCapacity is the number of entries (and of negatives) a node keeps
	// per scope; beyond it the least recently hit go (plan §3.7). At 516
	// bytes of signature and the band keys an entry takes about 1 KiB.
	simCapacity = 50000
	// simReloadEvery: the index is loaded in full this often, which drops
	// the entries that expired or were removed by the cleanup.
	simReloadEvery = time.Hour
	// simPollOverlap: an incremental poll reads back this far before the
	// newest updated_at it saw, for the rows a transaction committed late.
	simPollOverlap = 30 * time.Second
	// simLoadBatch: rows per statement of a full load.
	simLoadBatch = 2000
	// simMarginalScore: a hit whose best score is less than this above its
	// threshold makes a review_only entry (plan §3.4).
	simMarginalScore = 0.05
	// simFPDelete: an entry marked false positive this many times is
	// deleted (plan §3.7).
	simFPDelete = 2
	// Stop set rebuild (cleanup): the passed records of the last
	// passRetentionDays, at most simStopDocs of them; a shingle in more than
	// simStopMaxDF of them and in at least simStopMinDocs is a template.
	simStopDocs    = 20000
	simStopMaxDF   = 0.005
	simStopMinDocs = 3
)

// Entry strengths and states (sim_entries.strength, state).
const (
	simActive  = "active"
	simDeleted = "deleted"
)

// Match kinds of a record (Event.Match, GET /events?match=).
const (
	MatchExact   = "exact"   // a replayed cached hit
	MatchSimilar = "similar" // decided by the similarity block
	MatchAuditor = "auditor" // the auditors judged
)

// simState is the similarity index of the node.
type simState struct {
	mu sync.Mutex // one sync at a time
	// matcher is nil while the block is off on the node.
	matcher  atomic.Pointer[sim.Matcher]
	scopeKey string    // the scopes of the last full load, sorted and joined
	loadedAt time.Time // of the last full load
	cursor   time.Time // the newest updated_at read
	stopAt   time.Time // built_at of the stop set loaded
}

// simConfig is the decision configuration of the settings: the package's
// defaults with the thresholds an administrator set.
func simConfig(s Settings) sim.Config {
	cfg := sim.DefaultConfig()
	cfg.BlockJaccard = clampFraction(s.SimBlockThreshold, cfg.BlockJaccard)
	cfg.ReviewJaccard = clampFraction(s.SimReviewThreshold, cfg.ReviewJaccard)
	cfg.ReviewContainment = clampFraction(s.SimContainment, cfg.ReviewContainment)
	cfg.ConfirmedJaccard = clampFraction(s.SimConfirmedThreshold, cfg.ConfirmedJaccard)
	cfg.ReviewJaccard = min(cfg.ReviewJaccard, cfg.BlockJaccard, cfg.ConfirmedJaccard)
	cfg.MinBlock = max(s.SimMinShingles, cfg.MinIndex)
	return cfg
}

// clampFraction is v when it is a usable threshold (0, 1], else def.
func clampFraction(v, def float64) float64 {
	if v <= 0 || v > 1 {
		return def
	}
	return v
}

// ---------------------------------------------------------------- request side

// simSeg is a text segment of a request the residual may hold.
type simSeg struct {
	key  [32]byte
	role string
	text string
}

// exactKnown is what the exact cache told about the segments of a request
// (verdicts): the ones that passed, the ones of the cached hit sets in the
// request (hex keys; replayed, so not matched again) and the number of hit
// sets each belongs to.
type exactKnown struct {
	passed  map[[32]byte]bool
	covered map[string]bool
	refs    map[[32]byte]int
}

func (v *verdicts) known() exactKnown {
	return exactKnown{passed: v.passed, covered: v.covered, refs: v.refs}
}

// skip reports whether the residual leaves the segment key out: the exact
// cache decided it.
func (ex exactKnown) skip(key [32]byte) bool {
	return ex.passed[key] || ex.covered[hex.EncodeToString(key[:])]
}

var simResidual = sim.DefaultResidualConfig()

// simRoles reports whether a role is user controlled (simResidual.Roles).
func simRoles(role string) bool { return slices.Contains(simResidual.Roles, role) }

// simSegsOf are the text segments of req the residual may hold.
func simSegsOf(req *request) []simSeg {
	var out []simSeg
	for i := range req.segs {
		s := &req.segs[i]
		if s.img == nil && simRoles(s.role) {
			out = append(out, simSeg{key: s.key, role: s.role, text: s.plain})
		}
	}
	return out
}

// simSegments are segs as package sim sees them, with what the exact cache
// knows.
func simSegments(segs []simSeg, ex exactKnown) []sim.Segment {
	out := make([]sim.Segment, len(segs))
	for i, s := range segs {
		out[i] = sim.Segment{Role: s.role, Text: s.text, ExactPassed: ex.skip(s.key), SharedRefs: ex.refs[s.key]}
	}
	return out
}

// SimExplain is a candidate of trace.sim: sim.Explain and the record its
// entry came from.
type SimExplain struct {
	sim.Explain
	SourceEventID int64 `json:"source_event_id,omitempty"`
}

// SimTrace is trace.sim: what the similarity block decided about the
// request. Mode is the binding's sim_mode (shadow: Action is what it would
// have done, and nothing was done); Enforced is set when the decision was
// acted on (a block under enforce).
type SimTrace struct {
	Mode       string       `json:"mode"`
	Action     sim.Action   `json:"action"`
	Reason     string       `json:"reason"`
	Enforced   bool         `json:"enforced,omitempty"`
	Best       *SimExplain  `json:"best,omitempty"`
	Candidates []SimExplain `json:"candidates,omitempty"`
	Windows    int          `json:"windows,omitempty"`
	// Scope is the index scope matched; Residual the residual's length in
	// characters.
	Scope    string `json:"scope,omitempty"`
	Residual int    `json:"residual_chars,omitempty"`

	// The source entry's categories and score (a similarity block records
	// them as its own).
	categories []string
	score      float64
	text       string // the residual queried
}

// simMeta is what a rerank learned of an entry beside its shingles.
type simMeta struct {
	eventID    int64
	categories []string
	score      float64
}

// simFetch is the sim.Fetcher of a query: the shingles of the live entries
// (or negatives) among ids, and in meta what the record needs of an entry.
func (p *Plugin) simFetch(meta map[int64]simMeta) sim.Fetcher {
	return func(ctx context.Context, neg bool, ids []int64) (map[int64][]uint64, error) {
		db, err := p.db(ctx)
		if err != nil {
			return nil, err
		}
		now := p.now().UTC()
		out := make(map[int64][]uint64, len(ids))
		if neg {
			var rows []model.SimNegative
			err := db.Select("id, shingles").Where("id = ANY(?) AND expires_at > ?", pgdb.Array[int64](ids), now).Find(&rows).Error
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				if set, err := sim.DecodeShingles(r.Shingles); err == nil {
					out[r.ID] = set
				}
			}
			return out, nil
		}
		var rows []model.SimEntry
		err = db.Select("id, shingles, event_id, categories, highest_score").
			Where("id = ANY(?) AND state = ? AND expires_at > ?", pgdb.Array[int64](ids), simActive, now).Find(&rows).Error
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			set, err := sim.DecodeShingles(r.Shingles)
			if err != nil {
				continue
			}
			out[r.ID] = set
			mt := simMeta{categories: r.Categories, score: r.HighestScore}
			if r.EventID != nil {
				mt.eventID = *r.EventID
			}
			meta[r.ID] = mt
		}
		return out, nil
	}
}

// simQuery matches the residual of m under its binding's sim_mode; nil when
// the block does not apply to it, finds nothing, or fails (logged: the
// request goes on as without the block).
func (p *Plugin) simQuery(ctx context.Context, m *moderation) *SimTrace {
	c := m.cfg
	if !c.SimEnabled || m.simMode == "" || m.simMode == SimOff || len(m.simSegs) == 0 {
		return nil
	}
	mt := p.sim.matcher.Load()
	if mt == nil {
		return nil
	}
	residual := simResidual.Residual(simSegments(m.simSegs, m.exact))
	if residual == "" {
		return nil
	}
	scope := p.scopeNow(m.flow)
	if mt.Pos.Len(scope) == 0 {
		return nil
	}
	meta := map[int64]simMeta{}
	q := mt.Prepare(residual)
	pos, neg, err := mt.Scores(ctx, scope, q, p.simFetch(meta))
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("moderation: similarity lookup failed; the request goes on without it", "request_id", m.rec.RequestID, "error", err.Error())
		}
		return nil
	}
	d := c.simCfg.Decide(pos, neg)
	if d.Action == sim.ActionNone {
		return nil
	}
	st := &SimTrace{Mode: m.simMode, Action: d.Action, Reason: d.Reason, Windows: len(q.Windows), Scope: scope,
		Residual: len([]rune(residual)), text: residual}
	for _, e := range d.Candidates {
		st.Candidates = append(st.Candidates, SimExplain{Explain: e, SourceEventID: meta[e.EntryID].eventID})
	}
	if d.Best != nil {
		best := SimExplain{Explain: *d.Best, SourceEventID: meta[d.Best.EntryID].eventID}
		st.Best = &best
		st.categories, st.score = meta[d.Best.EntryID].categories, meta[d.Best.EntryID].score
	}
	return st
}

// blocks reports whether the similarity block refuses (pre) or records as a
// hit (post) the request without the auditors.
func (st *SimTrace) blocks() bool {
	return st != nil && st.Mode == SimEnforce && st.Action == sim.ActionBlock && st.Best != nil
}

// simPre is the similarity block of a pre request: a block answers it, any
// other decision goes with it to the auditors (m.sim).
func (p *Plugin) simPre(ctx context.Context, m *moderation) *pluginv1.GatewayRequestHookResponse {
	st := p.simQuery(ctx, m)
	if st.blocks() {
		return p.simBlock(m, st)
	}
	m.sim = st
	return nil
}

// simPost is the similarity block of a queued request, after the exact
// cache. A block records the request as a hit, and the segments the deciding
// window does not cover go on to the auditors (as the rest of a replay
// does); done is true when nothing is left.
func (p *Plugin) simPost(m *moderation) (done bool) {
	st := p.simQuery(p.postCtx, m)
	if !st.blocks() {
		m.sim = st
		return false
	}
	p.simBlock(m, st)
	if !m.plan.without(m.simCovered(st)) {
		return true
	}
	m.setPlan(m.plan)
	return false
}

// simCovered are the segments (hex keys) of the residual the deciding window
// of st overlaps. The residual is its segments joined by newlines, which
// normalization removes, so a segment's normalized runes follow the ones of
// the segment before.
func (m *moderation) simCovered(st *SimTrace) map[string]bool {
	segs := simSegments(m.simSegs, m.exact)
	w := st.Best.Window
	covered := map[string]bool{}
	at := 0
	for _, i := range simResidual.ResidualIndices(segs) {
		n := len(sim.Normalize(segs[i].Text))
		if at < w.End && w.Start < at+n {
			covered[hex.EncodeToString(m.simSegs[i].key[:])] = true
		}
		at += n
	}
	return covered
}

// simBlock decides a request by a similarity block: no auditor runs. The
// record is a hit (pre: a refusal) marked sim_hit, with the source entry's
// categories, the residual as its text and trace.sim. Like a replay it is
// counted on the flow row and is not a new violation: it is not counted on
// the user's day and does not touch the watch list (afterWrite) - the same
// content sent again in every turn of a conversation would otherwise count
// once per turn. It makes no entry of its own (no transitive learning).
func (p *Plugin) simBlock(m *moderation, st *SimTrace) *pluginv1.GatewayRequestHookResponse {
	st.Enforced = true
	refused := m.timing == TimingPre
	tr := Trace{Final: Hit, Decider: -1, Sim: st, Input: &InputTrace{Chars: st.Residual}}
	rec := m.rec
	rec.SimHit = true
	rec.TextChars, rec.ImageCount = st.Residual, 0
	rec.fillFromTrace(tr, refused)
	rec.HitCategories = append([]string{}, st.categories...)
	if len(rec.HitCategories) > 0 {
		rec.HighestCategory = rec.HitCategories[0]
	}
	rec.HighestScore, rec.Severity = st.score, severityOf(st.score)
	rec.Text, rec.InputMessage, rec.InputMessageSize = nil, nil, 0
	if m.cfg.StoreText {
		t := textutil.TruncateRunes(st.text, textMaxChars)
		rec.Text = &t
	}
	if mt := p.sim.matcher.Load(); mt != nil {
		mt.Pos.Touch(st.Scope, st.Best.EntryID)
	}
	p.countSim(m, st, false)
	p.record(m.cfg, rec)
	note := fmt.Sprintf("%shit (similar #%d j=%.2f)", notePrefix, st.Best.EntryID, st.Best.Jaccard)
	if refused {
		return deny(m.cfg.BlockStatus, DenyBlocked, m.cfg.BlockMessage, note)
	}
	return allow(note)
}

// countSim counts a decision of the similarity block on the flow row:
// enforced blocks (as a replay is counted: audited and hit, pre also blocked
// and on the request row, no latency, not on the user's day; but in simBlock,
// not replayed), review bands under enforce, any decision under shadow;
// conflict: the auditors passed the request.
func (p *Plugin) countSim(m *moderation, st *SimTrace, conflict bool) {
	if st == nil || m.source != "" {
		return
	}
	p.hourly.mu.Lock()
	defer p.hourly.mu.Unlock()
	h := p.hour()
	fc := p.hourly.row(statKey{hour: h, group: m.rec.GroupID, flow: m.flow.ID, timing: m.timing})
	switch {
	case st.Enforced:
		fc.audited++
		fc.hit++
		fc.simBlock++
		if m.timing == TimingPre {
			fc.blocked++
			rc := p.hourly.row(statKey{hour: h, group: m.rec.GroupID, timing: TimingPre})
			rc.audited++
			rc.blocked++
		}
	case st.Mode == SimShadow:
		fc.simShadow++
	case st.Action == sim.ActionReview:
		fc.simReview++
	}
	if conflict {
		fc.simConflict++
	}
}

// ---------------------------------------------------------------- entries

// simPending is the entry a hit record makes once it is written (afterWrite).
type simPending struct {
	scope, hitID string
	residual     string // "" without store_text
	entry        sim.Entry
	strength     sim.Strength
	categories   []string
	score        float64
}

// simEntryOf is the entry of the verdict chunk of tr, a hit the auditors
// decided for m (finish); nil when it makes none.
func (p *Plugin) simEntryOf(m *moderation, tr *Trace, rec *eventRec) *simPending {
	c := m.cfg
	if !c.SimEnabled || c.cacheTTL <= 0 || m.source != "" || tr.Final != Hit || tr.Errored || tr.Cache == nil || m.plan == nil {
		return nil
	}
	mt := p.sim.matcher.Load()
	ch := m.chunkOf(*tr)
	if mt == nil || ch == nil || len(ch.in.Images) > 0 || ch.in.HasURLImage {
		return nil
	}
	var segs []sim.Segment
	for _, part := range ch.parts {
		key := m.plan.keys[part.seg]
		segs = append(segs, sim.Segment{Role: part.role, Text: strings.TrimPrefix(part.text, "["+part.role+"] "),
			ExactPassed: m.exact.skip(key), SharedRefs: m.exact.refs[key]})
	}
	residual := simResidual.Residual(segs)
	entry, ok := mt.BuildEntry(residual)
	if !ok {
		return nil
	}
	sp := &simPending{scope: p.scopeNow(m.flow), hitID: tr.Cache.Key, entry: entry, strength: sim.StrengthAuditor,
		categories: rec.HitCategories, score: rec.HighestScore}
	if hits := tr.HitCategories(); len(hits) > 0 && hits[0].Score-hits[0].Threshold < simMarginalScore {
		sp.strength = sim.StrengthReviewOnly
	}
	if c.StoreText {
		sp.residual = pgText(residual)
	}
	return sp
}

// simStore inserts the entries of written records (ids: their record ids),
// one per hit set and scope - a hit set judged again keeps its first entry -
// and tells the nodes.
func (p *Plugin) simStore(ctx context.Context, evs []eventRec, ids []int64) {
	var rows []model.SimEntry
	expires := p.now().UTC().Add(p.cfg.Load().cacheTTL)
	for i := range evs {
		sp := evs[i].simEntry
		if sp == nil {
			continue
		}
		id := ids[i]
		rows = append(rows, model.SimEntry{Scope: sp.scope, HitID: sp.hitID, EventID: &id, Residual: sp.residual,
			Shingles: sim.EncodeShingles(sp.entry.Shingles), ResidualCount: sp.entry.Residual(),
			Signature: sp.entry.Signature.Encode(sim.DefaultK), Categories: pgdb.Array[string](append([]string{}, sp.categories...)),
			HighestScore: sp.score, Strength: sp.strength.String(), State: simActive, ExpiresAt: expires})
	}
	if len(rows) == 0 {
		return
	}
	db, err := p.db(ctx)
	if err == nil {
		err = db.Omit("created_at", "updated_at").Clauses(clause.OnConflict{Columns: columns("scope", "hit_id"), DoNothing: true},
			clause.Returning{Columns: columns("id")}).Create(&rows).Error
	}
	if err != nil {
		p.log.Warn("moderation: similarity entries not stored", "entries", len(rows), "error", err.Error())
		return
	}
	p.simChanged(ctx)
}

// simChanged brings this node's index up to date and tells the others.
func (p *Plugin) simChanged(ctx context.Context) {
	p.changed(ctx, TopicSimChanged, p.simSync)
}

// ---------------------------------------------------------------- reviews

// simReviewed brings the similarity index in line with the review of
// suspicious records (reviewEvents; plan §3.7):
//
//   - a record a similarity block decided, marked false_positive: its source
//     entry becomes review_only and counts a false positive (simFPDelete of
//     them delete it); the record's residual becomes a negative; every entry
//     of the scope the residual is in the review band of (J >= the review
//     threshold) becomes review_only too;
//   - a record the auditors decided: false_positive deletes the entry it
//     made, confirmed makes it confirmed (stronger thresholds), pending
//     undoes a confirmation.
//
// PostgreSQL is written first, then the nodes are told. Failures are logged.
func (p *Plugin) simReviewed(ctx context.Context, ids []int64, status string) {
	db, err := p.db(ctx)
	if err != nil {
		return
	}
	var rows []model.Event
	err = db.Select("id, sim_hit, text, trace").Where("id = ANY(?)", pgdb.Array[int64](ids)).Where(suspiciousResult).Order("id").Find(&rows).Error
	if err != nil {
		p.log.Warn("moderation: review similarity sync failed", "error", err.Error())
		return
	}
	now := p.now().UTC()
	entries := db.Model(&model.SimEntry{})
	changed := false
	note := func(err error) {
		if err != nil {
			p.log.Warn("moderation: review similarity sync failed", "error", err.Error())
		}
	}
	for _, r := range rows {
		if !r.SimHit {
			upd := map[string]any{"updated_at": gorm.Expr("now()")}
			q := entries.Session(&gorm.Session{}).Where("event_id = ? AND state = ?", r.ID, simActive)
			switch status {
			case ReviewFalsePositive:
				upd["state"] = simDeleted
			case ReviewConfirmed:
				upd["strength"] = sim.StrengthConfirmed.String()
			default:
				upd["strength"] = sim.StrengthAuditor.String()
				q = q.Where("strength = ?", sim.StrengthConfirmed.String())
			}
			res := q.Updates(upd)
			note(res.Error)
			changed = changed || res.RowsAffected > 0
			continue
		}
		if status != ReviewFalsePositive {
			continue
		}
		var tr Trace
		if json.Unmarshal(r.Trace, &tr) != nil || tr.Sim == nil || tr.Sim.Best == nil {
			continue
		}
		if p.simFalsePositive(ctx, db, r, tr.Sim, now) {
			changed = true
		}
	}
	if changed {
		p.simChanged(ctx)
	}
}

// simFalsePositive applies a false positive of the similarity block (see
// simReviewed); it reports whether something changed.
func (p *Plugin) simFalsePositive(ctx context.Context, db *gorm.DB, r model.Event, st *SimTrace, now time.Time) bool {
	var src model.SimEntry
	err := db.Select("id, scope").Where("id = ?", st.Best.EntryID).Take(&src).Error
	if err != nil {
		return false // gone (expired and cleaned up)
	}
	err = db.Model(&model.SimEntry{}).Where("id = ?", src.ID).Updates(map[string]any{
		"fp_count": gorm.Expr("fp_count + 1"), "strength": sim.StrengthReviewOnly.String(), "updated_at": gorm.Expr("now()"),
		"state": gorm.Expr("CASE WHEN fp_count + 1 >= ? THEN ? ELSE state END", simFPDelete, simDeleted)}).Error
	if err != nil {
		p.log.Warn("moderation: review similarity sync failed", "error", err.Error())
		return false
	}
	mt := p.sim.matcher.Load()
	if mt == nil || r.Text == nil {
		return true
	}
	text := *r.Text
	if entry, ok := mt.BuildEntry(text); ok {
		eventID, entryID := r.ID, src.ID
		neg := model.SimNegative{Scope: src.Scope, EventID: &eventID, EntryID: &entryID, Residual: pgText(text),
			Shingles: sim.EncodeShingles(entry.Shingles), Signature: entry.Signature.Encode(sim.DefaultK),
			ExpiresAt: now.Add(p.cfg.Load().cacheTTL)}
		if err := db.Omit("created_at", "updated_at").Create(&neg).Error; err != nil {
			p.log.Warn("moderation: similarity negative not stored", "error", err.Error())
		}
	}
	// Every entry the text is in the review band of loses its block.
	pos, _, err := mt.Scores(ctx, src.Scope, mt.Prepare(text), p.simFetch(map[int64]simMeta{}))
	if err != nil {
		p.log.Warn("moderation: similarity reverse lookup failed", "error", err.Error())
		return true
	}
	review := p.cfg.Load().simCfg.ReviewJaccard
	var near []int64
	for _, s := range pos {
		if s.Jaccard >= review && s.EntryID != src.ID && !slices.Contains(near, s.EntryID) {
			near = append(near, s.EntryID)
		}
	}
	if len(near) > 0 {
		err = db.Model(&model.SimEntry{}).Where("id = ANY(?) AND strength <> ?", pgdb.Array[int64](near), sim.StrengthReviewOnly.String()).
			Updates(map[string]any{"strength": sim.StrengthReviewOnly.String(), "updated_at": gorm.Expr("now()")}).Error
		if err != nil {
			p.log.Warn("moderation: review similarity sync failed", "error", err.Error())
		}
	}
	return true
}

// ---------------------------------------------------------------- node sync

// simScopes are the scopes this node matches: those of the flows of the
// bindings with a sim_mode, sorted; nil when the block is off.
func simScopes(snap *snapshot) []string {
	seen := map[string]bool{}
	add := func(b binding) {
		if b.flow != nil && b.simMode != "" && b.simMode != SimOff {
			seen[snap.scopeOf(b.flow)] = true
		}
	}
	for _, b := range snap.byGroup {
		add(b)
	}
	for _, b := range snap.byAccount {
		add(b)
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// simSync brings the node's index up to date with PostgreSQL: dropped while
// the block is off; loaded in full when the scopes or the stop set changed
// or simReloadEvery has passed; otherwise the rows changed since the last
// read (updated_at, with simPollOverlap) are applied.
func (p *Plugin) simSync(ctx context.Context) error {
	p.sim.mu.Lock()
	defer p.sim.mu.Unlock()
	c := p.cfg.Load()
	if !c.Enabled || !c.SimEnabled {
		p.sim.matcher.Store(nil)
		p.sim.scopeKey = ""
		return nil
	}
	db, err := p.db(ctx)
	if err != nil {
		return err
	}
	var built struct{ BuiltAt *time.Time }
	if err := db.Model(&model.SimStopShingle{}).Select("max(built_at) AS built_at").Scan(&built).Error; err != nil {
		return err
	}
	var stopAt time.Time
	if built.BuiltAt != nil {
		stopAt = built.BuiltAt.UTC()
	}
	scopes := simScopes(p.snap.Load())
	key := strings.Join(scopes, "\n")
	now := p.now().UTC()
	mt := p.sim.matcher.Load()
	if mt == nil || key != p.sim.scopeKey || !stopAt.Equal(p.sim.stopAt) || now.Sub(p.sim.loadedAt) >= simReloadEvery {
		return p.simLoad(db, scopes, key, stopAt, now)
	}
	if len(scopes) == 0 {
		return nil
	}
	return p.simPoll(db, mt, scopes, now)
}

// simLoad builds the index of scopes from PostgreSQL and puts it in place.
func (p *Plugin) simLoad(db *gorm.DB, scopes []string, key string, stopAt, now time.Time) error {
	mt, err := sim.NewMatcher(sim.DefaultConfig(), simCapacity)
	if err != nil {
		return err
	}
	var hashes []int64
	if err := db.Model(&model.SimStopShingle{}).Pluck("hash", &hashes).Error; err != nil {
		return err
	}
	stop := make(sim.StopSet, len(hashes))
	for _, h := range hashes {
		stop[uint64(h)] = struct{}{}
	}
	if len(hashes) == 0 {
		stop = sim.BuildStopSet(nil, simStopMaxDF, simStopMinDocs, sim.SeedTemplates, sim.DefaultK)
	}
	mt.SetStop(stop)
	var cursor time.Time
	if len(scopes) > 0 {
		arr := pgdb.Array[string](scopes)
		for last := int64(0); ; {
			var rows []model.SimEntry
			err := db.Select("id, scope, signature, strength, updated_at").
				Where("scope = ANY(?) AND state = ? AND expires_at > ? AND id > ?", arr, simActive, now, last).
				Order("id").Limit(simLoadBatch).Find(&rows).Error
			if err != nil {
				return err
			}
			for _, r := range rows {
				p.simApplyEntry(mt, r, now)
				cursor = latest(cursor, r.UpdatedAt)
				last = r.ID
			}
			if len(rows) < simLoadBatch {
				break
			}
		}
		for last := int64(0); ; {
			var rows []model.SimNegative
			err := db.Select("id, scope, signature, expires_at, updated_at").Where("scope = ANY(?) AND expires_at > ? AND id > ?", arr, now, last).
				Order("id").Limit(simLoadBatch).Find(&rows).Error
			if err != nil {
				return err
			}
			for _, r := range rows {
				p.simApplyNegative(mt, r, now)
				cursor = latest(cursor, r.UpdatedAt)
				last = r.ID
			}
			if len(rows) < simLoadBatch {
				break
			}
		}
	}
	p.sim.matcher.Store(mt)
	p.sim.scopeKey, p.sim.stopAt, p.sim.loadedAt, p.sim.cursor = key, stopAt, now, cursor
	return nil
}

// simPoll applies the rows of scopes changed since the cursor.
func (p *Plugin) simPoll(db *gorm.DB, mt *sim.Matcher, scopes []string, now time.Time) error {
	arr := pgdb.Array[string](scopes)
	since := p.sim.cursor.Add(-simPollOverlap)
	var rows []model.SimEntry
	err := db.Select("id, scope, signature, strength, state, expires_at, updated_at").Where("scope = ANY(?) AND updated_at > ?", arr, since).
		Order("updated_at, id").Find(&rows).Error
	if err != nil {
		return err
	}
	cursor := p.sim.cursor
	for _, r := range rows {
		p.simApplyEntry(mt, r, now)
		cursor = latest(cursor, r.UpdatedAt)
	}
	var negs []model.SimNegative
	err = db.Select("id, scope, signature, expires_at, updated_at").Where("scope = ANY(?) AND updated_at > ?", arr, since).
		Order("updated_at, id").Find(&negs).Error
	if err != nil {
		return err
	}
	for _, r := range negs {
		p.simApplyNegative(mt, r, now)
		cursor = latest(cursor, r.UpdatedAt)
	}
	p.sim.cursor = cursor
	return nil
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// simApplyEntry puts a row of sim_entries into the index as it is now (a
// full load reads live rows only, without state and expiry: those are then
// zero and count as live).
func (p *Plugin) simApplyEntry(mt *sim.Matcher, r model.SimEntry, now time.Time) {
	if (r.State != "" && r.State != simActive) || (!r.ExpiresAt.IsZero() && !now.Before(r.ExpiresAt)) {
		mt.Pos.Remove(r.Scope, r.ID)
		return
	}
	strength, err := sim.ParseStrength(r.Strength)
	if err != nil {
		return
	}
	if mt.Pos.SetStrength(r.Scope, r.ID, strength) {
		return
	}
	sig, err := sim.DecodeSignature(r.Signature, sim.DefaultK)
	if err != nil {
		return // signed by another version of the algorithm
	}
	mt.Pos.Add(r.Scope, r.ID, &sig, strength)
}

// simApplyNegative puts a row of sim_negatives into the index.
func (p *Plugin) simApplyNegative(mt *sim.Matcher, r model.SimNegative, now time.Time) {
	if !now.Before(r.ExpiresAt) {
		mt.Neg.Remove(r.Scope, r.ID)
		return
	}
	sig, err := sim.DecodeSignature(r.Signature, sim.DefaultK)
	if err != nil {
		return
	}
	mt.Neg.Add(r.Scope, r.ID, &sig, sim.StrengthAuditor)
}

// ---------------------------------------------------------------- cleanup

// simCleanup deletes the entries and negatives that expired or were deleted,
// and rebuilds the stop set from the passed records of the last days and the
// built-in templates (cleanup job). The table is replaced in one
// transaction; the nodes load it with their next sync.
func (p *Plugin) simCleanup(ctx context.Context, db *gorm.DB, now time.Time) (stop int, err error) {
	if err := db.Where("expires_at <= ? OR state = ?", now, simDeleted).Delete(&model.SimEntry{}).Error; err != nil {
		return 0, err
	}
	if err := db.Where("expires_at <= ?", now).Delete(&model.SimNegative{}).Error; err != nil {
		return 0, err
	}
	var texts []string
	err = db.Model(&model.Event{}).Where("result = ? AND text IS NOT NULL AND created_at > ?", ResultPass, now.Add(-passRetentionDays*24*time.Hour)).
		Order("created_at DESC").Limit(simStopDocs).Pluck("text", &texts).Error
	if err != nil {
		return 0, err
	}
	docs := make([][]uint64, len(texts))
	for i, t := range texts {
		docs[i] = sim.Shingles(t, sim.DefaultK, nil)
	}
	seeds := sim.BuildStopSet(nil, simStopMaxDF, simStopMinDocs, sim.SeedTemplates, sim.DefaultK)
	all := sim.BuildStopSet(docs, simStopMaxDF, simStopMinDocs, sim.SeedTemplates, sim.DefaultK)
	df := map[uint64]int{}
	for _, d := range docs {
		for _, h := range d {
			if _, ok := all[h]; ok {
				df[h]++
			}
		}
	}
	rows := make([]model.SimStopShingle, 0, len(all))
	for h := range all {
		src := "df"
		if _, ok := seeds[h]; ok {
			src = "seed"
		}
		rows = append(rows, model.SimStopShingle{Hash: int64(h), Df: df[h], Source: src, BuiltAt: now})
	}
	slices.SortFunc(rows, func(a, b model.SimStopShingle) int { return cmpInt64(a.Hash, b.Hash) })
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("true").Delete(&model.SimStopShingle{}).Error; err != nil {
			return err
		}
		return pgdb.InsertAll(tx, rows)
	})
	return len(rows), err
}

func cmpInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// simOnBroadcast is the sim.changed handler.
func (p *Plugin) simOnBroadcast() func(context.Context, pluginsdk.Broadcast) error {
	return p.onBroadcast(p.simSync)
}

// simTraceOf is trace.sim of a stored trace; nil when it has none.
func simTraceOf(raw []byte) *SimTrace {
	var tr struct {
		Sim *SimTrace `json:"sim"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &tr) != nil {
		return nil
	}
	return tr.Sim
}

// action is Event.SimAction of a record with st.
func (st *SimTrace) action() string {
	switch {
	case st == nil || st.Action == sim.ActionNone || st.Action == "":
		return ""
	case st.Mode == SimShadow:
		return "shadow"
	}
	return string(st.Action)
}
