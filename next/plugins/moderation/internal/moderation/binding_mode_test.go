package moderation

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// The binding that applies decides how a request is moderated (CONTRACTS
// §72.18): account within the group > account in any group > group >
// default, a stale binding passed over for the next one. bindingSnapshot
// gives each binding a sample rate of its own (group*10 + account).
func TestBindingDecidesHandling(t *testing.T) {
	s := deadBindingSnapshot([]int64{1, 2, 3}, map[int64]string{4: FallbackDisabled},
		[3]int64{0, 0, 1}, [3]int64{9, 0, 2}, [3]int64{10, 0, 4}, [3]int64{9, 7, 3}, [3]int64{0, 7, 2}, [3]int64{12, 8, 4})
	for _, tc := range []struct {
		group, account int64
		key            [2]int64 // the binding that applies
	}{
		{9, 0, [2]int64{9, 0}},
		{5, 0, [2]int64{0, 0}},
		{10, 0, [2]int64{0, 0}}, // its flow is disabled
		{9, 7, [2]int64{9, 7}},
		{5, 7, [2]int64{0, 7}},
		{12, 8, [2]int64{0, 0}}, // the account binding is stale
		{9, 6, [2]int64{9, 0}},
	} {
		var m flowMatch
		if tc.account == 0 {
			_, m = s.flowFor(tc.group)
		} else {
			_, m = s.flowForAccount(tc.group, tc.account)
		}
		if [2]int64{m.group, m.account} != tc.key || m.sampleRate != int(tc.key[0]*10+tc.key[1]) || !m.pre() {
			t.Errorf("group %d account %d: binding %d/%d rate %d pre %v, want %v", tc.group, tc.account, m.group, m.account, m.sampleRate, m.pre(), tc.key)
		}
	}
	// No binding applies: not moderated, nothing decides.
	if f, m := emptySnapshot().flowFor(9); f != nil || m.pre() || m.mode != "" {
		t.Fatalf("no binding = %v %+v", f, m)
	}
}

