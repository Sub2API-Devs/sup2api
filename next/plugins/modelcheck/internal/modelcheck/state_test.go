package modelcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/sdk/pgdb"
	"github.com/Sub2API-Devs/sup2api/sdk/pluginsdk/pluginsdktest"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// TestPartialVerdictJudgesAndMarksPartial: an uncalibrated ranking (1 or 2
// valid samples left after retries) judges matched or mismatched directly by
// its top-ranked model, keeps ProbabilityUncalibrated and zero probabilities
// so the UI marks it as a partial match, disables on mismatch with a
// partial-sample reason, and lifts the disable once matched.
func TestPartialVerdictJudgesAndMarksPartial(t *testing.T) {
	e := newEnv(t)
	e.putConfig(func(c *rules.Config) {
		c.AutoDisableOnMismatch = true
		c.Accounts = map[string]rules.AccountOverride{"10": {Mode: rules.ModeCustom, Models: []string{"gpt-5"}}}
	})
	e.ver.mu.Lock()
	e.ver.insufficient["gpt-5"] = true
	e.ver.top["gpt-5"] = "gpt-5.6-luna"
	e.ver.mu.Unlock()
	if q := e.postRun(map[string]any{"account_ids": []int64{10}}); q != 1 {
		t.Fatalf("queued %d", q)
	}
	e.tasks.take()
	resp, err := e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobManual, Args: []byte("{}"), Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetCount() != 1 || resp.GetMessage() != "verified 1: 0 matched, 1 mismatched, 0 low confidence, 0 insufficient, 0 error" {
		t.Fatalf("run = %+v %v", resp, err)
	}
	r := e.results(map[string]string{"state": model.StateMismatched})
	if r.Stats != (counts{Total: 1, Mismatched: 1}) || len(r.Items) != 1 {
		t.Fatalf("results = %+v", r)
	}
	it := r.Items[0]
	if it.TopModel != "gpt-5.6-luna" || it.TopProbability != 0 || it.ValidSamples != 2 || it.ProbabilityStatus != verifier.ProbabilityUncalibrated ||
		len(it.TopCandidates) != 2 || it.TopCandidates[0].Probability != 0 {
		t.Fatalf("item = %+v", it)
	}
	states := e.takeStates()
	if len(states) != 1 || states[0].GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE ||
		states[0].GetReason() != "fingerprint mismatch on gpt-5 (detected as gpt-5.6-luna on 2/3 partial samples)" {
		t.Fatalf("states = %v", states)
	}
	var mism struct {
		Count int `json:"count"`
	}
	e.do("GET", "/mismatched", nil, nil, http.StatusOK, &mism)
	var sum struct {
		Accounts map[string]accountSummary `json:"accounts"`
	}
	e.do("GET", "/summary", map[string]string{"account_ids": "10"}, nil, http.StatusOK, &sum)
	s := sum.Accounts["10"]
	if mism.Count != 1 || s.Insufficient != 0 || s.Mismatched != 1 || len(s.Models) != 1 || s.Models[0].ValidSamples != 2 ||
		s.Models[0].ProbabilityStatus != verifier.ProbabilityUncalibrated {
		t.Fatalf("mismatched %d, summary %+v", mism.Count, sum.Accounts)
	}

	// Recheck with a partial match lifts the plugin's automatic disable.
	e.ver.set("gpt-5", "gpt-5")
	e.postRun(map[string]any{"account_ids": []int64{10}})
	if n := e.runQueued(); n != 1 {
		t.Fatalf("recheck ran %d", n)
	}
	if states = e.takeStates(); len(states) != 1 || states[0].GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR {
		t.Fatalf("clear states = %v", states)
	}
}

// statusCatalog serves the catalog fixture with per-account status and
// auto_disabled_source overrides (and extra accounts when added).
type statusCatalog struct {
	mu     sync.Mutex
	status map[int64]string
	source map[int64]string
	extra  []*pluginv1.InspectableAccount
}

