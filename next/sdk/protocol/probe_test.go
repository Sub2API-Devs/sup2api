package protocol

import (
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// A probe's time limit: the default for 0, capped at ProbeMaxTimeout; a
// negative one is refused.
func TestProbeTimeout(t *testing.T) {
	for _, tc := range []struct {
		in   int64
		want time.Duration
	}{{0, 300 * time.Second}, {1, time.Second}, {900, 900 * time.Second}, {5000, 900 * time.Second}} {
		if got := ProbeTimeout(&pluginv1.ProbeAccountModelRequest{TimeoutSeconds: tc.in}); got != tc.want {
			t.Fatalf("ProbeTimeout(%d) = %s, want %s", tc.in, got, tc.want)
		}
	}
	in := &pluginv1.ProbeAccountModelRequest{AccountId: 1, Model: "m", Prompt: "p", TimeoutSeconds: -1}
	if err := CheckProbe(in); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("negative timeout: %v", err)
	}
	in.TimeoutSeconds = 5000
	if err := CheckProbe(in); err != nil {
		t.Fatalf("a timeout over the cap is capped, not refused: %v", err)
	}
}
