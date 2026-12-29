package subhubclient

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// clock is the time of a store under test.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestGate(h *fakeHost) (*ModelGate, *clock) {
	g, c := NewModelGate(h.fn(), ""), &clock{testNow}
	g.now = c.now
	return g, c
}

func TestModelGateBlocksOneModel(t *testing.T) {
	h := newFakeHost()
	g, c := newTestGate(h)
	other, _ := newTestGate(h) // another node
	other.now = c.now
	until := testNow.Add(time.Minute)

	if blocked, _, _ := other.Check(t.Context(), 7, "m", 0); blocked {
		t.Fatal("blocked before the cooldown")
	}
	g.RecordCooldown(t.Context(), 7, " m ", until, "used up")
	if ttl := h.kv.ttls[KVModelCooldownNamespace+"\x007/m"]; ttl < time.Minute || ttl > 62*time.Second {
		t.Errorf("ttl %v", ttl)
	}
	reads := h.kv.count("Get")
	if blocked, at, reason := g.Check(t.Context(), 7, "m", 0); !blocked || at != until.Unix() || reason != "used up" {
		t.Fatalf("Check = %v, %d, %q", blocked, at, reason)
	}
	if h.kv.count("Get") != reads {
		t.Error("the node that recorded the cooldown read the KV")
	}
	for _, k := range []struct {
		id    int64
		model string
	}{{7, "n"}, {8, "m"}, {0, "m"}, {7, ""}} {
		if blocked, _, _ := g.Check(t.Context(), k.id, k.model, 0); blocked {
			t.Errorf("%v is blocked", k)
		}
	}

	// The other node still trusts its empty read, for two seconds.
	c.t = testNow.Add(gateNegativeTTL)
	if blocked, _, _ := other.Check(t.Context(), 7, "m", 0); !blocked {
		t.Error("the other node does not see the cooldown")
	}
	if blocked, _, _ := g.Check(t.Context(), 7, "m", until.Unix()); blocked {
		t.Error("blocked at its end")
	}
	c.t = until
	if blocked, _, _ := g.Check(t.Context(), 7, "m", 0); blocked {
		t.Error("blocked after its end")
	}
}

func TestModelGateHotPathReadsNothing(t *testing.T) {
	h := newFakeHost()
	g, _ := newTestGate(h)
	for range 100 {
		g.Check(t.Context(), 7, "m", 0)
	}
	if n := h.kv.count("Get"); n != 1 {
		t.Fatalf("%d reads", n)
	}
	if len(h.requests) != 0 {
		t.Fatal("the gate called the hub")
	}
}

func TestModelGateEvaluateCandidates(t *testing.T) {
	h := newFakeHost()
	writer, _ := newTestGate(h)
	writer.RecordCooldown(t.Context(), 1, "a", testNow.Add(time.Minute), "x")
	g, _ := newTestGate(h)
	in := &pluginv1.CheckModelAvailabilityRequest{NowUnix: testNow.Unix()}
	for _, c := range []struct {
		id    int64
		model string
	}{{1, "a"}, {1, "b"}, {2, "a"}, {1, "a"}, {0, "a"}} {
		in.Candidates = append(in.Candidates, &pluginv1.ModelAvailabilityCandidate{AccountId: c.id, Model: c.model})
	}
	for range 2 {
		out := g.EvaluateCandidates(t.Context(), in, testNow)
		if len(out.GetResults()) != len(in.GetCandidates()) {
			t.Fatalf("%d results", len(out.GetResults()))
		}
		for i, r := range out.GetResults() {
			c := in.GetCandidates()[i]
			want := pluginv1.ModelAvailability_AVAILABLE
			if c.GetAccountId() == 1 && c.GetModel() == "a" {
				want = pluginv1.ModelAvailability_UNAVAILABLE
			}
			if r.GetAccountId() != c.GetAccountId() || r.GetModel() != c.GetModel() || r.GetState() != want ||
				(r.GetRetryAtUnix() == testNow.Unix()+60) != (want == pluginv1.ModelAvailability_UNAVAILABLE) {
				t.Errorf("result %d: %v", i, r)
			}
		}
	}
	if n := h.kv.count("Get"); n != 1 || h.kv.keys != 3 {
		t.Errorf("%d reads of %d keys, want one of 3", n, h.kv.keys)
	}

	// More models than one batch read takes.
	in.Candidates = nil
	for i := range 1200 {
		in.Candidates = append(in.Candidates, &pluginv1.ModelAvailabilityCandidate{AccountId: 3, Model: fmt.Sprint(i)})
	}
	if out := g.EvaluateCandidates(t.Context(), in, testNow); len(out.GetResults()) != 1200 || h.kv.count("Get") != 1+3 || h.logs.Len() > 0 {
		t.Errorf("%d results, %d reads, logs %s", len(out.GetResults()), h.kv.count("Get"), h.logs.String())
	}
}

