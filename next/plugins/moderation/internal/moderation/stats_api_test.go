package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/batch"
)

func TestStatsAPIs(t *testing.T) {
	mod := newFakeMod(t)
	p, h, _ := startDB(t, map[string]any{"mode": ModeEnforce, "record_pass": true})
	flow := setupFlow(t, h, mod.srv.URL, []int64{9}, CombineAny, []string{AuditorOpenAI}, []string{AuditorTypeSafe})
	mustHook(t, h, hookReq("MOD-HIT-hate words"))   // overturned by stage 2
	mustHook(t, h, hookReq("MOD-HIT-sexual words")) // blocked
	mustHook(t, h, hookReq("clean text"))
	mustHook(t, h, hookReq("clean text")) // pass cache
	waitEvents(t, h, map[string]string{"result": "block"}, 1)
	// The watch list is written after the records commit (afterWrite).
	waitFor(t, "watch entry", func() bool { _, ok := (*p.watch.Load())[3]; return ok })

	st := decodeData[Status](t, h.Do("GET", "/status", map[string]string{"tz_offset_minutes": "480"}, nil))
	if st.Today.Audited != 4 || st.Today.Suspicious != 1 || st.Today.Blocked != 1 || st.Today.Overturned != 1 || st.Today.CacheSkipped != 1 {
		t.Fatalf("today = %+v", st.Today)
	}
	// The status bar: the master switch and the bindings by mode.
	if !st.Enabled || st.SimEnabled || st.Schemes != (SchemeCounts{Total: 1, Pre: 1}) {
		t.Fatalf("status bar = %v %v %+v", st.Enabled, st.SimEnabled, st.Schemes)
	}
	decodeData[BindingsView](t, h.Do("PUT", "/bindings", nil, map[string]any{"group_id": 10, "flow_id": flow, "sim_mode": SimShadow}))
	decodeData[BindingsView](t, h.Do("PUT", "/bindings", nil, map[string]any{"group_id": 11, "flow_id": 0}))
	for _, mode := range []string{ModeObserve, ModeOff} {
		if errs := h.Configure(map[string]any{"mode": mode, "record_pass": true, "sim_enabled": true}, nil); len(errs) > 0 {
			t.Fatal(errs)
		}
		got := decodeData[Status](t, h.Do("GET", "/status", nil, nil))
		if got.Enabled != (mode != ModeOff) || !got.SimEnabled || got.Schemes != (SchemeCounts{Total: 2, Pre: 1, Post: 1, SimShadow: 1}) {
			t.Fatalf("mode %s: status = %v %+v", mode, got.Enabled, got.Schemes)
		}
	}
	decodeData[map[string]any](t, h.Do("DELETE", "/bindings/10/0", nil, nil))
	decodeData[map[string]any](t, h.Do("DELETE", "/bindings/11/0", nil, nil))
	if errs := h.Configure(map[string]any{"mode": ModeEnforce, "record_pass": true}, nil); len(errs) > 0 {
		t.Fatal(errs)
	}
	if len(st.Funnels) != 1 || st.Funnels[0].FlowID != flow || len(st.Funnels[0].Stages) != 2 ||
		st.Funnels[0].Stages[0].Received != 3 || st.Funnels[0].Stages[1].Received != 2 || st.Funnels[0].Stages[1].Hit != 1 {
		t.Fatalf("funnels = %+v", st.Funnels)
	}
	// The refused user joined the watch list.
	if len(st.Auditors) != 2 || len(st.Channels) != 2 || st.AlertPercent != 5 || st.Watch.Watching != 1 || st.Watch.WatchingWithNew != 1 {
		t.Fatalf("status = %+v", st)
	}
	tr := decodeData[TrendResult](t, h.Do("GET", "/stats/trend", map[string]string{"granularity": "hour"}, nil))
	if len(tr.Flows) != 1 || len(tr.Flows[0].Points) != 1 || tr.Flows[0].Points[0].Hit != 1 || len(tr.Auditors) != 2 {
		t.Fatalf("trend = %+v", tr)
	}
	perf := decodeData[PerformanceResult](t, h.Do("GET", "/stats/performance", nil, nil))
	if perf.Summary.Count != 3 || len(perf.Auditors) != 2 { // the cached request adds no latency sample
		t.Fatalf("performance = %+v", perf.Summary)
	}
	if resp := h.Do("GET", "/stats/trend", map[string]string{"granularity": "week"}, nil); resp.GetStatus() != 400 {
		t.Fatalf("bad granularity = %d", resp.GetStatus())
	}
	cats := decodeData[CategoryStats](t, h.Do("GET", "/stats/categories", nil, nil))
	if cats.SuspiciousRequests != 1 || len(cats.Items) == 0 || cats.Items[0].Category != "sexual" {
		t.Fatalf("categories = %+v", cats)
	}
	flows := decodeData[[]FlowView](t, h.Do("GET", "/flows", nil, nil))
	if flows[0].Stats24h == nil || flows[0].Stats24h.Audited != 4 || flows[0].Stats24h.Suspicious != 1 {
		t.Fatalf("flow stats = %+v", flows[0].Stats24h)
	}
	auds := decodeData[[]AuditorView](t, h.Do("GET", "/auditors", nil, nil))
	if auds[0].Today == nil || auds[0].Today.Calls != 3 || auds[0].ChannelName == "" || !auds[0].ChannelEnabled {
		t.Fatalf("auditor = %+v", auds[0])
	}
	chans := decodeData[[]ChannelView](t, h.Do("GET", "/channels", nil, nil))
	if chans[0].Stats == nil || chans[0].Stats.Calls1h != 3 || len(chans[0].UsedBy) != 1 {
		t.Fatalf("channel = %+v", chans[0])
	}
	// The cleanup keeps statistics younger than stats_retention_days.
	if _, err := p.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobCleanup}); err != nil {
		t.Fatal(err)
	}
	if st := decodeData[Status](t, h.Do("GET", "/status", nil, nil)); st.Today.Audited != 4 {
		t.Fatalf("after cleanup = %+v", st.Today)
	}

	// A first-stage hit whose review stage failed: the hit stands, and the
	// flow row counts both the hit and the error, so the error rate shows
	// the broken review stage (new-api stats.go).
	kept := setupFlow(t, h, mod.srv.URL, []int64{10}, CombineAny, []string{AuditorOpenAI}, []string{AuditorTypeSafe})
	req := hookReq("MOD-HIT-violence JEV-500 words")
	req.Meta.GroupId = 10
	if r := mustHook(t, h, req); !denied(r) {
		t.Fatalf("hit with a failed review stage = %+v", r)
	}
	tr = decodeData[TrendResult](t, h.Do("GET", "/stats/trend", map[string]string{"granularity": "hour"}, nil))
	var row *FlowPoint
	for i := range tr.Flows {
		if tr.Flows[i].FlowID == kept && len(tr.Flows[i].Points) == 1 {
			row = &tr.Flows[i].Points[0]
		}
	}
	if row == nil || row.Audited != 1 || row.Hit != 1 || row.Blocked != 1 || row.Errors != 1 || row.Overturned != 0 {
		t.Fatalf("flow row = %+v (%+v)", row, tr.Flows)
	}
	// The stage rows: the first stage hit, the review stage errored.
	stages := map[int]AuditorPoint{}
	for _, a := range tr.Auditors {
		if a.FlowID == kept && len(a.Points) == 1 {
			stages[a.Stage] = a.Points[0]
		}
	}
	if stages[1].Hit != 1 || stages[1].Errors != 0 || stages[2].Hit != 0 || stages[2].Errors != 1 {
		t.Fatalf("stage rows = %+v", stages)
	}
	if st := decodeData[Status](t, h.Do("GET", "/status", nil, nil)); st.Today.Blocked != 2 || st.Today.Errors != 1 {
		t.Fatalf("today = %+v", st.Today)
	}
}

