package modelcheck

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// TestInsufficientJudgesNothing: a verdict without a calibrated probability
// is stored as insufficient with its valid samples and no probability,
// counted apart, and neither disables nor clears the account.
func TestInsufficientJudgesNothing(t *testing.T) {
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
	if err != nil || resp.GetCount() != 1 || resp.GetMessage() != "verified 1: 0 matched, 0 mismatched, 0 low confidence, 1 insufficient, 0 error" {
		t.Fatalf("run = %+v %v", resp, err)
	}
	r := e.results(map[string]string{"state": model.StateInsufficient})
	if r.Stats != (counts{Total: 1, Insufficient: 1}) || len(r.Items) != 1 {
		t.Fatalf("results = %+v", r)
	}
	it := r.Items[0]
	if it.TopModel != "gpt-5.6-luna" || it.TopProbability != 0 || it.ValidSamples != 2 || it.ProbabilityStatus != verifier.ProbabilityUncalibrated ||
		len(it.TopCandidates) != 2 || it.TopCandidates[0].Probability != 0 {
		t.Fatalf("item = %+v", it)
	}
	if states := e.takeStates(); len(states) != 0 {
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
	if mism.Count != 0 || s.Insufficient != 1 || s.Mismatched != 0 || len(s.Models) != 1 || s.Models[0].ValidSamples != 2 ||
		s.Models[0].ProbabilityStatus != verifier.ProbabilityUncalibrated {
		t.Fatalf("mismatched %d, summary %+v", mism.Count, sum.Accounts)
	}
}

// statusCatalog serves the catalog fixture with the account statuses set.
type statusCatalog struct {
	mu     sync.Mutex
	status map[int64]string
}

func serveStatuses(e *env) *statusCatalog {
	c := &statusCatalog{status: map[int64]string{}}
	e.fh.ListInspectableAccountsFunc = func(context.Context, *pluginv1.ListInspectableAccountsRequest) (*pluginv1.ListInspectableAccountsResponse, error) {
		cat := catalogFixture()
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, a := range cat.Accounts {
			if s, ok := c.status[a.GetId()]; ok {
				a.Status = s
			}
		}
		return cat, nil
	}
	return c
}

func (c *statusCatalog) set(id int64, status string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status[id] = status
}

// TestDisabledAccountsSkipped: a disabled account is never queued, and one
// disabled while its batch runs is not probed for its next model.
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

	// 10 is disabled while its first model is checked, a minute and more
	// before the second starts.
	var clock atomic.Int64
	start := time.Unix(1_800_000_000, 0)
	e.p.now = func() time.Time { return start.Add(time.Duration(clock.Load())) }
	probe := e.fh.ProbeAccountModelFunc
	e.fh.ProbeAccountModelFunc = func(ctx context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		cat.set(in.GetAccountId(), "disabled")
		clock.Add(int64(2 * time.Minute))
		return probe(ctx, in)
	}
	e.tasks.take()
	resp, err = e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobManual, Args: []byte("{}"), Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetCount() != 1 || !strings.HasSuffix(resp.GetMessage(), "; skipped 1 of disabled accounts") {
		t.Fatalf("run = %+v %v", resp, err)
	}
	e.mu.Lock()
	probes := len(e.probes)
	e.mu.Unlock()
	if probes != 1 {
		t.Fatalf("%d probes", probes)
	}
	r := e.results(map[string]string{"account_id": "10"})
	if r.Stats != (counts{Total: 2, Matched: 1, Error: 1}) {
		t.Fatalf("results = %+v", r.Stats)
	}
	for _, it := range r.Items {
		if it.Model == "gpt-6.1-sol" && it.Message != "skipped: the account is disabled" {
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