func TestModelGateClear(t *testing.T) {
	h := newFakeHost()
	g, _ := newTestGate(h)
	long := strings.Repeat("m", 600)
	for _, id := range []int64{1, 12} {
		for _, m := range []string{"a", "b", long} {
			g.RecordCooldown(t.Context(), id, m, testNow.Add(time.Hour), "")
		}
	}
	blocked := func(id int64, m string) bool {
		fresh, _ := newTestGate(h)
		here, _, _ := g.Check(t.Context(), id, m, 0)
		elsewhere, _, _ := fresh.Check(t.Context(), id, m, 0)
		if here != elsewhere {
			t.Errorf("%d/%.5s: blocked here %v, elsewhere %v", id, m, here, elsewhere)
		}
		return here
	}
	if err := g.ClearCooldown(t.Context(), 1, "a"); err != nil || blocked(1, "a") || !blocked(1, "b") || !blocked(1, long) {
		t.Fatalf("ClearCooldown: %v", err)
	}
	if err := g.ClearAccount(t.Context(), 1); err != nil || blocked(1, "b") || blocked(1, long) || !blocked(12, "a") {
		t.Fatalf("ClearAccount: %v", err)
	}
}

// Two nodes on one KV: a clear on either ends the block on the other within
// five seconds, not at the block's own time.
func TestModelGateClearReachesOtherNodes(t *testing.T) {
	for name, clear := range map[string]func(*ModelGate) error{
		"model":   func(g *ModelGate) error { return g.ClearCooldown(t.Context(), 7, "m") },
		"account": func(g *ModelGate) error { return g.ClearAccount(t.Context(), 7) },
	} {
		h := newFakeHost()
		writer, c := newTestGate(h)
		reader, _ := newTestGate(h)
		third, _ := newTestGate(h)
		reader.now, third.now = c.now, c.now
		writer.RecordCooldown(t.Context(), 7, "m", testNow.Add(time.Hour), "used up")
		blocked := func(g *ModelGate) bool { b, _, _ := g.Check(t.Context(), 7, "m", 0); return b }
		if !blocked(writer) || !blocked(reader) {
			t.Fatalf("%s: not blocked", name)
		}
		if err := clear(third); err != nil || blocked(third) {
			t.Fatalf("%s: clear: %v", name, err)
		}
		c.t = testNow.Add(gatePositiveL1TTL - time.Second)
		if n := h.kv.count("Get"); !blocked(writer) || !blocked(reader) || h.kv.count("Get") != n {
			t.Errorf("%s: a block just read is read again", name)
		}
		c.t = testNow.Add(gatePositiveL1TTL)
		if blocked(writer) || blocked(reader) {
			t.Errorf("%s: still blocked five seconds after the clear", name)
		}
	}
}

// A block that has to be read again while the KV is down goes on.
func TestModelGateKeepsBlockWhileKVIsDown(t *testing.T) {
	h := newFakeHost()
	g, c := newTestGate(h)
	g.RecordCooldown(t.Context(), 7, "m", testNow.Add(time.Minute), "")
	h.kv.err = errors.New("kv down")
	for _, after := range []time.Duration{gatePositiveL1TTL, 20 * time.Second, 59 * time.Second, time.Minute} {
		c.t = testNow.Add(after)
		if blocked, _, _ := g.Check(t.Context(), 7, "m", 0); blocked != (after < time.Minute) {
			t.Errorf("after %v: blocked %v", after, blocked)
		}
	}
}

