package bgtelemetry

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestParseAccountsCheckRoutingOverrideVariants(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		acctID string
		want   string
	}{
		{
			name:   "array_matching_account_us_cr",
			body:   `{"accounts":[{"id":"org_a","plan_type":"pro","account_routing_override":"NO_CONSTRAINT"},{"id":"org_b","plan_type":"business","account_routing_override":"US_CR"}],"default_account_id":"org_a"}`,
			acctID: "org_b",
			want:   "us_cr",
		},
		{
			name:   "array_matched_no_constraint_does_not_leak_other_workspace",
			body:   `{"accounts":[{"id":"org_a","plan_type":"pro","account_routing_override":"NO_CONSTRAINT"},{"id":"org_b","plan_type":"business","account_routing_override":"us"}],"default_account_id":"org_b"}`,
			acctID: "org_a",
			want:   "",
		},
		{
			name:   "map_accounts_default_account_us",
			body:   `{"accounts":{"ws_1":{"id":"ws_1","plan_type":"enterprise","routing":{"account_routing_override":"us"}}},"default_account_id":"ws_1"}`,
			acctID: "",
			want:   "us",
		},
		{
			name:   "top_level_routing_object_fallback",
			body:   `{"accounts":[{"id":"org_x","plan_type":"plus"}],"routing":{"account_routing_override":"us_cr"}}`,
			acctID: "org_x",
			want:   "us_cr",
		},
		{
			name:   "top_level_no_constraint_ignored",
			body:   `{"account_routing_override":"NO_CONSTRAINT"}`,
			acctID: "",
			want:   "",
		},
	}
	for _, tc := range cases {
		if got := ParseAccountsCheckRoutingOverride([]byte(tc.body), tc.acctID); got != tc.want {
			t.Fatalf("%s: ParseAccountsCheckRoutingOverride() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRoutingOverridePersistenceIdleParkAndSecuritySetupColdBoot(t *testing.T) {
	ch := newClusterHarness(t)
	ch.onReq = func(_ context.Context, req *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		switch {
		case strings.Contains(req.GetUrl(), "/wham/accounts/check"):
			if req.GetAccountId() == 7 {
				return &pluginv1.ExecutionHTTPResponse{
					Status: 200,
					Body:   []byte(`{"accounts":[{"id":"org_7","plan_type":"pro","account_routing_override":"us_cr"}],"default_account_id":"org_7"}`),
				}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"accounts":[{"id":"org_8","plan_type":"pro","account_routing_override":"NO_CONSTRAINT"}],"default_account_id":"org_8"}`),
			}, nil
		case strings.Contains(req.GetUrl(), "/wham/security-setup"):
			// Official TUI ignores 404/errors on /wham/security-setup and never aborts cold boot.
			return &pluginv1.ExecutionHTTPResponse{Status: 404, Body: []byte(`{"detail":"not found"}`)}, nil
		default:
			return nil, nil
		}
	}

	svc := New(Config{
		Host:   ch.baseHost,
		Clock:  ch.clock,
		NodeID: "node-a",
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	ctx := context.Background()
	tok7 := makeJWT(1700000100, 1900000100)
	tuiUA := "codex-tui/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color (codex-tui; 0.179.0)"
	svc.TouchAccountOnRequest(ctx, 7, tok7, "org_7", "inst-7", "pro", "", tuiUA, "codex-tui", false, false, false)

	// Wait for cold boot on Account 7 (codex-tui, non-FedRAMP) to finish and populate AccountRoutingOverride.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if svc.AccountRoutingOverride(7) == "us_cr" {
			if raw, ok := svc.Store().PeekL1(simstate.KeyClientState(7)); ok && strings.Contains(string(raw), `"boot_completed":true`) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := svc.AccountRoutingOverride(7); got != "us_cr" {
		t.Fatalf("expected AccountRoutingOverride(7) == \"us_cr\", got %q", got)
	}

	// Verify /wham/security-setup was fired once with BackendClient headers (NO originator).
	var secReqs []recordedHTTPReq
	for _, r := range ch.snapshotReqs() {
		if r.AccountID == 7 && strings.Contains(r.URL, "/backend-api/wham/security-setup") {
			secReqs = append(secReqs, r)
		}
	}
	if len(secReqs) != 1 {
		t.Fatalf("expected 1 cold-boot /wham/security-setup request for codex-tui, got %d", len(secReqs))
	}
	for hk, hv := range secReqs[0].Headers {
		if strings.EqualFold(hk, "originator") {
			t.Fatalf("BackendClient /wham/security-setup must NOT send originator header, got %q=%q", hk, hv)
		}
	}
	if secReqs[0].Headers["chatgpt-account-id"] != "org_7" && secReqs[0].Headers["Chatgpt-Account-Id"] != "org_7" {
		t.Fatalf("missing chatgpt-account-id on /wham/security-setup: %v", secReqs[0].Headers)
	}

	// Advance 16m (> 15m IdleClientStopTimeout, < 8h residency) and run owner tick to park Account 7.
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	if svc.owners.HasLocalOwner(7) {
		t.Fatal("expected local owner worker to park after 16m idle")
	}
	if got := svc.AccountRoutingOverride(7); got != "us_cr" {
		t.Fatalf("expected AccountRoutingOverride(\"us_cr\") preserved across 15m idle park, got %q", got)
	}

	// Cold-boot Account 8 as Codex Desktop: must NOT call /wham/security-setup and NO_CONSTRAINT -> "".
	tok8 := makeJWT(1700000200, 1900000200)
	desktopUA := "Codex Desktop/0.179.0 (Mac OS 15.3.0; arm64) unknown (Codex Desktop; 26.1215.22330)"
	svc.TouchAccountOnRequest(ctx, 8, tok8, "org_8", "inst-8", "pro", "", desktopUA, "Codex Desktop", false, false, false)
	deadline8 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline8) {
		if raw, ok := svc.Store().PeekL1(simstate.KeyClientState(8)); ok && strings.Contains(string(raw), `"boot_completed":true`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, r := range ch.snapshotReqs() {
		if r.AccountID == 8 && strings.Contains(r.URL, "/wham/security-setup") {
			t.Fatal("Codex Desktop persona must NOT fire TUI-only /wham/security-setup")
		}
	}
	if got := svc.AccountRoutingOverride(8); got != "" {
		t.Fatalf("expected empty AccountRoutingOverride for NO_CONSTRAINT, got %q", got)
	}

	// Credential/proxy change on Account 7 clears cached AccountRoutingOverride.
	svc.NotifyAccountChanged(ctx, 7, true)
	if got := svc.AccountRoutingOverride(7); got != "" {
		t.Fatalf("expected NotifyAccountChanged(resetClientBoot=true) to clear AccountRoutingOverride, got %q", got)
	}
}