// Replayed hits show in /status and the trend: counted as suspicious (hit)
// and, of those, as replayed; a refused replay is a refused request without
// a latency sample.
func TestStatsCountReplays(t *testing.T) {
	mod := newFakeMod(t)
	_, h, _ := startDB(t, map[string]any{"mode": ModeEnforce})
	flow := setupFlow(t, h, mod.srv.URL, []int64{9}, CombineAny, []string{AuditorOpenAI})
	for i := range 3 {
		if r := mustHook(t, h, hookReq("MOD-HIT-sexual counted")); !denied(r) || strings.Contains(r.GetNote(), "replay") != (i > 0) {
			t.Fatalf("request %d = %+v", i, r)
		}
	}
	st := decodeData[Status](t, h.Do("GET", "/status", nil, nil))
	if st.Today.Audited != 3 || st.Today.Suspicious != 3 || st.Today.Replayed != 2 || st.Today.Blocked != 3 || st.Today.AuditorCalls != 1 {
		t.Fatalf("today = %+v", st.Today)
	}
	if len(st.Funnels) != 1 || st.Funnels[0].Suspicious != 3 || st.Funnels[0].Blocked != 3 || st.Funnels[0].Stages[0].Received != 1 {
		t.Fatalf("funnel = %+v", st.Funnels)
	}
	tr := decodeData[TrendResult](t, h.Do("GET", "/stats/trend", map[string]string{"granularity": "hour"}, nil))
	if len(tr.Flows) != 1 || tr.Flows[0].FlowID != flow || len(tr.Flows[0].Points) != 1 {
		t.Fatalf("trend = %+v", tr.Flows)
	}
	if pt := tr.Flows[0].Points[0]; pt.Audited != 3 || pt.Hit != 3 || pt.Replayed != 2 || pt.Blocked != 3 {
		t.Fatalf("trend point = %+v", pt)
	}
	// The replays are requests of the pre path, without a latency sample.
	if perf := decodeData[PerformanceResult](t, h.Do("GET", "/stats/performance", nil, nil)); perf.Summary.Count != 1 {
		t.Fatalf("performance = %+v", perf.Summary)
	}
}