func serveStatuses(e *env) *statusCatalog {
	c := &statusCatalog{status: map[int64]string{}, source: map[int64]string{}}
	e.fh.ListInspectableAccountsFunc = func(context.Context, *pluginv1.ListInspectableAccountsRequest) (*pluginv1.ListInspectableAccountsResponse, error) {
		cat := catalogFixture()
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, ex := range c.extra {
			cat.Accounts = append(cat.Accounts, proto.Clone(ex).(*pluginv1.InspectableAccount))
		}
		for _, a := range cat.Accounts {
			if s, ok := c.status[a.GetId()]; ok {
				a.Status = s
			}
			a.AutoDisabledSource = c.source[a.GetId()]
		}
		return cat, nil
	}
	return c
}

func (c *statusCatalog) set(id int64, status string) {
	c.setWithSource(id, status, "")
}

func (c *statusCatalog) setWithSource(id int64, status, source string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status[id] = status
	c.source[id] = source
}

func (c *statusCatalog) addAccount(a *pluginv1.InspectableAccount) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.extra = append(c.extra, a)
}

// TestDisabledAccountsSkipped: by default a disabled account is never
// queued, and one disabled after its pairs were queued is not probed.
func TestDisabledAccountsSkipped(t *testing.T) {
	e := newEnv(t)
	cat := serveStatuses(e)
	cat.set(20, "disabled")
	e.putConfig(func(c *rules.Config) {
		c.AutoDisableOnMismatch = true
		c.Groups = []rules.GroupRule{{GroupID: 1, Scope: rules.ScopeAll, Models: []string{"gpt-5", "gpt-6.1-sol"}}}
	})
	if q := e.postRun(nil); q != 2 {
		t.Fatalf("queued %d, want 10's two models", q)
	}
	resp, err := e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobPeriodic, Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetCount() != 2 {
		t.Fatalf("periodic = %+v %v", resp, err)
	}
	if got := e.running(); got != "10:gpt-5 10:gpt-6.1-sol" {
		t.Fatalf("running %q", got)
	}

	// 10 is disabled after its models were queued: neither is probed.
	cat.set(10, "disabled")
	e.tasks.take()
	resp, err = e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobManual, Args: []byte("{}"), Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetCount() != 0 || !strings.HasSuffix(resp.GetMessage(), "; skipped 2 of accounts whose status is not verified") {
		t.Fatalf("run = %+v %v", resp, err)
	}
	e.mu.Lock()
	probes := len(e.probes)
	e.mu.Unlock()
	if probes != 0 {
		t.Fatalf("%d probes", probes)
	}
	r := e.results(map[string]string{"account_id": "10"})
	if r.Stats != (counts{Total: 2, Error: 2}) {
		t.Fatalf("results = %+v", r.Stats)
	}
	for _, it := range r.Items {
		if it.Message != "skipped: the account is disabled" {
			t.Fatalf("skipped = %+v", it)
		}
	}
	if states := e.takeStates(); len(states) != 0 {
		t.Fatalf("states = %v", states)
	}
}

