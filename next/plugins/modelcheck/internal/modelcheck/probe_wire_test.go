package modelcheck

import (
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// Each probe asks for the core's default time limit explicitly, and the
// answer's end and usage go into the history with its text.
func TestProbeWire(t *testing.T) {
	in := probeRequest(7, "gpt-5", "count")
	if in.GetAccountId() != 7 || in.GetModel() != "gpt-5" || in.GetPrompt() != "count" || in.GetTimeoutSeconds() != 300 {
		t.Fatalf("probe request: %v", in)
	}
	a := answerOf(&pluginv1.ProbeAccountModelResponse{Text: "1 2", FinishReason: "length", InputTokens: 12, OutputTokens: 34,
		ErrorCode: "incomplete_answer"})
	if a.Text != "1 2" || a.FinishReason != "length" || a.InputTokens != 12 || a.OutputTokens != 34 {
		t.Fatalf("answer: %+v", a)
	}
}
