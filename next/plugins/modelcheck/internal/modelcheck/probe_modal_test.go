package modelcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/sdk/pluginsdk"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
)

func waitProbe(t *testing.T, e *env, accountID, probeID int64) probeItem {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var body struct {
			Items []probeItem `json:"items"`
		}
		e.do("GET", "/probes", map[string]string{
			"account_id": fmt.Sprintf("%d", accountID),
			"ids":        fmt.Sprintf("%d", probeID),
		}, nil, http.StatusOK, &body)
		if len(body.Items) != 1 {
			t.Fatalf("GET /probes items = %+v", body.Items)
		}
		it := body.Items[0]
		if it.State != model.StateRunning {
			return it
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe %d stayed running", probeID)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestInteractiveProbeDiagnosisAndRuleSync(t *testing.T) {
	e := newEnv(t)

	// 1. Even with global verification off and zero rules configured, an
	// interactive probe on account 20 (all-models account) probes a custom
	// model, returns the trace, records history, and leaves results untouched.
	e.putConfig(func(c *rules.Config) {
		c.Enabled = false
		c.AutoDisableOnMismatch = true
	})
	var started probeItem
	e.do("POST", "/probe", nil, probeBody{AccountID: 20, Model: "gpt-custom-preview"}, http.StatusOK, &started)
	if started.ID <= 0 || started.Protocol != "openai.responses" {
		t.Fatalf("started = %+v", started)
	}
	done := waitProbe(t, e, 20, started.ID)
	if done.State != model.StateMatched || done.TopModel != "gpt-custom-preview" || done.Trace == nil || len(done.Trace.Samples) != 1 {
		t.Fatalf("done = %+v", done)
	}
	var hist struct {
		Items []historyItem `json:"items"`
	}
	e.do("GET", "/history", map[string]string{"account_id": "20", "model": "gpt-custom-preview"}, nil, http.StatusOK, &hist)
	if len(hist.Items) != 1 {
		t.Fatalf("history items = %d, want 1", len(hist.Items))
	}
	var sum struct {
		Accounts map[string]accountSummary `json:"accounts"`
	}
	e.do("GET", "/summary", map[string]string{"account_ids": "20"}, nil, http.StatusOK, &sum)
	if len(sum.Accounts) != 0 {
		t.Fatalf("unconfigured account should have no summary badge: %+v", sum.Accounts)
	}

	// 2. When a rule covers (account 10, gpt-5) and AutoDisableOnMismatch is
	// enabled, a mismatched interactive probe refreshes the summary badge
	// without auto-disabling the account.
	e.ver.set("gpt-5", "gpt-4o-mini")
	e.putConfig(func(c *rules.Config) {
		c.Enabled = true
		c.AutoDisableOnMismatch = true
		c.Groups = []rules.GroupRule{{GroupID: 1, Scope: rules.ScopeAccounts, AccountIDs: []int64{10}, Models: []string{"gpt-5"}}}
	})
	var p2 probeItem
	e.do("POST", "/probe", nil, probeBody{AccountID: 10, Model: "gpt-5"}, http.StatusOK, &p2)
	d2 := waitProbe(t, e, 10, p2.ID)
	if d2.State != model.StateMismatched || d2.TopModel != "gpt-4o-mini" {
		t.Fatalf("mismatched probe = %+v", d2)
	}
	// The probe row is marked finished before the rule result is saved, so
	// the badge may lag the probe state by a moment: poll for it.
	deadline := time.Now().Add(5 * time.Second)
	for {
		sum.Accounts = nil
		e.do("GET", "/summary", map[string]string{"account_ids": "10"}, nil, http.StatusOK, &sum)
		got := sum.Accounts["10"]
		if got.Mismatched == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rule-covered summary should refresh: %+v", got)
		}
		time.Sleep(15 * time.Millisecond)
	}
	e.mu.Lock()
	autoStates := len(e.states)
	e.mu.Unlock()
	if autoStates != 0 {
		t.Fatalf("interactive probe must never auto-disable: got %d state calls", autoStates)
	}

	// 3. Manual interactive single-account probe works unchanged even on a
	// manually disabled account with AutoRecoverDisabled=false, and changes no
	// automatic state.
	cat := serveStatuses(e)
	cat.set(10, rules.StatusDisabled)
	e.putConfig(func(c *rules.Config) { c.AutoRecoverDisabled = false })
	e.ver.set("gpt-5", "gpt-5")
	var p3 probeItem
	e.do("POST", "/probe", nil, probeBody{AccountID: 10, Model: "gpt-5"}, http.StatusOK, &p3)
	if d3 := waitProbe(t, e, 10, p3.ID); d3.State != model.StateMatched {
		t.Fatalf("disabled account interactive probe = %+v", d3)
	}
	if states := e.takeStates(); len(states) != 0 {
		t.Fatalf("interactive probe on disabled account must not touch auto-state: %v", states)
	}
}

