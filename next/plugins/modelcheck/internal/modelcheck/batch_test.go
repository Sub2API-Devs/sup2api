package modelcheck

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// probeDelay is how long a fake probe takes.
const probeDelay = 200 * time.Millisecond

// load is a fake host with n accounts in group 9 (ids 101..), probes that
// take probeDelay and fail on account 103, and counters.
type load struct {
	mu          sync.Mutex
	inflight    int
	maxInflight int
	perAccount  map[int64]int
	maxAccount  int
	catalogs    int
}

func newLoad(e *env, n int) *load {
	l := &load{perAccount: map[int64]int{}}
	cat := &pluginv1.ListInspectableAccountsResponse{Groups: []*pluginv1.InspectableGroup{{Id: 9, Name: "load"}}}
	for i := range n {
		cat.Accounts = append(cat.Accounts, &pluginv1.InspectableAccount{Id: int64(101 + i), Name: fmt.Sprintf("acct%d", 101+i), Status: "active",
			GroupIds: []int64{9}, Models: []string{"gpt-5", "o3", "gpt-4.1"}, NativeProtocols: native})
	}
	e.fh.ListInspectableAccountsFunc = func(context.Context, *pluginv1.ListInspectableAccountsRequest) (*pluginv1.ListInspectableAccountsResponse, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.catalogs++
		return cat, nil
	}
	e.fh.ProbeAccountModelFunc = func(_ context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		l.enter(in.GetAccountId(), 1)
		time.Sleep(probeDelay)
		l.enter(in.GetAccountId(), -1)
		if in.GetAccountId() == 103 {
			return &pluginv1.ProbeAccountModelResponse{Protocol: "openai.responses", StatusCode: 529, ErrorCode: "overloaded", ErrorMessage: "server_is_overloaded"}, nil
		}
		return &pluginv1.ProbeAccountModelResponse{Ok: true, Protocol: "openai.responses", StatusCode: 200, Text: "1 2 3"}, nil
	}
	return l
}

func (l *load) enter(account int64, d int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inflight += d
	l.perAccount[account] += d
	l.maxInflight = max(l.maxInflight, l.inflight)
	l.maxAccount = max(l.maxAccount, l.perAccount[account])
}

// reset clears the counters and returns the catalog reads so far.
func (l *load) reset() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := l.catalogs
	l.inflight, l.maxInflight, l.maxAccount, l.catalogs = 0, 0, 0, 0
	return n
}

// postRun runs POST /run with body and returns how many were queued.
func (e *env) postRun(body any) int {
	e.t.Helper()
	var run struct {
		Queued int `json:"queued"`
	}
	e.do("POST", "/run", nil, body, http.StatusOK, &run)
	return run.Queued
}

// timed runs the queued batch and returns how many ran and how long it took.
func (e *env) timed() (int, time.Duration) {
	start := time.Now()
	n := e.runQueued()
	return n, time.Since(start)
}

// TestBatchRunsConcurrently: one run verifies every account of the batch at
// once (8 accounts take about one probe), never two at once on an account,
// reads the account directory once, and a failing pair does not stop the
// others.
func TestBatchRunsConcurrently(t *testing.T) {
	e := newEnv(t)
	l := newLoad(e, 8)
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5"}}}
	})
	if q := e.postRun(nil); q != 8 {
		t.Fatalf("queued %d", q)
	}
	l.reset()
	n, took := e.timed()
	if n != 8 || took < probeDelay || took >= 2*probeDelay {
		t.Fatalf("ran %d in %s, want 8 in about %s", n, took, probeDelay)
	}
	if l.maxInflight != 8 || l.maxAccount != 1 {
		t.Fatalf("max in flight %d, per account %d", l.maxInflight, l.maxAccount)
	}
	if c := l.reset(); c != 1 {
		t.Fatalf("catalog read %d times", c)
	}
	r := e.results(nil)
	if r.Stats != (counts{Total: 8, Matched: 7, Error: 1}) {
		t.Fatalf("results = %+v", r.Stats)
	}
	for _, it := range r.Items {
		if it.AccountID == 103 && (it.State != model.StateError || !strings.Contains(it.Message, "server_is_overloaded")) {
			t.Fatalf("103 = %+v", it)
		}
	}

	// Three models of 101 and one of 102: 101's go one after the other,
	// 102 alongside.
	e.putConfig(func(c *rules.Config) {
		c.Accounts = map[string]rules.AccountOverride{"101": {Mode: rules.ModeCustom, Models: []string{"gpt-5", "o3", "gpt-4.1"}}}
	})
	if q := e.postRun(map[string]any{"account_ids": []int64{101, 102}}); q != 4 {
		t.Fatalf("queued %d", q)
	}
	l.reset()
	if n, took := e.timed(); n != 4 || took < 3*probeDelay || took >= 4*probeDelay || l.maxAccount != 1 || l.maxInflight != 2 {
		t.Fatalf("ran %d in %s, max per account %d, in flight %d", n, took, l.maxAccount, l.maxInflight)
	}
}