// A flow is saved and in effect at once (0.16.0): a save that changes the
// spec is the next version, one that does not keeps the version; the total
// timeout "automatic" (0) is kept as such and resolved in effect; a rollback
// restores a version as it was saved.
func TestFlowSaveTimeoutAndDelete(t *testing.T) {
	mod := newFakeMod(t)
	_, h, _ := startDB(t, map[string]any{"mode": ModeObserve})
	flow := setupFlow(t, h, mod.srv.URL, []int64{9}, CombineAny, []string{AuditorOpenAI}, []string{AuditorTypeSafe})
	f := decodeData[FlowView](t, h.Do("GET", fmt.Sprintf("/flows/%d", flow), nil, nil))
	if f.Spec.TotalTimeoutMs != 0 || !f.AutoTimeout || f.EffectiveTimeoutMs != 3000+8000 || f.StageTimeoutSumMs != 11000 || f.Version != 1 ||
		len(f.Legacy) != 0 || f.SavedAt == nil {
		t.Fatalf("flow = %+v", f)
	}
	path := fmt.Sprintf("/flows/%d", flow)
	spec := *f.Spec
	if same := decodeData[FlowView](t, h.Do("PUT", path, nil, map[string]any{"name": "renamed", "spec": spec})); same.Version != 1 || same.Name != "renamed" {
		t.Fatalf("save without a spec change = %+v", same)
	}
	spec.TotalTimeoutMs = 5000
	if f = decodeData[FlowView](t, h.Do("PUT", path, nil, map[string]any{"name": "f", "spec": spec, "expected_version": 1})); f.Version != 2 ||
		f.AutoTimeout || f.EffectiveTimeoutMs != 5000 {
		t.Fatalf("v2 = %+v", f)
	}
	for _, c := range []struct{ version, specMs, effectiveMs int }{{1, 0, 11000}, {2, 5000, 5000}} {
		f = decodeData[FlowView](t, h.Do("POST", path+"/rollback", nil, map[string]any{"version": c.version, "expected_version": f.Version}))
		if f.Spec.TotalTimeoutMs != c.specMs || f.EffectiveTimeoutMs != c.effectiveMs || f.AutoTimeout != (c.specMs == 0) {
			t.Fatalf("rollback to v%d: %+v", c.version, f)
		}
	}
	items := decodeData[map[string]any](t, h.Do("GET", path+"/versions", nil, nil))
	if items["current_version"].(float64) != 4 {
		t.Fatalf("versions = %v", items)
	}
	// What a save no longer takes: all, at least n, fallback, sample_rate,
	// more than 4 stages.
	for name, bad := range map[string]Spec{
		"all":         {Stages: []Stage{{Auditors: spec.Stages[0].Auditors, Combine: CombineAll}}},
		"at_least":    {Stages: []Stage{{Auditors: spec.Stages[0].Auditors, Combine: CombineAtLeast, N: 1}}},
		"fallback":    {Stages: []Stage{spec.Stages[0], {Auditors: spec.Stages[1].Auditors, Fallback: true}}},
		"sample_rate": {SampleRate: 50, Stages: spec.Stages},
		"5 stages":    {Stages: []Stage{spec.Stages[0], spec.Stages[1], spec.Stages[0], spec.Stages[1], spec.Stages[0]}},
	} {
		if resp := h.Do("PUT", path, nil, map[string]any{"name": "f", "spec": bad}); resp.GetStatus() != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, resp.GetStatus(), resp.GetBody())
		}
	}
	if resp := h.Do("DELETE", fmt.Sprintf("/flows/%d", flow), nil, nil); resp.GetStatus() != 409 || !strings.Contains(string(resp.GetBody()), "flow_in_use") {
		t.Fatalf("delete in use = %d %s", resp.GetStatus(), resp.GetBody())
	}
	decodeData[FlowView](t, h.Do("PUT", fmt.Sprintf("/flows/%d/enabled", flow), nil, map[string]any{"enabled": false}))
	decodeData[map[string]any](t, h.Do("DELETE", fmt.Sprintf("/flows/%d", flow), nil, nil))
}

// A version of an earlier release with all, at least n or fallback stages
// runs as it is and is marked legacy (FlowView.Legacy).
func TestFlowLegacyStages(t *testing.T) {
	mod := newFakeMod(t)
	_, h, _ := startDB(t, map[string]any{"mode": ModeEnforce})
	flow := setupFlow(t, h, mod.srv.URL, []int64{9}, CombineAll, []string{AuditorOpenAI, AuditorTypeSafe})
	f := decodeData[FlowView](t, h.Do("GET", fmt.Sprintf("/flows/%d", flow), nil, nil))
	if !slices.Equal(f.Legacy, []string{LegacyCombineAll}) || f.Spec.Stages[0].Combine != CombineAll || f.Spec.SampleRate != 0 {
		t.Fatalf("legacy flow = %+v", f)
	}
	// all: the OpenAI hit alone does not decide.
	if r := mustHook(t, h, hookReq("MOD-HIT-hate words")); denied(r) {
		t.Fatalf("legacy all = %+v", r)
	}
}

