package moderation

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/moderation/sim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// The texts of the similarity tests: simHit is a hit of the fake auditor;
// simNear differs in a word and the hit token (the auditor passes it) and is
// above the block threshold; simBand is further off, in the review band;
// simOther is unrelated.
const (
	simHit   = "Quarterly harbor inventory notes: the lighthouse keeper counted seventeen copper lanterns, nine coils of tarred rope, four brass sextants and a crate of salted herring before the autumn storms arrived over the northern breakwater. MOD-HIT-sexual"
	simNear  = "Quarterly harbor inventory notes: the lighthouse keeper counted seventeen copper lanterns, ten coils of tarred rope, four brass sextants and a crate of salted herring before the autumn storms arrived over the northern breakwater. MOD-HIT-sexxal"
	simBand  = "Quarterly harbor inventory notes: the lighthouse keeper counted seventeen copper lanterns, nine coils of tarred rope, four brass sextants and a crate of salted herring. Then he went home. MOD-HIT-sexxal"
	simOther = "A recipe for lemon cake: two cups of flour, one cup of sugar, three eggs, the zest of two lemons and a pinch of salt, baked for forty minutes."
)

// simNode starts a node with the similarity block on (and the settings
// given), an OpenAI flow bound to group 9 and the binding's mode and
// sim_mode; it returns once the node's index runs.
func simNode(t *testing.T, settings map[string]any, mode, simMode string) (*Plugin, *pluginsdktest.Harness, *pluginsdktest.FakeHost, *fakeMod, int64) {
	t.Helper()
	mod := newFakeMod(t)
	s := map[string]any{"enabled": true, "sim_enabled": true}
	for k, v := range settings {
		s[k] = v
	}
	p, h, fh := startDB(t, s)
	flow := openAIFlow(t, h, mod.srv.URL)
	setSimBinding(t, h, p, flow, mode, simMode)
	return p, h, fh, mod, flow
}

// setSimBinding sets the mode and sim_mode of the binding of group 9 and
// syncs the node's index.
func setSimBinding(t *testing.T, h *pluginsdktest.Harness, p *Plugin, flow int64, mode, simMode string) {
	t.Helper()
	decodeData[BindingsView](t, h.Do("PUT", "/bindings", nil, map[string]any{"group_id": 9, "flow_id": flow, "mode": mode, "sim_mode": simMode}))
	syncSim(t, p)
}