func TestModelGateBlocksAccountsWithoutTheirProxy(t *testing.T) {
	h := newFakeHost()
	g, c := newTestGate(h)
	g.Issues = NewAccountIssueStore(h.fn(), "")
	g.Issues.now = c.now
	save := func(id int64, code string) {
		if err := g.Issues.SaveIssue(t.Context(), id, AccountIssue{Code: code}); err != nil {
			t.Fatal(err)
		}
	}
	save(1, CodeProxySyncRejected)
	save(2, CodeAccountBanned) // the core's own disable covers it
	in := &pluginv1.CheckModelAvailabilityRequest{Candidates: []*pluginv1.ModelAvailabilityCandidate{
		{AccountId: 1, Model: "a"}, {AccountId: 1, Model: ""}, {AccountId: 2, Model: "a"}, {AccountId: 3, Model: "a"},
	}}
	states := func() (out string) {
		for _, r := range g.EvaluateCandidates(t.Context(), in, testNow).GetResults() {
			out += fmt.Sprintf("%d%s ", r.GetState(), r.GetReason())
		}
		return out
	}
	want := fmt.Sprintf("%[1]d%[3]s %[1]d%[3]s %[2]d %[2]d ", pluginv1.ModelAvailability_UNAVAILABLE, pluginv1.ModelAvailability_AVAILABLE, CodeProxySyncRejected)
	if got := states(); got != want {
		t.Fatalf("states %q, want %q", got, want)
	}
	// The block outlives a KV that is down; an account nothing is known of
	// is free, and the KV is not asked by every request.
	h.kv.err = errors.New("kv down")
	c.t = testNow.Add(issueMemoTTL)
	if got := states(); got != want {
		t.Errorf("KV down: states %q", got)
	}
	n := h.kv.count("Get")
	if states(); h.kv.count("Get") != n {
		t.Error("asked a KV that is down again")
	}
}

func TestModelGateKVDown(t *testing.T) {
	h := newFakeHost()
	g, _ := newTestGate(h)
	h.kv.err = errors.New("kv down")
	if blocked, _, _ := g.Check(t.Context(), 7, "m", 0); blocked {
		t.Error("blocked without knowing")
	}
	g.Check(t.Context(), 7, "m", 0)
	if n := h.kv.count("Get"); n != 1 {
		t.Errorf("asked a KV that is down %d times", n)
	}
	g.RecordCooldown(t.Context(), 7, "m", testNow.Add(time.Minute), "")
	if blocked, _, _ := g.Check(t.Context(), 7, "m", 0); !blocked {
		t.Error("this node forgot its own cooldown")
	}
	if !strings.Contains(h.logs.String(), "kv down") {
		t.Error("nothing was logged")
	}

	// Before Init the gate lives in the process alone.
	g = NewModelGate(nil, "")
	g.RecordCooldown(t.Context(), 7, "m", time.Now().Add(time.Minute), "")
	if blocked, _, _ := g.Check(t.Context(), 7, "m", 0); !blocked {
		t.Error("no cooldown without a host")
	}
}

// A read under way while the entry is written must not undo the write.
func TestModelGateReadDoesNotUndoWrite(t *testing.T) {
	h := newFakeHost()
	g, _ := newTestGate(h)
	h.kv.onGet = func() {
		h.kv.onGet = nil
		g.RecordCooldown(t.Context(), 7, "m", testNow.Add(time.Minute), "")
	}
	g.Check(t.Context(), 7, "m", 0)
	if blocked, _, _ := g.Check(t.Context(), 7, "m", 0); !blocked {
		t.Error("an old read hid a new cooldown")
	}

	g, _ = newTestGate(h)
	h.kv.onGet = func() {
		h.kv.onGet = nil
		if err := g.ClearCooldown(t.Context(), 7, "m"); err != nil {
			t.Error(err)
		}
	}
	g.Check(t.Context(), 7, "m", 0)
	if blocked, _, _ := g.Check(t.Context(), 7, "m", 0); blocked {
		t.Error("an old read brought a cleared cooldown back")
	}
}

func TestMemoIsBounded(t *testing.T) {
	m := newMemo[int, int](64)
	for i := range 32 {
		m.set(i, i, testNow, testNow) // expired
	}
	for i := 100; i < 132; i++ {
		m.set(i, i, testNow.Add(time.Hour), testNow)
	}
	m.set(200, 1, testNow.Add(time.Hour), testNow)
	if n := m.len(); n != 33 {
		t.Errorf("%d entries, want the 33 live ones", n)
	}
	for i := range 1000 {
		m.set(1000+i, i, testNow.Add(time.Hour), testNow)
		if n := m.len(); n > 64 {
			t.Fatalf("%d entries", n)
		}
	}
	if v, _, ok := m.get(1999, testNow); !ok || v != 999 {
		t.Error("the newest entry was dropped")
	}
}

func BenchmarkModelGateCheck(b *testing.B) {
	h := newFakeHost()
	g := NewModelGate(h.fn(), "")
	g.RecordCooldown(b.Context(), 7, "m", time.Now().Add(time.Hour), "")
	for b.Loop() {
		g.Check(b.Context(), 7, "m", 0)
	}
}