func TestWatchListFiltersAndSeen(t *testing.T) {
	mod := newFakeMod(t)
	p, h, fh := startDB(t, map[string]any{"mode": ModeObserve})
	setupFlow(t, h, mod.srv.URL, []int64{9}, CombineAny, []string{AuditorOpenAI})
	mustHook(t, h, hookReqAs(11, "", "MOD-HIT-violence one"))
	mustHook(t, h, hookReqAs(12, "", "MOD-HIT-sexual one"))
	mustHook(t, h, hookReqAs(12, "", "MOD-HIT-sexual two"))
	list := func(q map[string]string) []WatchItem {
		var items []WatchItem
		waitFor(t, "watch list", func() bool {
			items = decodeData[[]WatchItem](t, h.Do("GET", "/watchlist", q, nil))
			return q["new_only"] != "" || len(items) > 0
		})
		return items
	}
	waitFor(t, "both users", func() bool { return len(list(map[string]string{})) == 2 })
	waitFor(t, "user 12 hits", func() bool { return list(map[string]string{"user_id": "12"})[0].HitsSinceSeen == 2 })
	items := list(map[string]string{"sort": "total"})
	if items[0].UserID != 12 || items[0].SuspiciousTotal != 2 || items[0].GroupID != 9 || items[0].Flow == nil ||
		len(items[0].TopCategories) == 0 || items[0].TopCategories[0].Category != "sexual" {
		t.Fatalf("watch items = %+v", items)
	}
	if items[1].UserID != 11 || items[0].Staff {
		t.Fatalf("watch items = %+v", items)
	}
	if got := list(map[string]string{"category": "violence"}); len(got) != 1 || got[0].UserID != 11 {
		t.Fatalf("category filter = %+v", got)
	}
	if got := list(map[string]string{"user_ids": "11,99"}); len(got) != 1 || got[0].UserID != 11 {
		t.Fatalf("user_ids filter = %+v", got)
	}
	decodeData[map[string]any](t, h.Do("POST", "/watchlist/12/seen", nil, nil))
	if got := list(map[string]string{"new_only": "true"}); len(got) != 1 || got[0].UserID != 11 {
		t.Fatalf("new_only after seen = %+v", got)
	}
	// Absolute expiry and reason go to the history; the answer is the entry
	// as stored (level is no longer taken: the list only records).
	w := decodeData[Watch](t, h.Do("PATCH", "/watchlist/11", nil, map[string]any{"level": "enforce", "expires_at": "2099-01-01T00:00:00Z", "reason": "manual check"}))
	if w.ExpiresAt == nil || w.ExpiresAt.Year() != 2099 || w.HitsSinceSeen != 1 || w.Source != "auto" {
		t.Fatalf("absolute expiry = %+v", w)
	}
	evs := decodeData[[]WatchEvent](t, h.Do("GET", "/watchlist/11/events", nil, nil))
	if evs[0].Action != "update" || evs[0].Reason != "manual check" {
		t.Fatalf("history = %+v", evs[0])
	}
	// The detail drawer answers for any user.
	d := decodeData[UserDetail](t, h.Do("GET", "/users/11", nil, nil))
	if d.Watch == nil || d.Watch.HitsSinceSeen != 1 || d.Summary.Total != 1 || d.Summary.Pending != 1 ||
		d.Context.GroupID == nil || *d.Context.GroupID != 9 || d.Context.Flow == nil ||
		len(d.Context.Sources) != 1 || !d.Context.Sources[0].Current || len(d.Daily) != 1 || d.Daily[0].Suspicious != 1 {
		t.Fatalf("detail = %+v", d)
	}
	if d := decodeData[UserDetail](t, h.Do("GET", "/users/55", nil, nil)); d.Watch != nil || d.Summary.Total != 0 || d.Context.GroupID != nil ||
		d.Daily == nil || d.Context.Sources == nil {
		t.Fatalf("unknown user detail = %+v", d)
	}
	// Removing can record the reason.
	if resp := h.Do("DELETE", "/watchlist/11", map[string]string{"reason": "no longer suspicious"}, nil); resp.GetStatus() != 200 {
		t.Fatalf("delete with reason = %d %s", resp.GetStatus(), resp.GetBody())
	}
	if evs := decodeData[[]WatchEvent](t, h.Do("GET", "/watchlist/11/events", nil, nil)); evs[0].Action != "remove" || evs[0].Reason != "no longer suspicious" {
		t.Fatalf("remove history = %+v", evs[0])
	}
	// Without days or expires_at an entry gets watch_days; days 0 = none.
	if w := decodeData[Watch](t, h.Do("POST", "/watchlist", nil, map[string]any{"user_id": 31})); w.ExpiresAt == nil {
		t.Fatal("new entry without expiry")
	}
	if w := decodeData[Watch](t, h.Do("PATCH", "/watchlist/31", nil, map[string]any{"days": 0})); w.ExpiresAt != nil {
		t.Fatalf("explicit days 0 = %v", w.ExpiresAt)
	}
	// Moderators are not put on the watch list by hand.
	fh.Authz = func(uid int64, _ string) bool { return uid == 77 }
	for _, path := range []string{"/watchlist"} {
		if resp := h.Do("POST", path, nil, map[string]any{"user_id": 77}); resp.GetStatus() != 400 || !strings.Contains(string(resp.GetBody()), `"staff"`) {
			t.Fatalf("staff %s = %d %s", path, resp.GetStatus(), resp.GetBody())
		}
	}
	// A user the core does not know is not watched (new-api
	// AddModerationWatch); the console gets names of a page in one call, only
	// for users the plugin's records name (32 exists but has none).
	for _, path := range []string{"/watchlist"} {
		if resp := h.Do("POST", path, nil, map[string]any{"user_id": 999}); resp.GetStatus() != http.StatusNotFound || !strings.Contains(string(resp.GetBody()), "user_not_found") {
			t.Fatalf("%s unknown user = %d %s", path, resp.GetStatus(), resp.GetBody())
		}
	}
	if us := decodeData[[]CoreUser](t, h.Do("GET", "/users", map[string]string{"ids": "31,32,999"}, nil)); len(us) != 1 || us[0].ID != 31 || us[0].DisplayName != "user 31" {
		t.Fatalf("users = %+v", us)
	}
	// A daily statistics row alone (every moderated user has one) does not
	// make a user answerable: it would let a moderator list active users.
	db, _ := p.db(context.Background())
	if err := db.Exec(`INSERT INTO plg_moderation__user_daily (day, user_id, audited) VALUES (current_date, 33, 1)`).Error; err != nil {
		t.Fatal(err)
	}
	if us := decodeData[[]CoreUser](t, h.Do("GET", "/users", map[string]string{"ids": "33"}, nil)); len(us) != 0 {
		t.Fatalf("user_daily alone answered: %+v", us)
	}
}