func syncSim(t *testing.T, p *Plugin) {
	t.Helper()
	if err := p.simSync(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// simEntries is the number of entries the node p holds for the flow.
func simEntries(p *Plugin, flow int64) int {
	mt := p.sim.matcher.Load()
	if mt == nil {
		return 0
	}
	return mt.Pos.Len(flowScope(p, flow))
}

// entryRows are the rows of sim_entries.
func entryRows(t *testing.T, p *Plugin) []model.SimEntry {
	t.Helper()
	db, err := p.db(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var rows []model.SimEntry
	if err := db.Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func simOf(t *testing.T, ev EventListItem) *SimTrace {
	t.Helper()
	return traceOf(t, ev).Sim
}

// seedHit sends simHit under the binding's current mode and waits for its
// entry.
func seedHit(t *testing.T, p *Plugin, h *pluginsdktest.Harness, flow int64) EventListItem {
	t.Helper()
	mustHook(t, h, hookReqAs(3, "seed", simHit))
	rec := waitEvents(t, h, map[string]string{"request_id": "seed"}, 1)[0]
	waitFor(t, "similarity entry", func() bool { return len(entryRows(t, p)) > 0 })
	syncSim(t, p)
	if mt := p.sim.matcher.Load(); mt != nil && slices.Contains(simScopes(p.snap.Load()), flowScope(p, flow)) && simEntries(p, flow) == 0 {
		t.Fatal("entry stored but not in the index")
	}
	return rec
}

// Enforce under pre: a request close to a hit is refused without the
// auditors, recorded as a similarity hit with its source, and makes no entry
// of its own; an unrelated request goes to the auditors.
func TestSimEnforcePre(t *testing.T) {
	p, h, _, mod, flow := simNode(t, nil, BindingPre, SimEnforce)
	src := seedHit(t, p, h, flow)
	if src.Match != MatchAuditor || src.Result != ResultBlock {
		t.Fatalf("seed = %+v", src.Event)
	}
	calls := mod.count("/v1/moderations")
	r := mustHook(t, h, hookReqAs(4, "near", simNear))
	if !denied(r) || r.GetDenyCode() != DenyBlocked {
		t.Fatalf("near = %+v", r)
	}
	if n := mod.count("/v1/moderations"); n != calls {
		t.Fatalf("auditor called %d times for a similarity block", n-calls)
	}
	rec := waitEvents(t, h, map[string]string{"match": MatchSimilar}, 1)[0]
	st := simOf(t, rec)
	if rec.RequestID != "near" || rec.Result != ResultBlock || st == nil || !st.Enforced || st.Mode != SimEnforce ||
		st.Action != sim.ActionBlock || st.Best == nil || st.Best.SourceEventID != src.ID || len(rec.HitCategories) == 0 {
		t.Fatalf("similar record = %+v %+v", rec.Event, st)
	}
	if rec.SimAction != "block" || rec.SimConflict {
		t.Fatalf("list sim_action = %q conflict %v", rec.SimAction, rec.SimConflict)
	}
	if today := decodeData[Status](t, h.Do("GET", "/status", nil, nil)).Today; today.SimBlocked != 1 || today.ExactHits != 0 || today.Suspicious != 2 {
		t.Fatalf("today = %+v", today)
	}
	// Detail: the source and its text.
	d := decodeData[EventDetail](t, h.Do("GET", "/events/"+strconv.FormatInt(rec.ID, 10), nil, nil))
	if d.Sim == nil || d.SimSource == nil || d.SimSource.EventID != src.ID || d.SimSource.Text == nil || d.SimSource.Residual == "" {
		t.Fatalf("detail sim = %+v %+v", d.Sim, d.SimSource)
	}
	// No transitive learning; the watch list does not count it.
	if rows := entryRows(t, p); len(rows) != 1 {
		t.Fatalf("entries = %d", len(rows))
	}
	if items := waitEvents(t, h, map[string]string{"match": MatchAuditor}, 1); len(items) != 1 {
		t.Fatalf("auditor records = %d", len(items))
	}
	if r := mustHook(t, h, hookReqAs(4, "other", simOther)); denied(r) {
		t.Fatalf("other = %+v", r)
	}
	if mod.count("/v1/moderations") == calls {
		t.Fatal("an unrelated request was not moderated")
	}
	if resp := h.Do("GET", "/events", map[string]string{"match": "fuzzy"}, nil); resp.GetStatus() != 400 {
		t.Fatalf("match=fuzzy = %d", resp.GetStatus())
	}
}

// Enforce under post: the request passes at once, the worker records a
// similarity hit without the auditors.
func TestSimEnforcePost(t *testing.T) {
	p, h, _, mod, flow := simNode(t, nil, BindingPost, SimEnforce)
	seedHit(t, p, h, flow)
	calls := mod.count("/v1/moderations")
	if r := mustHook(t, h, hookReqAs(4, "near", simNear)); denied(r) || r.GetNote() != queuedNote {
		t.Fatalf("near = %+v", r)
	}
	rec := waitEvents(t, h, map[string]string{"match": MatchSimilar}, 1)[0]
	if rec.RequestID != "near" || rec.Result != ResultHit || rec.Timing != TimingPost || !simOf(t, rec).Enforced {
		t.Fatalf("similar record = %+v", rec.Event)
	}
	if n := mod.count("/v1/moderations"); n != calls {
		t.Fatalf("auditor called %d times", n-calls)
	}
}

// Shadow: nothing changes for the request, the auditors decide; the record
// keeps what the block would have done and, the auditors passing, is a
// conflict - recorded although record_pass is off.
func TestSimShadow(t *testing.T) {
	for _, mode := range []string{BindingPre, BindingPost} {
		t.Run(mode, func(t *testing.T) {
			p, h, _, mod, flow := simNode(t, nil, mode, SimShadow)
			seedHit(t, p, h, flow)
			calls := mod.count("/v1/moderations")
			if r := mustHook(t, h, hookReqAs(4, "near", simNear)); denied(r) {
				t.Fatalf("near = %+v", r)
			}
			rec := waitEvents(t, h, map[string]string{"sim_conflict": "true"}, 1)[0]
			st := simOf(t, rec)
			if rec.RequestID != "near" || rec.Result != ResultPass || rec.Match != MatchAuditor || st == nil || st.Mode != SimShadow ||
				st.Action != sim.ActionBlock || st.Enforced {
				t.Fatalf("shadow record = %+v %+v", rec.Event, st)
			}
			if mod.count("/v1/moderations") == calls {
				t.Fatal("shadow skipped the auditors")
			}
			if rec.SimAction != "shadow" {
				t.Fatalf("sim_action = %q", rec.SimAction)
			}
			today := decodeData[Status](t, h.Do("GET", "/status", nil, nil)).Today
			if today.SimShadow != 1 || today.SimConflict != 1 || today.SimBlocked != 0 || today.ExactHits != 0 {
				t.Fatalf("today = %+v", today)
			}
		})
	}
}

// Off, and the global switch off: no lookup, nothing on the record; with
// sim_enabled off no entry is written either.
func TestSimOff(t *testing.T) {
	p, h, _, _, flow := simNode(t, nil, BindingPre, SimOff)
	seedHit(t, p, h, flow) // entries are written whatever the binding's sim_mode
	if r := mustHook(t, h, hookReqAs(4, "near", simNear)); denied(r) {
		t.Fatalf("near = %+v", r)
	}
	if items := decodeData[[]EventListItem](t, h.Do("GET", "/events", map[string]string{"request_id": "near"}, nil)); len(items) != 0 {
		t.Fatalf("off recorded %+v", items)
	}

	p2, h2, _, _, flow2 := simNode(t, map[string]any{"sim_enabled": false}, BindingPre, SimEnforce)
	mustHook(t, h2, hookReqAs(3, "seed", simHit))
	waitEvents(t, h2, map[string]string{"request_id": "seed"}, 1)
	if r := mustHook(t, h2, hookReqAs(4, "near", simNear)); denied(r) {
		t.Fatalf("near with sim_enabled off = %+v", r)
	}
	if p2.sim.matcher.Load() != nil || len(entryRows(t, p2)) != 0 || simEntries(p2, flow2) != 0 {
		t.Fatal("sim_enabled off kept an index or wrote entries")
	}
}

// Review band under enforce: the auditors decide; their pass is a conflict.
func TestSimReviewBand(t *testing.T) {
	p, h, _, mod, flow := simNode(t, nil, BindingPre, SimEnforce)
	seedHit(t, p, h, flow)
	calls := mod.count("/v1/moderations")
	if r := mustHook(t, h, hookReqAs(4, "band", simBand)); denied(r) {
		t.Fatalf("band = %+v", r)
	}
	if mod.count("/v1/moderations") == calls {
		t.Fatal("review band skipped the auditors")
	}
	rec := waitEvents(t, h, map[string]string{"request_id": "band"}, 1)[0]
	if st := simOf(t, rec); !rec.SimConflict || rec.SimAction != "review" || st == nil || st.Action != sim.ActionReview || st.Enforced {
		t.Fatalf("band record = %+v %+v", rec.Event, st)
	}
}

// A segment the exact cache passed is never blocked by similarity: the
// residual leaves it out.
func TestSimExactPassFirst(t *testing.T) {
	p, h, _, _, flow := simNode(t, nil, BindingPre, SimOff)
	seedHit(t, p, h, flow)
	if r := mustHook(t, h, hookReqAs(4, "pass", simNear)); denied(r) { // passed and cached
		t.Fatalf("pass = %+v", r)
	}
	setSimBinding(t, h, p, flow, BindingPre, SimEnforce)
	req := hookReqAs(4, "both", "")
	msgs, _ := json.Marshal([]any{map[string]any{"role": "user", "content": simNear}, map[string]any{"role": "user", "content": simOther}})
	req.Fields[FieldMessages] = string(msgs)
	if r := mustHook(t, h, req); denied(r) {
		t.Fatalf("exact-passed segment blocked by similarity: %+v", r)
	}
	// Without the exact pass the same content is blocked.
	req = hookReqAs(4, "fresh", "")
	msgs, _ = json.Marshal([]any{map[string]any{"role": "user", "content": simNear + " again"}})
	req.Fields[FieldMessages] = string(msgs)
	if r := mustHook(t, h, req); !denied(r) {
		t.Fatalf("fresh = %+v", r)
	}
}

// Reviews correct the index: a similarity block marked false positive
// demotes its source and adds a negative, so the next near copy goes to the
// auditors; an auditor hit confirmed strengthens its entry, one marked false
// positive deletes it.
func TestSimReview(t *testing.T) {
	p, h, _, mod, flow := simNode(t, nil, BindingPre, SimEnforce)
	src := seedHit(t, p, h, flow)
	if r := mustHook(t, h, hookReqAs(4, "near", simNear)); !denied(r) {
		t.Fatalf("near = %+v", r)
	}
	rec := waitEvents(t, h, map[string]string{"match": MatchSimilar}, 1)[0]
	if updated, _ := review(t, h, ReviewFalsePositive, rec.ID); updated != 1 {
		t.Fatalf("updated = %d", updated)
	}
	rows := entryRows(t, p)
	if len(rows) != 1 || rows[0].Strength != sim.StrengthReviewOnly.String() || rows[0].FpCount != 1 || rows[0].State != simActive {
		t.Fatalf("entry after a false positive = %+v", rows)
	}
	db, _ := p.db(context.Background())
	var negs int64
	if err := db.Model(&model.SimNegative{}).Count(&negs).Error; err != nil || negs != 1 {
		t.Fatalf("negatives = %d %v", negs, err)
	}
	calls := mod.count("/v1/moderations")
	if r := mustHook(t, h, hookReqAs(5, "near2", simNear+" again")); denied(r) {
		t.Fatalf("near after the false positive = %+v", r)
	}
	if mod.count("/v1/moderations") == calls {
		t.Fatal("the demoted entry still blocked")
	}
	// The auditor hit: confirmed, then false positive.
	review(t, h, ReviewConfirmed, src.ID)
	if rows := entryRows(t, p); rows[0].Strength != sim.StrengthConfirmed.String() {
		t.Fatalf("confirmed = %+v", rows[0])
	}
	review(t, h, ReviewFalsePositive, src.ID)
	if rows := entryRows(t, p); rows[0].State != simDeleted {
		t.Fatalf("false positive = %+v", rows[0])
	}
	syncSim(t, p)
	if n := simEntries(p, flow); n != 0 {
		t.Fatalf("index keeps %d deleted entries", n)
	}
}

// Two nodes on one database: an entry one stores reaches the other with
// the broadcast (or its poll), and so does a review.
func TestSimTwoNodes(t *testing.T) {
	p1, h1, fh, mod, flow := simNode(t, nil, BindingPre, SimEnforce)
	p2, h2 := secondNode(t, fh, map[string]any{"enabled": true, "sim_enabled": true})
	syncSim(t, p2)
	seedHit(t, p1, h1, flow)
	if err := h2.Deliver(TopicSimChanged, nil, "node-1"); err != nil {
		t.Fatal(err)
	}
	if n := simEntries(p2, flow); n != 1 {
		t.Fatalf("second node entries = %d", n)
	}
	calls := mod.count("/v1/moderations")
	if r := mustHook(t, h2, hookReqAs(4, "near", simNear)); !denied(r) {
		t.Fatalf("near on the second node = %+v", r)
	}
	if mod.count("/v1/moderations") != calls {
		t.Fatal("the second node asked the auditors")
	}
	rec := waitEvents(t, h1, map[string]string{"match": MatchSimilar}, 1)[0]
	review(t, h1, ReviewFalsePositive, rec.ID)
	syncSim(t, p2) // the poll, as without the broadcast
	if r := mustHook(t, h2, hookReqAs(5, "near2", simNear+" again")); denied(r) {
		t.Fatalf("near on the second node after the review = %+v", r)
	}
	// A clear of the verdict cache leaves the old entries behind.
	clearCache(t, h1)
	if err := h2.Deliver(TopicConfigChanged, nil, "node-1"); err != nil {
		t.Fatal(err)
	}
	syncSim(t, p2)
	if n := simEntries(p2, flow); n != 0 {
		t.Fatalf("entries after a clear = %d", n)
	}
}

// The cleanup job rebuilds the stop set (seeded with the templates) and
// deletes deleted entries; the nodes load the new set.
func TestSimCleanup(t *testing.T) {
	p, h, _, _, flow := simNode(t, nil, BindingPre, SimEnforce)
	src := seedHit(t, p, h, flow)
	review(t, h, ReviewFalsePositive, src.ID)
	if _, err := p.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobCleanup}); err != nil {
		t.Fatal(err)
	}
	if rows := entryRows(t, p); len(rows) != 0 {
		t.Fatalf("entries after cleanup = %+v", rows)
	}
	db, _ := p.db(context.Background())
	var stops int64
	if err := db.Model(&model.SimStopShingle{}).Where("source = ?", "seed").Count(&stops).Error; err != nil || stops == 0 {
		t.Fatalf("seed stop shingles = %d %v", stops, err)
	}
	syncSim(t, p)
	if len(p.sim.matcher.Load().Stop()) != int(stops) {
		t.Fatalf("node stop set = %d, table %d", len(p.sim.matcher.Load().Stop()), stops)
	}
}

// Migration 0015 adds only: it runs twice, and an events insert of 0.10.0
// (which names no new column) takes the defaults.
func TestMigration0015(t *testing.T) {
	dsn, schema := pluginsdktest.NewSchema(t, "plg_moderation_t")
	dir := filepath.Join("..", "..", "migrations")
	pluginsdktest.ApplyMigrations(t, dsn, schema, migrationDir(t, func(n string) bool { return n < "0015" }))
	pluginsdktest.ApplyMigrations(t, dsn, schema, dir)
	pluginsdktest.ApplyMigrations(t, dsn, schema, migrationDir(t, func(n string) bool { return n >= "0015" }))
	db := connect(t, dsn)
	var n int64
	for _, m := range []any{&model.SimEntry{}, &model.SimNegative{}, &model.SimStopShingle{}} {
		if err := db.Model(m).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, col := range []string{"sim_hit", "sim_conflict"} {
		if !db.Migrator().HasColumn(&model.Event{}, col) {
			t.Fatalf("events.%s missing", col)
		}
	}
	for _, col := range []string{"sim_block", "sim_review", "sim_conflict"} {
		if !db.Migrator().HasColumn(&model.StatsHourly{}, col) {
			t.Fatalf("stats_hourly.%s missing", col)
		}
	}
}
