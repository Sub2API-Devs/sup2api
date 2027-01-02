package bgtelemetry

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

// The bridge reports a handshake on its own time, so the report of a refused turn may come after the turn was
// discarded. It must not bring the turn state back.
func TestLateObservationOfARefusedTurnIsIgnored(t *testing.T) {
	const acct, thread = int64(7), "thr-refused"
	const refusedTurn, nextTurn = "01970000-0000-7000-8000-000000000701", "01970000-0000-7000-8000-000000000702"
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	ctx := context.Background()
	defer func() { _ = svc.Shutdown(ctx) }()

	prepare := func(turn string, continuation bool) PrepareOutput {
		t.Helper()
		out, err := svc.PrepareRequest(ctx, PrepareInput{PrepareInput: simstate.PrepareInput{
			AccountID: acct, LogicalThreadID: thread, TurnID: turn, RawClientTurnID: turn, IsToolContinuation: continuation,
		}})
		if err != nil || out.Meta.FinalTurnID != turn {
			t.Fatalf("prepare %s: turn %q, %v", turn, out.Meta.FinalTurnID, err)
		}
		return out
	}
	observe := func(turn string) {
		t.Helper()
		line, _ := json.Marshal(BridgeWireObservation{
			Kind: ObsKindHeaders, Transport: "ws", Status: 101, AccountID: acct,
			ThreadID: thread, LogicalThreadID: thread, TurnID: turn, TurnState: "ts-" + turn,
		})
		svc.OnStdoutLine(line)
		if err := svc.WaitAsync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func() {
		out := prepare(refusedTurn, false)
		svc.DiscardRefusedTurn(ctx, acct, thread, out.Meta.FinalThreadID, refusedTurn)
	}
	continues := func(step, turn, want string) {
		t.Helper()
		if got := prepare(turn, true).ReplayTurnState; got != want {
			t.Fatalf("%s: replayed turn state %q, want %q", step, got, want)
		}
	}

	refuse()
	observe(refusedTurn)
	continues("reported after the refusal", refusedTurn, "")

	refuse()
	prepare(nextTurn, false)
	observe(refusedTurn)
	continues("reported while the next turn runs", nextTurn, "")
	observe(nextTurn)
	continues("the next turn's own state", nextTurn, "ts-"+nextTurn)

	refuse()
	prepare(refusedTurn, false)
	observe(refusedTurn)
	continues("sent again under the same turn ID", refusedTurn, "ts-"+refusedTurn)
}
