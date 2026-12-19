package modelcheck

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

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

// A probe takes at most 3 minutes, and none runs into the last 30 s before
// the run's deadline.
func TestProbeTimeout(t *testing.T) {
	now := time.Now()
	bg := context.Background()
	if d := probeTimeout(bg, now); d != 3*time.Minute {
		t.Fatalf("no bound: %s", d)
	}
	ctx, cancel := context.WithDeadline(bg, now.Add(2*time.Minute))
	defer cancel()
	if d := probeTimeout(ctx, now); d != 90*time.Second {
		t.Fatalf("the run's deadline: %s", d)
	}
}

// A probe call past its deadline is a timeout; any other failed call is an
// error.
func TestProbeCallError(t *testing.T) {
	if got := verifier.Classify(probeCallError(status.Error(codes.DeadlineExceeded, "late"))); got != verifier.OutcomeTimeout {
		t.Fatalf("deadline = %s", got)
	}
	err := probeCallError(status.Error(codes.Unavailable, "gone"))
	if got := verifier.Classify(err); got != verifier.OutcomeError || err.Error() != "probe: gone" {
		t.Fatalf("unavailable = %s %v", got, err)
	}
}

// The automatic disable names the model detected and its probability, or the
// partial valid-sample count when uncalibrated.
func TestMismatchReason(t *testing.T) {
	r := model.Result{Model: "gpt-6.1-sol", TopModel: "gpt-5.6-luna", TopProbability: 0.91, ProbabilityStatus: verifier.ProbabilityCalibrated}
	if got := mismatchReason(r); got != "fingerprint mismatch on gpt-6.1-sol (detected as gpt-5.6-luna, 91.0%)" {
		t.Fatalf("reason = %q", got)
	}
	partial := model.Result{Model: "gpt-6.3-astra", TopModel: "gpt-5.6-luna", ValidSamples: 2, ProbabilityStatus: verifier.ProbabilityUncalibrated}
	if got := mismatchReason(partial); got != "fingerprint mismatch on gpt-6.3-astra (detected as gpt-5.6-luna on 2/3 partial samples)" {
		t.Fatalf("partial reason = %q", got)
	}
}

// A run stops starting verifications early enough for the longest of them
// (initial wave + up to 3 replenishment waves, each at most probeTimeoutMax)
// to end before its deadline, leaving most of the one-hour task to start them.
func TestRunWindow(t *testing.T) {
	if runWindow != 13*time.Minute+30*time.Second || runWindow > taskTimeout/4 {
		t.Fatalf("window = %s, the task has %s", runWindow, taskTimeout)
	}
}