// TestMigrationReclassifiesVotes: 0002 turns the 0.2.0 verdicts that had
// no calibrated round (stored as mismatched with a vote share) into
// insufficient ones without a probability, and keeps the others.
func TestMigrationReclassifiesVotes(t *testing.T) {
	dsn, schema := pluginsdktest.NewSchema(t, "plg_modelcheck_m")
	only0001 := t.TempDir()
	sql, err := os.ReadFile(filepath.Join("..", "..", "migrations", "0001_init.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(only0001, "0001_init.sql"), sql, 0o644); err != nil {
		t.Fatal(err)
	}
	pluginsdktest.ApplyMigrations(t, dsn, schema, only0001)
	db, err := pgdb.Open(dsn, pgdb.Options{SearchPath: schema, MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pgdb.Close(db) })
	old := []model.Result{
		{AccountID: 1, Model: "gpt-6.3-astra", Verifier: "ikale", State: model.StateMismatched, TopModel: "gpt-5.6-luna", TopProbability: 0.0238,
			ProbabilityStatus: verifier.ProbabilityUncalibrated, TopCandidates: json.RawMessage(`[{"model":"gpt-5.6-luna","probability":0.0238,"score":1}]`)},
		{AccountID: 2, Model: "gpt-6.3-astra", Verifier: "ikale", State: model.StateMismatched, TopModel: "gpt-5.6-luna", TopProbability: 0.99,
			ProbabilityStatus: verifier.ProbabilityCalibrated, TopCandidates: json.RawMessage(`[]`)},
	}
	cols := []string{"account_id", "model", "verifier", "state", "top_model", "top_probability", "probability_status", "top_candidates"}
	if err := db.Select(cols).Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	pluginsdktest.ApplyMigrations(t, dsn, schema, filepath.Join("..", "..", "migrations"))
	got, err := store{db: db}.results(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	vote, calibrated := got[pairKey{1, "gpt-6.3-astra"}], got[pairKey{2, "gpt-6.3-astra"}]
	if vote.State != model.StateInsufficient || vote.TopProbability != 0 || string(vote.TopCandidates) != "[]" || vote.TopModel != "gpt-5.6-luna" ||
		calibrated.State != model.StateMismatched || calibrated.TopProbability != 0.99 {
		t.Fatalf("after 0002: %+v / %+v", vote, calibrated)
	}
}

// TestAutoRecoverSwitchAndNonCallerDisables covers:
//   - enabled accounts are always checked;
//   - accounts auto-disabled by this plugin are rechecked when
//     AutoRecoverDisabled is on, and neither rechecked nor recovered when off;
//   - manually disabled accounts, accounts auto-disabled for other reasons
//     (quota exhausted, revoked token), and accounts first disabled by this
//     plugin and later disabled manually or for another reason are never
//     checked or recovered.
func TestAutoRecoverSwitchAndNonCallerDisables(t *testing.T) {
	e := newEnv(t)
	cat := serveStatuses(e)
	for _, id := range []int64{11, 12, 13, 14, 15} {
		cat.addAccount(&pluginv1.InspectableAccount{
			Id: id, Name: fmt.Sprintf("acct-%d", id), PluginKey: "codex", Type: "codex_oauth",
			Status: rules.StatusActive, GroupIds: []int64{1}, Models: []string{"gpt-5"}, NativeProtocols: native,
		})
	}
	// Keep existing account 20 exempt so group 1 only targets 10..15.
	e.putConfig(func(c *rules.Config) {
		c.AutoDisableOnMismatch = true
		c.Groups = []rules.GroupRule{{GroupID: 1, Scope: rules.ScopeAll, Models: []string{"gpt-5"}}}
		c.Accounts = map[string]rules.AccountOverride{"20": {Mode: rules.ModeExempt}}
	})

	// Accounts 11, 14, 15 are first auto-disabled by this plugin on a mismatch.
	e.ver.set("gpt-5", "gpt-4o-mini")
	if q := e.postRun(map[string]any{"account_ids": []int64{11, 14, 15}}); q != 3 || e.runQueued() != 3 {
		t.Fatalf("initial mismatch run failed")
	}
	if states := e.takeStates(); len(states) != 3 {
		t.Fatalf("initial disables = %v", states)
	}
	e.mu.Lock()
	e.probes = nil
	e.mu.Unlock()

	// Set up the 6 states:
	// 10: active
	// 11: auto-disabled by this plugin (source = "modelcheck")
	// 12: manually disabled by administrator
	// 13: auto-disabled for another reason (source = "" / failure policy)
	// 14: first auto-disabled by this plugin, later manually disabled (source = "")
	// 15: first auto-disabled by this plugin, later auto-disabled by usage_limit (source = "usage_limit")
	cat.setWithSource(10, rules.StatusActive, "")
	cat.setWithSource(11, rules.StatusAutoDisabled, rules.PluginKey)
	cat.setWithSource(12, rules.StatusDisabled, "")
	cat.setWithSource(13, rules.StatusAutoDisabled, "")
	cat.setWithSource(14, rules.StatusDisabled, "")
	cat.setWithSource(15, rules.StatusAutoDisabled, "usage_limit")

	// Upstream now matches: with AutoRecoverDisabled=true (default), periodic
	// verification checks ONLY 10 (active) and 11 (ours), lifting 11's disable;
	// 12, 13, 14, 15 are neither probed nor cleared.
	e.ver.set("gpt-5", "gpt-5")
	resp, err := e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobPeriodic, Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetCount() != 2 {
		t.Fatalf("periodic (recover=on) = %+v %v, want 2 (10 and 11)", resp, err)
	}
	if got := e.running(); got != "10:gpt-5 11:gpt-5" {
		t.Fatalf("running (recover=on) = %q", got)
	}
	if n := e.runQueued(); n != 2 {
		t.Fatalf("ran %d, want 2", n)
	}
	e.mu.Lock()
	probedOn := make([]int64, len(e.probes))
	for i, pr := range e.probes {
		probedOn[i] = pr.GetAccountId()
	}
	e.probes = nil
	e.mu.Unlock()
	slices.Sort(probedOn)
	if !slices.Equal(probedOn, []int64{10, 11}) {
		t.Fatalf("probed (recover=on) = %v, want [10 11]", probedOn)
	}
	states := e.takeStates()
	for _, st := range states {
		if st.GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR || (st.GetAccountId() != 10 && st.GetAccountId() != 11) {
			t.Fatalf("unexpected auto-state call = %+v (all=%v)", st, states)
		}
	}
	for _, nonRecoverID := range []int64{12, 13, 14, 15} {
		r := e.h.Do("POST", "/run", nil, map[string]any{"account_ids": []int64{nonRecoverID}})
		if int(r.GetStatus()) != http.StatusBadRequest || !strings.Contains(string(r.GetBody()), "status_not_verified") {
			t.Fatalf("account %d targeted POST /run = %d %s", nonRecoverID, r.GetStatus(), r.GetBody())
		}
	}

	// Turn AutoRecoverDisabled off: even account 11 (disabled by this plugin)
	// is neither rechecked nor recovered; enabled account 10 still is.
	e.putConfig(func(c *rules.Config) { c.AutoRecoverDisabled = false })
	resp, err = e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobPeriodic, Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetCount() != 1 {
		t.Fatalf("periodic (recover=off) = %+v %v, want 1 (only 10)", resp, err)
	}
	if got := e.running(); got != "10:gpt-5" {
		t.Fatalf("running (recover=off) = %q", got)
	}
	if n := e.runQueued(); n != 1 {
		t.Fatalf("ran %d, want 1", n)
	}
	e.mu.Lock()
	probedOff := make([]int64, len(e.probes))
	for i, pr := range e.probes {
		probedOff[i] = pr.GetAccountId()
	}
	e.probes = nil
	e.mu.Unlock()
	if !slices.Equal(probedOff, []int64{10}) {
		t.Fatalf("probed (recover=off) = %v, want [10]", probedOff)
	}
	if states = e.takeStates(); len(states) != 0 {
		t.Fatalf("AutoRecoverDisabled=false must emit no CLEAR: got %v", states)
	}
	r11 := e.h.Do("POST", "/run", nil, map[string]any{"account_ids": []int64{11}})
	if int(r11.GetStatus()) != http.StatusBadRequest || !strings.Contains(string(r11.GetBody()), "status_not_verified") {
		t.Fatalf("account 11 targeted POST /run while recover=off = %d %s", r11.GetStatus(), r11.GetBody())
	}
}

// TestAutoRecoverOutcomesAndIndependence covers an account auto-disabled by
// this plugin with multiple verified models (10: gpt-5 + gpt-6.1-sol):
//   - independent of AutoDisableOnMismatch: turning AutoDisableOnMismatch off
//     still allows recovery while AutoRecoverDisabled is on;
//   - partial mismatch, inconclusive verdict (low_confidence) or failed probe
//     keeps the account disabled (no ACTION_CLEAR);
//   - once every model matches, ACTION_CLEAR lifts the disable.
func TestAutoRecoverOutcomesAndIndependence(t *testing.T) {
	e := newEnv(t)
	cat := serveStatuses(e)
	e.putConfig(func(c *rules.Config) {
		c.AutoDisableOnMismatch = true
		c.AutoRecoverDisabled = true
		c.Accounts = map[string]rules.AccountOverride{
			"10": {Mode: rules.ModeCustom, Models: []string{"gpt-5", "gpt-6.1-sol"}},
		}
	})

	// Initial mismatch on gpt-6.1-sol disables account 10.
	e.ver.set("gpt-5", "gpt-5")
	e.ver.set("gpt-6.1-sol", "gpt-5.6-luna")
	if q := e.postRun(map[string]any{"account_ids": []int64{10}}); q != 2 || e.runQueued() != 2 {
		t.Fatalf("initial run failed")
	}
	if states := e.takeStates(); len(states) == 0 || states[len(states)-1].GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		t.Fatalf("expected initial disable, got %v", states)
	}
	cat.setWithSource(10, rules.StatusAutoDisabled, rules.PluginKey)

	// Turn AutoDisableOnMismatch OFF while keeping AutoRecoverDisabled ON.
	e.putConfig(func(c *rules.Config) { c.AutoDisableOnMismatch = false })

	runPeriodicOnce := func() []*pluginv1.SetInspectedAccountAutoStateRequest {
		t.Helper()
		resp, err := e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobPeriodic, Scope: "cluster", Attempt: 1})
		if err != nil || resp.GetCount() != 2 {
			t.Fatalf("periodic = %+v %v", resp, err)
		}
		if n := e.runQueued(); n != 2 {
			t.Fatalf("ran %d, want 2", n)
		}
		return e.takeStates()
	}

	// 1. One model still mismatched -> stays disabled (no CLEAR).
	if states := runPeriodicOnce(); len(states) != 0 {
		t.Fatalf("partial mismatch must keep disable: got %v", states)
	}

	// 2. Inconclusive (low_confidence) on gpt-6.1-sol -> stays disabled.
	e.ver.set("gpt-6.1-sol", "gpt-6.1-sol")
	e.ver.mu.Lock()
	e.ver.low["gpt-6.1-sol"] = true
	e.ver.mu.Unlock()
	if states := runPeriodicOnce(); len(states) != 0 {
		t.Fatalf("low_confidence must keep disable: got %v", states)
	}
	e.ver.mu.Lock()
	delete(e.ver.low, "gpt-6.1-sol")
	e.ver.mu.Unlock()

	// 3. Upstream request failure on gpt-6.1-sol -> stays disabled.
	origProbe := e.fh.ProbeAccountModelFunc
	e.fh.ProbeAccountModelFunc = func(ctx context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		if in.GetModel() == "gpt-6.1-sol" {
			return &pluginv1.ProbeAccountModelResponse{Ok: false, Protocol: "openai.responses", StatusCode: 500, ErrorCode: "server_error", ErrorMessage: "upstream 500"}, nil
		}
		return origProbe(ctx, in)
	}
	if states := runPeriodicOnce(); len(states) != 0 {
		t.Fatalf("probe error must keep disable: got %v", states)
	}
	e.fh.ProbeAccountModelFunc = origProbe

	// 4. Every model matches (even with AutoDisableOnMismatch=false) -> lifts disable!
	// Both models run concurrently and may both observe matched==2 in reconcile.
	states := runPeriodicOnce()
	if len(states) < 1 || len(states) > 2 {
		t.Fatalf("expected CLEAR once all models match, got %v", states)
	}
	for _, st := range states {
		if st.GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR || st.GetAccountId() != 10 {
			t.Fatalf("unexpected state call %+v in %v", st, states)
		}
	}
}