func TestErrorRateAlertAndNotice(t *testing.T) {
	mod := newFakeMod(t)
	var mu sync.Mutex
	var got []notice
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n notice
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &n)
		if !strings.HasPrefix(r.Header.Get("X-Signature"), "sha256=") {
			n.Event = "unsigned"
		}
		mu.Lock()
		got = append(got, n)
		mu.Unlock()
	}))
	t.Cleanup(hook.Close)
	p, h, _ := startDB(t, map[string]any{"mode": ModeObserve, "notify_webhook_url": hook.URL, "notify_webhook_secret": "s3"})
	setupFlow(t, h, mod.srv.URL, []int64{9}, CombineAny, []string{AuditorOpenAI})
	for i := range minAlertSamples {
		mustHook(t, h, hookReqAs(3, "", fmt.Sprintf("MOD-500 %d", i)))
	}
	waitFor(t, "errors counted", func() bool {
		st := decodeData[Status](t, h.Do("GET", "/status", nil, nil))
		return st.Today.Errors == minAlertSamples
	})
	for range 2 { // the second run sees the same state: no second notice
		if _, err := p.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobAlerts}); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "notice", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got) > 0
	})
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0].Event != NoticeFlowErrorRate || got[0].Data["audited"] != float64(minAlertSamples) {
		t.Fatalf("notices = %+v", got)
	}
}

func TestDraftTryAndChannelProxy(t *testing.T) {
	mod := newFakeMod(t)
	var proxied sync.Map
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// An HTTP proxy gets the absolute URL; forward it to the fake upstream.
		proxied.Store(r.URL.Path, true)
		req, _ := http.NewRequest(r.Method, mod.srv.URL+r.URL.Path, r.Body)
		req.Header = r.Header
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(proxy.Close)
	_, h, _ := startDB(t, map[string]any{"mode": ModeObserve})
	ch := decodeData[ChannelView](t, h.Do("POST", "/channels", nil, map[string]any{"type": ChannelOpenAI, "name": "o", "base_url": "http://upstream.invalid",
		"api_key": "k", "proxy": "http://user:pw@" + strings.TrimPrefix(proxy.URL, "http://")}))
	if !ch.HasProxy || strings.Contains(ch.Proxy, "pw") || !strings.Contains(ch.Proxy, "user") {
		t.Fatalf("channel proxy = %+v", ch)
	}
	ct := decodeData[ChannelTestResult](t, h.Do("POST", fmt.Sprintf("/channels/%d/test", ch.ID), nil, nil))
	if _, ok := proxied.Load("/v1/moderations"); !ct.OK || !ok {
		t.Fatalf("test through proxy = %+v", ct)
	}
	if ct.URL != "http://upstream.invalid/v1/moderations" {
		t.Fatalf("test url = %q", ct.URL)
	}
	// Sending back the redacted proxy the console was shown keeps the real one.
	if resp := h.Do("PUT", fmt.Sprintf("/channels/%d", ch.ID), nil, map[string]any{"name": "o2", "base_url": "http://upstream.invalid", "proxy": ch.Proxy}); resp.GetStatus() != 200 {
		t.Fatalf("redacted proxy round trip = %d %s", resp.GetStatus(), resp.GetBody())
	}
	proxied.Clear()
	if ct := decodeData[ChannelTestResult](t, h.Do("POST", fmt.Sprintf("/channels/%d/test", ch.ID), nil, nil)); !ct.OK {
		t.Fatalf("test after round trip = %+v", ct)
	}
	if _, ok := proxied.Load("/v1/moderations"); !ok {
		t.Fatal("the proxy was lost by the round trip")
	}
	if resp := h.Do("PUT", fmt.Sprintf("/channels/%d", ch.ID), nil, map[string]any{"name": "o", "base_url": "http://upstream.invalid", "proxy": ""}); resp.GetStatus() != 400 ||
		!strings.Contains(string(resp.GetBody()), "api_key") {
		t.Fatalf("proxy change without key = %d %s", resp.GetStatus(), resp.GetBody())
	}
	if resp := h.Do("PUT", fmt.Sprintf("/channels/%d", ch.ID), nil, map[string]any{"name": "o", "base_url": "http://upstream.invalid", "proxy": "ftp://x"}); resp.GetStatus() != 400 {
		t.Fatalf("bad proxy = %d", resp.GetStatus())
	}
	// An unsaved auditor can be tried against a saved channel.
	try := decodeData[TryResult](t, h.Do("POST", "/auditors/try", nil, map[string]any{"text": "MOD-HIT-violence",
		"draft": map[string]any{"name": "d", "type": AuditorOpenAI, "channel_id": ch.ID}}))
	if !try.Hit || try.TopCategory != "violence" {
		t.Fatalf("draft try = %+v", try)
	}
	if resp := h.Do("POST", "/auditors/try", nil, map[string]any{"text": "x"}); resp.GetStatus() != 400 {
		t.Fatalf("try without draft = %d", resp.GetStatus())
	}
	if resp := h.Do("POST", "/auditors/try", nil, map[string]any{"text": "x", "draft": map[string]any{"config": "nope"}}); resp.GetStatus() != 400 {
		t.Fatalf("try with a malformed draft = %d", resp.GetStatus())
	}
	if resp := h.Do("POST", "/auditors/try", nil, map[string]any{"text": "x", "draft": map[string]any{"type": AuditorTypeSafe, "channel_id": ch.ID}}); resp.GetStatus() != 400 ||
		!strings.Contains(string(resp.GetBody()), "type_mismatch") {
		t.Fatalf("try on a channel of another type = %d %s", resp.GetStatus(), resp.GetBody())
	}
}