// TestConfigIgnoresConcurrency: a configuration saved with the 0.2.0
// development field concurrency still loads and saves.
func TestConfigIgnoresConcurrency(t *testing.T) {
	e := newEnv(t)
	c := e.config()
	body := map[string]any{"version": c.Version, "config": map[string]any{"enabled": true, "verifier": "ikale", "rounds": 3, "concurrency": 4,
		"schedule_mode": "off", "groups": []any{}, "accounts": map[string]any{}}}
	var out storedConfig
	e.do("PUT", "/config", nil, body, http.StatusOK, &out)
	if got := e.config(); got.Version != out.Version || got.Config.Rounds != 3 {
		t.Fatalf("config = %+v", got)
	}
}

// TestBatchContinuesNearDeadline: a run stops starting verifications
// runWindow before its deadline and continues; the next run verifies only
// what is left (account 101 with three models, one after the other).
func TestBatchContinuesNearDeadline(t *testing.T) {
	e := newEnv(t)
	newLoad(e, 1)
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5", "o3", "gpt-4.1"}}}
	})
	e.postRun(nil)
	e.tasks.take()
	ctx, cancel := context.WithTimeout(context.Background(), runWindow(verifier.DefaultRounds)+probeDelay*3/2)
	defer cancel()
	resp, err := e.h.App.RunJob(ctx, &pluginv1.RunJobRequest{JobId: JobManual, Args: []byte("{}"), Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetContinueAfterMs() <= 0 || resp.GetCount() != 2 {
		t.Fatalf("first run = %+v %v", resp, err)
	}
	if got := e.running(); got != "101:o3" {
		t.Fatalf("left running %q", got)
	}
	resp, err = e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobManual, Args: []byte("{}"), Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetContinueAfterMs() != 0 || resp.GetCount() != 1 || e.running() != "" {
		t.Fatalf("continued run = %+v %v, running %q", resp, err, e.running())
	}
}

// TestCutVerificationContinues: a verification the run's end cuts keeps its
// rounds in the history but stays running, like the account's models after
// it, for the next run to verify; nothing is put in the error state.
func TestCutVerificationContinues(t *testing.T) {
	e := newEnv(t)
	newLoad(e, 1)
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5", "o3"}}}
	})
	e.postRun(nil)
	e.tasks.take()
	ctx := context.Background()
	s, err := e.p.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.p.nextBatch(ctx, s, func(pairKey) bool { return false })
	if err != nil || b == nil {
		t.Fatalf("batch %v %v", b, err)
	}
	e.ver.cut = true
	ending, cancel := context.WithTimeout(ctx, 20*time.Second) // probes are bounded by the deadline by now
	defer cancel()
	k := b.accounts[0][0]
	if state, err := e.p.verifyPair(ending, b, k); state != stateCut || err != nil {
		t.Fatalf("verifyPair = %q %v", state, err)
	}
	if got := e.running(); got != "101:gpt-5 101:o3" {
		t.Fatalf("running %q", got)
	}
	runs, err := s.runs(ctx, k.AccountID, k.Model)
	if err != nil || len(runs) != 1 || runs[0].State != model.StateError {
		t.Fatalf("history %+v %v", runs, err)
	}
}