// PUT /bindings takes mode and sample_rate: defaults for a new binding,
// kept when absent from an update, validated; the requests follow them at
// once. The sim_mode of a 0.16.0 console is ignored (removed in 0.16.1).
func TestBindingModeAPI(t *testing.T) {
	mod := newFakeMod(t)
	_, h, _ := startDB(t, map[string]any{"enabled": true})
	flow := setupFlow(t, h, mod.srv.URL, nil, CombineAny, []string{AuditorOpenAI})
	put := func(body map[string]any) *pluginv1.HTTPResponse {
		t.Helper()
		body["group_id"], body["flow_id"] = 9, flow
		return h.Do("PUT", "/bindings", nil, body)
	}
	binding := func() Binding {
		t.Helper()
		for _, b := range decodeData[BindingsView](t, h.Do("GET", "/bindings", nil, nil)).Bindings {
			if b.GroupID == 9 && b.AccountID == 0 {
				return b
			}
		}
		t.Fatal("binding of group 9 missing")
		return Binding{}
	}
	for field, body := range map[string]map[string]any{
		"mode": {"mode": "enforce"}, "sample_rate": {"sample_rate": 101},
	} {
		if resp := put(body); resp.GetStatus() != http.StatusBadRequest || !strings.Contains(string(resp.GetBody()), `"`+field+`"`) {
			t.Fatalf("invalid %s = %d %s", field, resp.GetStatus(), resp.GetBody())
		}
	}
	decodeData[BindingsView](t, put(map[string]any{}))
	if b := binding(); b.Mode != BindingPost || b.SampleRate != 100 || b.Kind != BindingGroup {
		t.Fatalf("new binding = %+v", b)
	}
	if r := mustHook(t, h, hookReq("MOD-HIT-sexual post")); denied(r) || r.GetNote() != queuedNote {
		t.Fatalf("post = %+v", r)
	}
	decodeData[BindingsView](t, put(map[string]any{"mode": BindingPre, "sim_mode": "on"}))
	if b := binding(); b.Mode != BindingPre || b.SampleRate != 100 {
		t.Fatalf("pre binding = %+v", b)
	}
	if raw := string(h.Do("GET", "/bindings", nil, nil).GetBody()); strings.Contains(raw, "sim_mode") {
		t.Fatalf("bindings still report sim_mode: %s", raw)
	}
	if r := mustHook(t, h, hookReq("MOD-HIT-sexual pre")); !denied(r) {
		t.Fatalf("pre = %+v", r)
	}
	// Post at 0 percent: nothing is moderated; pre ignores the rate.
	decodeData[BindingsView](t, put(map[string]any{"sample_rate": 0}))
	if b := binding(); b.Mode != BindingPre || b.SampleRate != 0 {
		t.Fatalf("rate kept the rest = %+v", b)
	}
	if r := mustHook(t, h, hookReq("MOD-HIT-sexual pre at 0")); !denied(r) {
		t.Fatalf("pre at 0 percent = %+v", r)
	}
	decodeData[BindingsView](t, put(map[string]any{"mode": BindingPost}))
	if r := mustHook(t, h, hookReq("MOD-HIT-sexual post at 0")); denied(r) || r.GetNote() != "" {
		t.Fatalf("post at 0 percent = %+v", r)
	}
	// POST /test by the binding of a group, and by a flow's version.
	decodeData[BindingsView](t, put(map[string]any{"sample_rate": 100}))
	res := decodeData[TestResult](t, h.Do("POST", "/test", nil, map[string]any{"text": "MOD-HIT-sexual", "group_id": 9}))
	if res.FlowID != flow || res.Timing != TimingPost || res.Refused || res.Binding == nil || res.Binding.GroupID != 9 || res.Binding.Mode != BindingPost {
		t.Fatalf("test by group = %+v", res)
	}
	res = decodeData[TestResult](t, h.Do("POST", "/test", nil, map[string]any{"text": "MOD-HIT-sexual", "flow_id": flow, "version": 1}))
	if res.FlowID != flow || res.FlowVersion != 1 || res.Timing != TimingPre || !res.Refused || res.Binding != nil || res.Result != ResultHit {
		t.Fatalf("test by flow = %+v", res)
	}
	if resp := h.Do("POST", "/test", nil, map[string]any{"text": "x", "group_id": 77}); resp.GetStatus() != http.StatusBadRequest {
		t.Fatalf("test without a binding = %d", resp.GetStatus())
	}
	// llm_questions auditors are no longer created.
	ch := decodeData[ChannelView](t, h.Do("POST", "/channels", nil, map[string]any{"type": ChannelLLM, "name": "llm", "base_url": mod.srv.URL,
		"api_key": "k", "protocol": "openai_chat", "model": "m"}))
	if resp := h.Do("POST", "/auditors", nil, map[string]any{"name": "q", "type": AuditorLLMQuestions, "channel_id": ch.ID}); resp.GetStatus() != http.StatusBadRequest ||
		!strings.Contains(string(resp.GetBody()), `"retired"`) {
		t.Fatalf("llm_questions create = %d %s", resp.GetStatus(), resp.GetBody())
	}
}

