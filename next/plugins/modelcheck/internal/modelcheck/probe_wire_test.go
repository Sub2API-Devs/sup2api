package modelcheck

import (
	"context"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// A probe asks for its time limit in whole seconds, and the answer's end and
// usage go into the history with its text.
func TestProbeWire(t *testing.T) {
	in := probeRequest(7, "gpt-5", "count", 2500*time.Millisecond)
	if in.GetAccountId() != 7 || in.GetModel() != "gpt-5" || in.GetPrompt() != "count" || in.GetTimeoutSeconds() != 3 {
		t.Fatalf("probe request: %v", in)
	}
	if n := probeRequest(7, "m", "p", -time.Minute).GetTimeoutSeconds(); n != 1 {
		t.Fatalf("a spent limit asks for %d s, want 1 (0 would be the core's default)", n)
	}
	a := answerOf(&pluginv1.ProbeAccountModelResponse{Text: "1 2", FinishReason: "length", InputTokens: 12, OutputTokens: 34,
		ErrorCode: "incomplete_answer"})
	if a.Text != "1 2" || a.FinishReason != "length" || a.InputTokens != 12 || a.OutputTokens != 34 {
		t.Fatalf("answer: %+v", a)
	}
}

// A probe takes at most 10 minutes, a re-send no more than the retry budget left,
// and none runs into the last 30 s before the run's deadline.
func TestProbeTimeout(t *testing.T) {
	now := time.Now()
	bg := context.Background()
	if d := probeTimeout(bg, now); d != 10*time.Minute {
		t.Fatalf("no bound: %s", d)
	}
	if d := probeTimeout(verifier.WithProbeLimit(bg, 70*time.Second), now); d != 70*time.Second {
		t.Fatalf("a re-send's budget: %s", d)
	}
	ctx, cancel := context.WithDeadline(bg, now.Add(2*time.Minute))
	defer cancel()
	if d := probeTimeout(ctx, now); d != 90*time.Second {
		t.Fatalf("the run's deadline: %s", d)
	}
	if d := probeTimeout(verifier.WithProbeLimit(ctx, 40*time.Second), now); d != 40*time.Second {
		t.Fatalf("both: %s", d)
	}
}

// The automatic disable names the model the mismatched rounds named; a
// result from before 0.3.0 has only its top model.
func TestMismatchReason(t *testing.T) {
	r := model.Result{Model: "gpt-6.1-sol", TopModel: "gpt-6-astra", TopProbability: 0.5, RoundsPlanned: 3, VotesMismatched: 2,
		MismatchModel: "gpt-5.6-luna", MismatchProbability: 0.91}
	if got := mismatchReason(r); got != "fingerprint mismatch on gpt-6.1-sol (detected as gpt-5.6-luna in 2 of 3 rounds, 91.0%)" {
		t.Fatalf("reason = %q", got)
	}
	r.MismatchModel = ""
	if got := mismatchReason(r); got != "fingerprint mismatch on gpt-6.1-sol (top match: gpt-6-astra 50.0%)" {
		t.Fatalf("old reason = %q", got)
	}
}

// A run stops starting verifications early enough for the longest of them
// to end before its deadline, and the one-hour task leaves a window to start
// them in for every number of rounds.
func TestRunWindow(t *testing.T) {
	if w := runWindow(3); w != 31*time.Minute+30*time.Second {
		t.Fatalf("window of 3 rounds = %s", w)
	}
	if w := runWindow(verifier.MaxRounds); w >= taskTimeout {
		t.Fatalf("window of %d rounds = %s, the task has %s", verifier.MaxRounds, w, taskTimeout)
	}
	// The window counts on re-sends ending within one probe's time.
	if verifier.DefaultRetry.Budget > probeTimeoutMax {
		t.Fatalf("retry budget %s is longer than a probe's %s", verifier.DefaultRetry.Budget, probeTimeoutMax)
	}
}
