package persona

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

func TestPickWeightedAgentDistributionAndTLSParity(t *testing.T) {
	counts := map[string]int{}
	const n = 1000
	for i := range n {
		r := (float64(i) + 0.5) / float64(n)
		ag, tp := PickWeightedAgent(r, r, r)
		fam := codexprim.ClassifyOSFamily(ag.UserAgent)
		if fam == "" {
			t.Fatalf("unrecognized OS family for %q", ag.UserAgent)
		}
		if gotFam := codexprim.TLSProfileOSFamily(tp); gotFam != fam {
			t.Fatalf("tls profile mismatch: ua=%q fam=%q tp=%q tpFam=%q", ag.UserAgent, fam, tp, gotFam)
		}
		if _, _, _, _, _, ok := codexprim.ParseOfficialUserAgent(ag.UserAgent); !ok {
			t.Fatalf("generated UA failed ParseOfficialUserAgent: %q", ag.UserAgent)
		}
		counts[fam]++
	}
	if counts["macos"] != 600 || counts["windows"] != 300 || counts["linux"] != 100 {
		t.Fatalf("unexpected distribution: %v (want macos=600 windows=300 linux=100)", counts)
	}
}