func TestInteractiveProbeValidationAndCancel(t *testing.T) {
	e := newEnv(t)

	// Refusals: missing account, no native protocol, unsupported model, bad model.
	if resp := e.h.Do("POST", "/probe", nil, probeBody{AccountID: 999, Model: "gpt-5"}); resp.GetStatus() != http.StatusNotFound {
		t.Fatalf("unknown account = %d %s", resp.GetStatus(), resp.GetBody())
	}
	if resp := e.h.Do("POST", "/probe", nil, probeBody{AccountID: 40, Model: "gpt-5"}); resp.GetStatus() != http.StatusBadRequest {
		t.Fatalf("no native protocol = %d %s", resp.GetStatus(), resp.GetBody())
	}
	if resp := e.h.Do("POST", "/probe", nil, probeBody{AccountID: 10, Model: "claude-opus"}); resp.GetStatus() != http.StatusBadRequest {
		t.Fatalf("unserved model = %d %s", resp.GetStatus(), resp.GetBody())
	}
	if resp := e.h.Do("POST", "/probe", nil, probeBody{AccountID: 20, Model: "gpt-image-2"}); resp.GetStatus() != http.StatusBadRequest {
		t.Fatalf("non-inspectable model = %d %s", resp.GetStatus(), resp.GetBody())
	}
	if resp := e.h.Do("POST", "/probe", nil, probeBody{AccountID: 20, Model: "bad model"}); resp.GetStatus() != http.StatusBadRequest {
		t.Fatalf("whitespace model = %d %s", resp.GetStatus(), resp.GetBody())
	}

	// Live cancellation aborts an in-flight ProbeAccountModel call and records
	// state=canceled without writing history.
	entered := make(chan struct{})
	canceled := make(chan struct{})
	e.fh.ProbeAccountModelFunc = func(ctx context.Context, _ *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		return nil, ctx.Err()
	}

	var started probeItem
	e.do("POST", "/probe", nil, probeBody{AccountID: 10, Model: "gpt-5"}, http.StatusOK, &started)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("probe never started")
	}

	var cancelOut struct {
		Canceled int64 `json:"canceled"`
	}
	e.do("POST", "/probe/cancel", nil, probeCancelBody{AccountID: 10, IDs: []int64{started.ID}}, http.StatusOK, &cancelOut)
	if cancelOut.Canceled != 1 {
		t.Fatalf("canceled = %d, want 1", cancelOut.Canceled)
	}
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight probe context was not canceled")
	}

	done := waitProbe(t, e, 10, started.ID)
	if done.State != model.StateCanceled {
		t.Fatalf("canceled probe state = %q, want %q", done.State, model.StateCanceled)
	}
	var hist struct {
		Items []historyItem `json:"items"`
	}
	e.do("GET", "/history", map[string]string{"account_id": "10"}, nil, http.StatusOK, &hist)
	if len(hist.Items) != 0 {
		t.Fatalf("canceled probe must not write history: %+v", hist.Items)
	}

	// Also verify cross-node broadcast cancel handler and account.deleted cleanup.
	raw, _ := json.Marshal(probeCancelMessage{IDs: []int64{started.ID}})
	if err := e.p.onProbeCancel(context.Background(), pluginsdk.Broadcast{Topic: TopicProbeCancel, Payload: raw}); err != nil {
		t.Fatalf("onProbeCancel: %v", err)
	}
	if _, err := e.p.OnEvents(context.Background(), &pluginv1.OnEventsRequest{
		Events: []*pluginv1.Event{{Id: 1, Type: EventAccountDeleted, PayloadJson: `{"account_id":10}`}},
	}); err != nil {
		t.Fatalf("OnEvents: %v", err)
	}
	var afterDelete struct {
		Items []probeItem `json:"items"`
	}
	e.do("GET", "/probes", map[string]string{"account_id": "10", "ids": fmt.Sprintf("%d", started.ID)}, nil, http.StatusOK, &afterDelete)
	if len(afterDelete.Items) != 0 {
		t.Fatalf("deleted account probes must be removed: %+v", afterDelete.Items)
	}
}