// The one-time conversions of 0.16.0 (upgrade.go): the legacy mode becomes
// the binding modes, the flows' sample rates the bindings', the Jev default
// set the questions of the auditors that asked it; once, under the marks of
// config_state.
func TestUpgradeConversions(t *testing.T) {
	mod := newFakeMod(t)
	set := llmqQuestions()
	p, h, _ := startDB(t, map[string]any{"mode": ModeEnforce, "jev_default_set": set})
	ctx := context.Background()
	waitFor(t, "the start conversion", p.upgraded.Load)
	channels := map[string]int64{}
	jev := newAuditor(t, h, mod.srv.URL, AuditorTypeSafe, channels)
	own := newAuditor(t, h, mod.srv.URL, AuditorTypeSafe, channels)
	openai := newAuditor(t, h, mod.srv.URL, AuditorOpenAI, channels)
	half := publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, jev)}})
	full := publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, openai)}})
	db, err := p.db(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if err == nil {
			err = db.Exec(sql, args...).Error
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// As 0.15.x left them: bindings at the defaults, the sample rate in the
	// spec, auditors without questions (own has its own), nothing converted.
	exec(`UPDATE plg_moderation__flows SET published = jsonb_set(published, '{sample_rate}', '40') WHERE id = ?`, half)
	exec(`INSERT INTO plg_moderation__flow_groups (group_id, flow_id) VALUES (0, ?), (9, ?), (10, 0)`, half, full)
	exec(`INSERT INTO plg_moderation__flow_accounts (group_id, account_id, flow_id) VALUES (0, 7, ?)`, half)
	exec(`UPDATE plg_moderation__auditors SET config = '{}' WHERE id IN (?, ?)`, jev, openai)
	exec(`UPDATE plg_moderation__auditors SET config = '{"questions":{"items":[{"category":"sexual","question":"own","threshold":0.5}]}}' WHERE id = ?`, own)
	exec(`UPDATE plg_moderation__config_state SET binding_mode_converted = false, jev_defaults_copied = false`)
	p.upgraded.Store(false)
	if err := p.upgradeOnce(ctx); err != nil || !p.upgraded.Load() {
		t.Fatalf("upgrade: %v", err)
	}
	type row struct {
		Mode       string
		SampleRate int
	}
	bindings := func() map[string]row {
		t.Helper()
		out := map[string]row{}
		for _, b := range decodeData[BindingsView](t, h.Do("GET", "/bindings", nil, nil)).Bindings {
			out[fmt.Sprintf("%d/%d", b.GroupID, b.AccountID)] = row{b.Mode, b.SampleRate}
		}
		return out
	}
	want := map[string]row{"0/0": {BindingPre, 40}, "9/0": {BindingPre, 100}, "10/0": {BindingPre, 100}, "0/7": {BindingPre, 40}}
	if got := bindings(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("bindings = %v, want %v", got, want)
	}
	questions := func(id int64) string {
		t.Helper()
		var cfg string
		if err := db.Raw(`SELECT config->>'questions' FROM plg_moderation__auditors WHERE id = ?`, id).Row().Scan(&cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	wantSet, _ := json.Marshal(set)
	var got, wantJSON any
	_ = json.Unmarshal([]byte(questions(jev)), &got)
	_ = json.Unmarshal(wantSet, &wantJSON)
	if fmt.Sprint(got) != fmt.Sprint(wantJSON) || !strings.Contains(questions(own), `"own"`) {
		t.Fatalf("questions: jev %s, own %s", questions(jev), questions(own))
	}
	var openaiCfg string
	if err := db.Raw(`SELECT config::text FROM plg_moderation__auditors WHERE id = ?`, openai).Row().Scan(&openaiCfg); err != nil || openaiCfg != "{}" {
		t.Fatalf("openai auditor config = %s %v", openaiCfg, err)
	}
	// The snapshot reloaded: the binding's mode decides at once.
	if r := mustHook(t, h, hookReq("MOD-HIT-sexual after the upgrade")); !denied(r) {
		t.Fatalf("pre after the upgrade = %+v", r)
	}
	// Once: a second run (another node, a restart) changes nothing.
	exec(`UPDATE plg_moderation__flow_groups SET mode = 'post' WHERE group_id = 9`)
	p.upgraded.Store(false)
	if err := p.upgradeOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := bindings(); got["9/0"].Mode != BindingPost {
		t.Fatalf("converted twice: %v", got)
	}
}

// Without the legacy mode enforce the bindings stay post; without a Jev
// default set the auditors keep asking the built-in one.
func TestUpgradeConversionsObserve(t *testing.T) {
	mod := newFakeMod(t)
	p, h, _ := startDB(t, map[string]any{"mode": ModeObserve})
	ctx := context.Background()
	waitFor(t, "the start conversion", p.upgraded.Load)
	jev := newAuditor(t, h, mod.srv.URL, AuditorTypeSafe, map[string]int64{})
	flow := publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, jev)}})
	db, err := p.db(ctx)
	if err == nil {
		err = db.Exec(`INSERT INTO plg_moderation__flow_groups (group_id, flow_id) VALUES (0, ?)`, flow).Error
	}
	if err == nil {
		err = db.Exec(`UPDATE plg_moderation__config_state SET binding_mode_converted = false, jev_defaults_copied = false`).Error
	}
	if err != nil {
		t.Fatal(err)
	}
	p.upgraded.Store(false)
	if err := p.upgradeOnce(ctx); err != nil {
		t.Fatal(err)
	}
	b := decodeData[BindingsView](t, h.Do("GET", "/bindings", nil, nil)).Bindings
	var questions *string
	if err := db.Raw(`SELECT config->>'questions' FROM plg_moderation__auditors WHERE id = ?`, jev).Row().Scan(&questions); err != nil {
		t.Fatal(err)
	}
	if len(b) != 1 || b[0].Mode != BindingPost || b[0].SampleRate != 100 || questions != nil {
		t.Fatalf("bindings %+v, questions %v", b, questions)
	}
}