// TestLegacyConfigMigrationAndMixedNodes covers reading the three pre-0.3.10
// database configuration shapes, dropping account_statuses on save, and mixed
// rolling-upgrade compatibility between 0.3.9 and 0.3.10 nodes.
func TestLegacyConfigMigrationAndMixedNodes(t *testing.T) {
	e := newEnv(t)
	cat := serveStatuses(e)
	cat.setWithSource(10, rules.StatusAutoDisabled, rules.PluginKey)
	cat.setWithSource(20, rules.StatusDisabled, "")

	s, err := e.p.store(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	writeRaw := func(ver int64, raw string) {
		t.Helper()
		row := model.Config{ID: model.ConfigID, Version: ver, UpdatedAt: time.Now().UTC(), Config: json.RawMessage(raw)}
		if err := s.db.Save(&row).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 1. Pre-0.3.4 config without account_statuses -> AutoRecoverDisabled=true.
	writeRaw(1, `{"enabled":true,"verifier":"ikale","rounds":3,"schedule_mode":"off","groups":[{"group_id":1,"scope":"all","models":["gpt-5"]}],"accounts":{}}`)
	if c := e.config(); !c.Config.AutoRecoverDisabled {
		t.Fatalf("missing account_statuses should read AutoRecoverDisabled=true: %+v", c.Config)
	}
	if got := e.postRun(nil); got != 1 || e.running() != "10:gpt-5" {
		t.Fatalf("queued %d, running %q", got, e.running())
	}
	e.runQueued()

	// 2. Legacy config with auto_disabled=true (and active=false, disabled=true)
	// -> AutoRecoverDisabled=true; active/disabled flags are ignored.
	cat.setWithSource(10, rules.StatusActive, "")
	writeRaw(2, `{"enabled":true,"verifier":"ikale","schedule_mode":"off","account_statuses":{"active":false,"disabled":true,"auto_disabled":true},"groups":[{"group_id":1,"scope":"all","models":["gpt-5"]}],"accounts":{}}`)
	if c := e.config(); !c.Config.AutoRecoverDisabled {
		t.Fatalf("legacy auto_disabled=true should read AutoRecoverDisabled=true: %+v", c.Config)
	}
	// Active account 10 is still checked (legacy active=false ignored) and
	// manually disabled account 20 is still skipped (legacy disabled=true ignored).
	if got := e.postRun(nil); got != 1 || e.running() != "10:gpt-5" {
		t.Fatalf("queued %d, running %q", got, e.running())
	}
	e.runQueued()

	// 3. Legacy config with auto_disabled=false -> AutoRecoverDisabled=false
	// (user's choice preserved).
	cat.setWithSource(10, rules.StatusAutoDisabled, rules.PluginKey)
	writeRaw(3, `{"enabled":true,"verifier":"ikale","schedule_mode":"off","account_statuses":{"active":true,"disabled":false,"auto_disabled":false},"groups":[{"group_id":1,"scope":"all","models":["gpt-5"]}],"accounts":{}}`)
	if c := e.config(); c.Config.AutoRecoverDisabled {
		t.Fatalf("legacy auto_disabled=false must read AutoRecoverDisabled=false: %+v", c.Config)
	}
	if got := e.postRun(nil); got != 0 {
		t.Fatalf("expected 0 queued while AutoRecoverDisabled=false, got %d", got)
	}

	// Saving writes auto_recover_disabled and drops account_statuses.
	e.putConfig(func(*rules.Config) {})
	var row model.Config
	var stored rules.Config
	if err := s.db.Take(&row, model.ConfigID).Error; err != nil || json.Unmarshal(row.Config, &stored) != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(row.Config), "account_statuses") || !strings.Contains(string(row.Config), "auto_recover_disabled") || stored.AutoRecoverDisabled {
		t.Fatalf("saved JSON = %s (stored=%+v)", row.Config, stored)
	}

	// 4. Rolling-upgrade mix check:
	// (a) An older 0.3.9 node reading the new JSON written by 0.3.10 does not fail.
	type legacy039Config struct {
		Enabled         bool `json:"enabled"`
		AccountStatuses *struct {
			Active       bool `json:"active"`
			Disabled     bool `json:"disabled"`
			AutoDisabled bool `json:"auto_disabled"`
		} `json:"account_statuses"`
	}
	var oldNode legacy039Config
	if err := json.Unmarshal(row.Config, &oldNode); err != nil || !oldNode.Enabled {
		t.Fatalf("0.3.9 node unmarshal of 0.3.10 config failed: %+v %v", oldNode, err)
	}
	// (b) An older 0.3.9 console posting PUT /config with account_statuses
	// (no auto_recover_disabled) to a 0.3.10 node succeeds and preserves auto_disabled=false.
	var saved storedConfig
	e.do("PUT", "/config", nil, map[string]any{
		"version": row.Version,
		"config": map[string]any{
			"enabled":          true,
			"verifier":         "ikale",
			"schedule_mode":    "off",
			"every":            "24h",
			"account_statuses": map[string]bool{"active": true, "disabled": false, "auto_disabled": false},
			"groups":           []any{},
			"accounts":         map[string]any{},
		},
	}, http.StatusOK, &saved)
	if saved.Config.AutoRecoverDisabled {
		t.Fatalf("legacy PUT /config payload lost auto_disabled=false: %+v", saved.Config)
	}
}