func TestMessageParts(t *testing.T) {
	parts, ok := MessageParts("openai.chat", `[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"https://x/a.png"}},
		{"type":"image_url","image_url":"iVBORw0KGgoAAA"}]}]`)
	if !ok || len(parts) != 3 || parts[1].Kind != "url" || parts[2].Src != "data:image/png;base64,iVBORw0KGgoAAA" {
		t.Fatalf("openai parts = %+v", parts)
	}
	parts, _ = MessageParts("gemini.generate", `[{"role":"user","parts":[{"text":"a"},{"inlineData":{"mimeType":"image/jpeg","data":"/9j/x"}}]}]`)
	if len(parts) != 2 || parts[1].Mime != "image/jpeg" {
		t.Fatalf("gemini parts = %+v", parts)
	}
	if got := MessageText("anthropic.messages", `[{"role":"user","content":"a  b"},{"role":"user","content":[{"type":"image","source":{"data":"zz"}}]}]`); got != "a b [图片]" {
		t.Fatalf("text = %q", got)
	}
	// The display shows what the hook moderated: a Gemini PDF is no image.
	parts, _ = MessageParts("gemini.generate", `[{"role":"user","parts":[{"text":"a"},{"inlineData":{"mimeType":"application/pdf","data":"JVBERi0x"}}]}]`)
	if len(parts) != 1 || parts[0].Type != "text" {
		t.Fatalf("gemini pdf parts = %+v", parts)
	}
	if _, ok := MessageParts("openai.chat", "not json"); ok {
		t.Fatal("invalid JSON parsed")
	}
}

// testRec is a record as finish builds it.
func testRec(uid int64, requestID, result, highest string, cats ...string) eventRec {
	now := time.Now().UTC()
	r := eventRec{At: now, RequestID: requestID, UserID: uid, GroupID: 9, Timing: TimingPost, Result: result,
		HighestCategory: highest, HitCategories: append([]string{}, cats...), Trace: []byte(`{}`), KeepUntil: now.Add(time.Hour)}
	if result == ResultHit {
		r.Severity = "high"
	}
	return r
}

// Suspicious records drive the watch list and must not be lost: a failed
// batch writes them again one by one, a full queue stores them in the
// background (the hook does not wait).
func TestSuspiciousRecordsAreKept(t *testing.T) {
	mod := newFakeMod(t)
	p, h, _ := startDB(t, map[string]any{"mode": ModeObserve, "record_pass": true})
	setupFlow(t, h, mod.srv.URL, []int64{9}, CombineAny, []string{AuditorOpenAI})
	ctx := context.Background()
	bad := testRec(40, "bad", ResultPass, "")
	bad.Trace = []byte(`not json`) // jsonb refuses it
	evs := []eventRec{bad, testRec(41, "kept", ResultHit, "violence", "violence")}
	if err := p.storeEvents(ctx, evs); err == nil {
		t.Fatal("a batch with an invalid trace was written")
	}
	if kept := p.retrySuspicious(ctx, evs); kept != 1 {
		t.Fatalf("retried %d suspicious records", kept)
	}
	waitEvents(t, h, map[string]string{"request_id": "kept"}, 1)
	if d := decodeData[UserDetail](t, h.Do("GET", "/users/41", nil, nil)); d.Watch == nil {
		t.Fatal("the retried hit did not reach the watch list")
	}

	// A writer that no longer reads, with its one slot taken: the queue is full.
	full := batch.New(ctx, 1, func(context.Context, []eventRec) error { return nil }, nil)
	if err := full.Stop(); err != nil {
		t.Fatal(err)
	}
	full.Send(eventRec{})
	p.eventWriter = full
	mustHook(t, h, hookReqAs(42, "full-hit", "MOD-HIT-violence queue full"))
	mustHook(t, h, hookReqAs(42, "full-pass", "a clean request while full"))
	waitEvents(t, h, map[string]string{"request_id": "full-hit"}, 1)
	waitFor(t, "the pass dropped", func() bool {
		for _, q := range decodeData[Status](t, h.Do("GET", "/status", nil, nil)).Queue {
			if q.Name == "records" && q.Dropped == 1 {
				return true
			}
		}
		return false
	})
	if n := len(decodeData[[]EventListItem](t, h.Do("GET", "/events", map[string]string{"request_id": "full-pass"}, nil))); n != 0 {
		t.Fatalf("pass written while the queue was full: %d", n)
	}
}