// Migration 0014 only adds: the 0.15.x statements on the binding tables and
// config_state run before and after it (twice), their rows take the
// defaults, and the CHECKs refuse other values.
func TestMigration0014Rolling(t *testing.T) {
	dsn, schema := pluginsdktest.NewSchema(t, "plg_moderation_t")
	pluginsdktest.ApplyMigrations(t, dsn, schema, migrationDir(t, func(n string) bool { return n < "0014" }))
	db := connect(t, dsn)
	conn := sqlOf(t, db) // the 0.15.x statements, verbatim
	ctx := context.Background()
	write015 := func(group int64) {
		t.Helper()
		for _, q := range []string{
			`INSERT INTO "plg_moderation__flow_groups" ("group_id","flow_id") VALUES ($1,$2) ON CONFLICT ("group_id") DO UPDATE SET "flow_id"="excluded"."flow_id"`,
			`INSERT INTO "plg_moderation__flow_accounts" ("group_id","account_id","flow_id") VALUES ($1,$2,$2) ON CONFLICT ("group_id","account_id") DO UPDATE SET "flow_id"="excluded"."flow_id"`,
		} {
			if _, err := conn.ExecContext(ctx, q, group, group+1); err != nil {
				t.Fatalf("%.50s: %v", q, err)
			}
		}
		if err := drain(conn.QueryContext(ctx, `SELECT config_version, cache_epoch FROM plg_moderation__config_state WHERE id = 1`)); err != nil {
			t.Fatal(err)
		}
	}
	write015(1)
	only0014 := migrationDir(t, func(n string) bool { return strings.HasPrefix(n, "0014_") })
	pluginsdktest.ApplyMigrations(t, dsn, schema, only0014)
	pluginsdktest.ApplyMigrations(t, dsn, schema, only0014)
	write015(2)
	pluginsdktest.ApplyMigrations(t, dsn, schema, filepath.Join("..", "..", "migrations"))
	var bad int64
	if err := db.Raw(`SELECT count(*) FROM (SELECT mode, sim_mode, sample_rate FROM plg_moderation__flow_groups
		UNION ALL SELECT mode, sim_mode, sample_rate FROM plg_moderation__flow_accounts) b
		WHERE mode <> 'post' OR sim_mode <> 'off' OR sample_rate <> 100`).Row().Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("rows off the defaults: %d (%v)", bad, err)
	}
	var marks bool
	if err := db.Raw(`SELECT binding_mode_converted OR jev_defaults_copied FROM plg_moderation__config_state`).Row().Scan(&marks); err != nil || marks {
		t.Fatalf("marks = %v (%v)", marks, err)
	}
	for _, q := range []string{
		`UPDATE plg_moderation__flow_groups SET mode = 'enforce'`,
		`UPDATE plg_moderation__flow_accounts SET sim_mode = 'on'`,
		`UPDATE plg_moderation__flow_groups SET sample_rate = 101`,
	} {
		if err := db.Exec(q).Error; err == nil || !strings.Contains(err.Error(), "check") {
			t.Fatalf("%s: %v", q, err)
		}
	}
}
