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

// TestBatchRunsConcurrently: one run verifies the whole batch on
// `concurrency` workers (8 pairs at 4 take about 2 probes), never two at
// once on an account, reads the account directory once, and a failing
// pair does not stop the others.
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
	if n != 8 || took < 2*probeDelay || took >= 3*probeDelay {
		t.Fatalf("ran %d in %s, want 8 in about %s", n, took, 2*probeDelay)
	}
	if l.maxInflight != rules.DefaultConcurrency || l.maxAccount != 1 {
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

	// Three models of one account: one after the other.
	e.putConfig(func(c *rules.Config) {
		c.Accounts = map[string]rules.AccountOverride{"101": {Mode: rules.ModeCustom, Models: []string{"gpt-5", "o3", "gpt-4.1"}}}
	})
	if q := e.postRun(map[string]any{"account_ids": []int64{101}}); q != 3 {
		t.Fatalf("queued %d", q)
	}
	l.reset()
	if n, took := e.timed(); n != 3 || took < 3*probeDelay || l.maxAccount != 1 {
		t.Fatalf("ran %d in %s, max per account %d", n, took, l.maxAccount)
	}
}

// TestBatchConcurrencyOne: concurrency 1 runs one pair at a time.
func TestBatchConcurrencyOne(t *testing.T) {
	e := newEnv(t)
	l := newLoad(e, 3)
	e.putConfig(func(c *rules.Config) {
		c.Concurrency = 1
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5"}}}
	})
	e.postRun(nil)
	if n, took := e.timed(); n != 3 || took < 3*probeDelay || l.maxInflight != 1 {
		t.Fatalf("ran %d in %s, max in flight %d", n, took, l.maxInflight)
	}
}

// TestBatchContinuesNearDeadline: a run stops starting verifications
// softStop before its deadline and continues; the next run verifies only
// what is left.
func TestBatchContinuesNearDeadline(t *testing.T) {
	e := newEnv(t)
	newLoad(e, 4)
	e.putConfig(func(c *rules.Config) {
		c.Concurrency = 1
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5"}}}
	})
	e.postRun(nil)
	e.tasks.take()
	ctx, cancel := context.WithTimeout(context.Background(), softStop+probeDelay*3/2)
	defer cancel()
	resp, err := e.h.App.RunJob(ctx, &pluginv1.RunJobRequest{JobId: JobManual, Args: []byte("{}"), Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetContinueAfterMs() <= 0 || resp.GetCount() != 2 {
		t.Fatalf("first run = %+v %v", resp, err)
	}
	if got := e.running(); got != "103:gpt-5 104:gpt-5" {
		t.Fatalf("left running %q", got)
	}
	resp, err = e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobManual, Args: []byte("{}"), Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetContinueAfterMs() != 0 || resp.GetCount() != 2 || e.running() != "" {
		t.Fatalf("continued run = %+v %v, running %q", resp, err, e.running())
	}
}