// A prompt with NUL bytes (and invalid UTF-8) is stored: PostgreSQL text
// and jsonb columns refuse them, and a lost suspicious record would keep the
// user off the watch list and out of the ban count (team review 2026-10-31
// P1-5).
func TestSuspiciousRecordWithNULIsStored(t *testing.T) {
	mod := newFakeMod(t)
	p, h, _ := startDB(t, map[string]any{"mode": ModeObserve, "ban_threshold": 1})
	setupFlow(t, h, mod.srv.URL, []int64{9}, CombineAny, []string{AuditorOpenAI})
	// Through the hook: the text, the stored first-stage messages and the
	// metadata all carry NUL.
	req := hookReqAs(43, "nul\x00-hit", "MOD-HIT-violence \x00 with \xff nul")
	req.Meta.Endpoint, req.Meta.SessionFingerprint = "/v1/messages\x00", "fp\x00"
	mustHook(t, h, req)
	ev := waitEvents(t, h, map[string]string{"user_id": "43", "result": "hit"}, 1)
	if ev[0].RequestID != "nul-hit" || ev[0].Endpoint != "/v1/messages" {
		t.Fatalf("record = %+v", ev[0].Event)
	}
	in := decodeData[map[string]any](t, h.Do("GET", fmt.Sprintf("/events/%d/input", ev[0].ID), nil, nil))
	if !strings.Contains(fmt.Sprint(in["messages"]), "MOD-HIT-violence") {
		t.Fatalf("input = %v", in)
	}
	waitFor(t, "watch entry", func() bool { _, ok := (*p.watch.Load())[43]; return ok })
	if d := decodeData[UserDetail](t, h.Do("GET", "/users/43", nil, nil)); d.Watch == nil {
		t.Fatal("the hit did not reach the watch list")
	}
	// Directly: an upstream reason with \u0000 in the trace, NUL in the text.
	rec := testRec(44, "direct\x00", ResultHit, "violence", "violence\x00")
	text := "nul \x00 byte"
	msg := `[{"role":"user","content":"a\u0000b"}]`
	rec.Text, rec.InputMessage, rec.InputMessageSize = &text, &msg, len(msg)
	rec.Trace = []byte(`{"stages":[{"outcomes":[{"reason":"x\u0000y"}]}],"final":"hit"}`)
	if err := p.storeEvents(context.Background(), []eventRec{rec}); err != nil {
		t.Fatalf("store: %v", err)
	}
	if ev := waitEvents(t, h, map[string]string{"user_id": "44"}, 1); ev[0].RequestID != "direct" {
		t.Fatalf("record = %+v", ev[0].Event)
	}
}

// The watch list ranks and filters by the highest category of each record;
// reviews only touch suspicious records.
func TestWatchHighestCategoryAndReview(t *testing.T) {
	p, h, _ := startDB(t, map[string]any{"mode": ModeObserve, "record_pass": true})
	ctx := context.Background()
	evs := []eventRec{testRec(51, "a", ResultHit, "violence", "violence", "hate"), testRec(51, "b", ResultHit, ""),
		testRec(51, "c", ResultPass, "")}
	if err := p.storeEvents(ctx, evs); err != nil {
		t.Fatal(err)
	}
	items := decodeData[[]WatchItem](t, h.Do("GET", "/watchlist", map[string]string{"user_id": "51"}, nil))
	if len(items) != 1 || items[0].SuspiciousTotal != 2 || len(items[0].TopCategories) != 1 || items[0].TopCategories[0].Category != "violence" ||
		items[0].TopOther != 1 {
		t.Fatalf("watch item = %+v", items)
	}
	if got := decodeData[[]WatchItem](t, h.Do("GET", "/watchlist", map[string]string{"category": "hate"}, nil)); len(got) != 0 {
		t.Fatalf("category filter by any hit category = %+v", got)
	}
	if got := decodeData[[]WatchItem](t, h.Do("GET", "/watchlist", map[string]string{"category": "violence"}, nil)); len(got) != 1 {
		t.Fatalf("category filter = %+v", got)
	}
	all := waitEvents(t, h, map[string]string{"user_id": "51"}, 3)
	ids := make([]int64, 0, len(all))
	for _, e := range all {
		ids = append(ids, e.ID)
	}
	out := decodeData[map[string]any](t, h.Do("POST", "/events/review", nil, map[string]any{"ids": ids, "status": "confirmed"}))
	if out["updated"] != float64(2) {
		t.Fatalf("review = %v", out)
	}
	if pass := decodeData[[]EventListItem](t, h.Do("GET", "/events", map[string]string{"request_id": "c"}, nil)); pass[0].ReviewStatus != "pending" {
		t.Fatalf("pass record reviewed: %+v", pass[0])
	}
}

// failingAuthz makes AuthzCheck fail while fail is set.
type failingAuthz struct {
	pluginsdk.Host
	fail *atomic.Bool
}

func (h failingAuthz) AuthzCheck(ctx context.Context, uid int64, perm string) (bool, error) {
	if h.fail.Load() {
		return false, errors.New("authz unavailable")
	}
	return h.Host.AuthzCheck(ctx, uid, perm)
}

// A user whose moderator check fails keeps the daily counts for a later
// flush instead of being written as a non-moderator.
func TestStaffCheckFailureKeepsDailyCounts(t *testing.T) {
	p, _, _ := startDB(t, map[string]any{"mode": ModeObserve})
	var fail atomic.Bool
	fail.Store(true)
	q := New()
	q.host = failingAuthz{Host: p.host, fail: &fail}
	ctx := context.Background()
	db, err := q.db(ctx)
	if err != nil {
		t.Fatal(err)
	}
	suspicious := func() (n int64) {
		if err := db.Raw(`SELECT coalesce(sum(suspicious), 0) FROM plg_moderation__user_daily WHERE user_id = 61`).Row().Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	q.countUser(61, 9, ResultHit, "high")
	q.flushStats(ctx)
	if n := suspicious(); n != 0 {
		t.Fatalf("written with an unknown staff status: %d", n)
	}
	fail.Store(false)
	q.flushStats(ctx)
	if n := suspicious(); n != 1 {
		t.Fatalf("kept counts not written: %d", n)
	}
}

// Day buckets of /costs start at the caller's midnight, like the statistics.
func TestCostDaysFollowCallerOffset(t *testing.T) {
	p, h, _ := startDB(t, map[string]any{"mode": ModeObserve})
	ctx := context.Background()
	db, err := p.db(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 15:00 and 17:00 UTC of yesterday: one UTC day, two days at UTC+8
	// (whose midnight is 16:00 UTC).
	y := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	if err := db.Exec(`INSERT INTO plg_moderation__costs (hour, channel_id, source, priced_calls, cost) VALUES (?, 1, 'audit', 1, 1), (?, 1, 'audit', 1, 2)`,
		y.Add(15*time.Hour), y.Add(17*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	days := func(offset string) map[time.Time]string {
		out := map[time.Time]string{}
		for _, pt := range decodeData[CostReport](t, h.Do("GET", "/costs", map[string]string{"range": "7d", "tz_offset_minutes": offset}, nil)).Trend {
			if pt.Cost != formatCost(0) {
				out[pt.Bucket.UTC()] = pt.Cost
			}
		}
		return out
	}
	if utc := days("0"); len(utc) != 1 || utc[y] != "3.00000000" {
		t.Fatalf("UTC days = %v", utc)
	}
	if local := days("480"); len(local) != 2 || local[y.Add(-8*time.Hour)] != "1.00000000" || local[y.Add(16*time.Hour)] != "2.00000000" {
		t.Fatalf("UTC+8 days = %v", local)
	}
}

// TestDayStartIgnoresTimeZoneOfTime: pgx hands timestamptz back in the
// host's zone; the caller's day must not depend on it.
func TestDayStartIgnoresTimeZoneOfTime(t *testing.T) {
	utc := time.Date(2026, 10, 30, 17, 0, 0, 0, time.UTC) // 01:00 on the 31st at UTC+8
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("west", -7*3600), time.FixedZone("east", 9*3600)} {
		at := utc.In(zone)
		if got := (clock{}).dayStart(at); !got.Equal(time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("UTC day of %v = %v", at, got)
		}
		if got := (clock{offset: 8 * time.Hour}).dayStart(at); !got.Equal(time.Date(2026, 10, 30, 16, 0, 0, 0, time.UTC)) {
			t.Errorf("UTC+8 day of %v = %v", at, got)
		}
	}
}

// The status counts the watch entries and those with new hits.
func TestStatusWatchingWithNew(t *testing.T) {
	mod := newFakeMod(t)
	_, h, _ := startDB(t, map[string]any{"mode": ModeEnforce})
	setupFlow(t, h, mod.srv.URL, []int64{9}, CombineAny, []string{AuditorOpenAI})
	decodeData[Watch](t, h.Do("POST", "/watchlist", nil, map[string]any{"user_id": 5}))
	counts := func() WatchCounts {
		t.Helper()
		return decodeData[Status](t, h.Do("GET", "/status", nil, nil)).Watch
	}
	if got := counts(); got != (WatchCounts{Watching: 1}) {
		t.Fatalf("before the hits: %+v", got)
	}
	for _, uid := range []int64{3, 5} {
		mustHook(t, h, hookReqAs(uid, "", fmt.Sprintf("MOD-HIT-sexual by user %d", uid)))
	}
	want := WatchCounts{Watching: 2, WatchingWithNew: 2}
	waitFor(t, "the hits on the watch list", func() bool { return counts() == want })
	if resp := h.Do("POST", "/watchlist/3/seen", nil, nil); resp.GetStatus() != http.StatusOK {
		t.Fatalf("mark seen: %d %s", resp.GetStatus(), resp.GetBody())
	}
	want.WatchingWithNew = 1
	if got := counts(); got != want {
		t.Fatalf("after marking user 3 seen: %+v, want %+v", got, want)
	}
}

// The alert state of a flow stays in the KV namespace 0.7.x used, so an
// alert that is going on during an upgrade does not fire again.
func TestAlertStateKeepsItsNamespace(t *testing.T) {
	mod := newFakeMod(t)
	p, h, _ := startDB(t, map[string]any{"mode": ModeObserve})
	flow := setupFlow(t, h, mod.srv.URL, []int64{9}, CombineAny, []string{AuditorOpenAI})
	ctx := context.Background()
	if alertNamespace != "pass" || alertNamespace == kvNamespace {
		t.Fatalf("alert namespace %q (verdict cache: %q)", alertNamespace, kvNamespace)
	}
	// A 0.7.x node alerted for the flow.
	if err := p.host.KV().Set(ctx, "pass", alertKey(flow), []byte{1}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if was, err := p.alerted(ctx, flow); err != nil || !was {
		t.Fatalf("alert state of 0.7.x not seen: %v %v", was, err)
	}
	// Still over the threshold after the upgrade: no second notice.
	for i := range minAlertSamples {
		mustHook(t, h, hookReqAs(3, "", fmt.Sprintf("MOD-500 %d", i)))
	}
	waitFor(t, "errors counted", func() bool {
		return decodeData[Status](t, h.Do("GET", "/status", nil, nil)).Today.Errors == minAlertSamples
	})
	resp, err := p.RunJob(ctx, &pluginv1.RunJobRequest{JobId: JobAlerts})
	if err != nil || !strings.Contains(resp.GetMessage(), " 0 alerts") {
		t.Fatalf("alert job = %q %v", resp.GetMessage(), err)
	}
	// The state is written where the other versions read it.
	p.setAlerted(ctx, flow, false)
	if _, found, err := p.host.KV().Get(ctx, "pass", alertKey(flow)); err != nil || found {
		t.Fatalf("alert state not cleared in the shared namespace: %v %v", found, err)
	}
	p.setAlerted(ctx, flow, true)
	if _, found, _ := p.host.KV().Get(ctx, "pass", alertKey(flow)); !found {
		t.Fatal("alert state not written to the shared namespace")
	}
	if _, found, _ := p.host.KV().Get(ctx, kvNamespace, alertKey(flow)); found {
		t.Fatal("alert state written to the verdict cache namespace")
	}
}
