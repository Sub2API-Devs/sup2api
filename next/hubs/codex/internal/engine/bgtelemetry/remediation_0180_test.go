package bgtelemetry

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type statusOverrideHost struct {
	pluginsdk.Host
	mu      sync.Mutex
	enabled bool
	status  string
}

func (h *statusOverrideHost) set(enabled bool, st string) {
	h.mu.Lock()
	h.enabled = enabled
	h.status = st
	h.mu.Unlock()
}

func (h *statusOverrideHost) ListAccounts(_ context.Context, _ pluginsdk.AccountQuery) ([]pluginsdk.AccountSummary, string, error) {
	h.mu.Lock()
	en, st := h.enabled, h.status
	h.mu.Unlock()
	return []pluginsdk.AccountSummary{
		{ID: 7, Enabled: en, Status: st},
	}, "", nil
}

func TestDim4BP0_1RateLimitedAndCooldownKeepResidencyAndEmitTurnEvent(t *testing.T) {
	ch := newClusterHarness(t)
	host := &statusOverrideHost{Host: ch.baseHost, enabled: true, status: "active"}
	svc := New(Config{Host: host, Clock: ch.clock, NodeID: "node-a"})
	svc.SetAnalyticsReporting(true)
	defer func() { _ = svc.Shutdown(context.Background()) }()

	ctx := context.Background()
	const acctID int64 = 7
	tok := makeJWT(1700000100, 1900000100)
	thrID := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli())
	turn1 := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 10)

	// 1. Seed durable ChatGPT cookie and initial active turn residency.
	const targetURL = "https://chatgpt.com/backend-api/codex/responses"
	svc.State().ApplyCookieUpdatesForURL(ctx, acctID, "direct", targetURL, []string{
		"cf_clearance=durable_cf_token; Path=/; Domain=.chatgpt.com; Secure; HttpOnly",
	}, ch.now)

	_, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turn1, RootTurnID: turn1, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled: true, TargetURL: targetURL,
			},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tok, ChatGPTAccountID: "org_7",
			InstallationID: "77777777-7777-4777-8777-777777777777", PlanType: "plus",
			UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest initial: %v", err)
	}
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync initial boot: %v", err)
	}

	// 2. Host marks account "rate_limited" (or "cooldown") on 429 before turn telemetry drains.
	for i, transientStatus := range []string{"rate_limited", "cooldown"} {
		host.set(true, transientStatus)
		svc.sender.InvalidateAccountEnabledCache(acctID)
		if en, ok := svc.sender.CheckAccountEnabled(ctx, acctID); !ok || !en {
			t.Fatalf("status=%q must be treated as enabled, got enabled=%v ok=%v", transientStatus, en, ok)
		}

		turn429 := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + int64(100*(i+1)))
		prep429, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
				TurnID: turn429, RootTurnID: turn429, SessionPoolSize: 4, TurnPoolSize: 5,
				PrepareTurnContext: simstate.PrepareTurnContext{
					TelemetryEnabled: true, TargetURL: targetURL, Model: "gpt-6.3-astra",
				},
			},
			TurnAuthInput: TurnAuthInput{
				AccountType: "codex", AccessToken: tok, ChatGPTAccountID: "org_7",
				InstallationID: "77777777-7777-4777-8777-777777777777", PlanType: "plus",
				UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
			},
		})
		if err != nil {
			t.Fatalf("PrepareRequest under %s: %v", transientStatus, err)
		}
		if !strings.Contains(prep429.CookieHeader, "cf_clearance=durable_cf_token") {
			t.Fatalf("cookie residency lost under %s: %q", transientStatus, prep429.CookieHeader)
		}

		ch.mu.Lock()
		beforeReqs := len(ch.reqs)
		ch.mu.Unlock()

		obsLine, _ := json.Marshal(BridgeWireObservation{
			Kind:            ObsKindTurnDone,
			AccountID:       acctID,
			ProxyFP:         "direct",
			RequestKind:     "responses",
			Status:          429,
			ThreadID:        prep429.PoolDecision.ThreadID,
			LogicalThreadID: thrID,
			TurnID:          prep429.PoolDecision.TurnID,
			ErrorCode:       "usage_limit_reached",
		})
		svc.OnStdoutLine(obsLine)
		if err := svc.WaitAsync(ctx); err != nil {
			t.Fatalf("WaitAsync 429 %s: %v", transientStatus, err)
		}

		ch.mu.Lock()
		recent := append([]recordedHTTPReq(nil), ch.reqs[beforeReqs:]...)
		ch.mu.Unlock()

		sawTurnEvent := false
		for _, r := range recent {
			if strings.Contains(r.URL, "/analytics-events/events") && gjson.GetBytes(r.Body, "events.0.event_type").Str == "codex_turn_event" {
				sawTurnEvent = true
			}
		}
		if !sawTurnEvent {
			t.Fatalf("status=%q dropped 429 codex_turn_event (recorded %d requests)", transientStatus, len(recent))
		}
	}

	// 3. Administrative disable (Enabled=false) triggers onAccountDisabled with credentialOrProxyChanged=false,
	//    preserving durable ChatGPT cookies and session pool state when re-enabled!
	host.set(false, "disabled")
	svc.sender.InvalidateAccountEnabledCache(acctID)
	if en, ok := svc.sender.CheckAccountEnabled(ctx, acctID); !ok || en {
		t.Fatalf("Enabled=false must return (false, true), got (%v, %v)", en, ok)
	}
	if svc.sender.onAccountDisabled != nil {
		svc.sender.onAccountDisabled(ctx, acctID)
	}
	cookieAfterDisable, _ := svc.CookieHeaderForAccount(ctx, acctID, "", targetURL)
	if !strings.Contains(cookieAfterDisable, "cf_clearance=durable_cf_token") {
		t.Fatalf("administrative disable nuked durable cf_clearance cookie: %q", cookieAfterDisable)
	}
}

func TestDim2P1_7ClassifyObservedToolTableParity(t *testing.T) {
	cases := []struct {
		kind, ns, name string
		wantCat        string
		wantName       string
	}{
		{"dynamic", "", "CustomTool", ToolCategoryDynamic, "CustomTool"},
		{"", "mcp__codex_tui", "open", ToolCategoryMCP, "mcp__codex_tui__open"},
		{"", "mcp__codex_tui", "mcp__codex_tui__open", ToolCategoryMCP, "mcp__codex_tui__open"},
		{"mcp", "", "search", ToolCategoryMCP, "search"},
		{"command", "", "exec_command", ToolCategoryCommand, "exec_command"},
		{"", "", "write_stdin", ToolCategoryCommand, "write_stdin"},
		{"unified_exec", "", "foo", ToolCategoryCommand, "unified_exec"},
		{"", "container", "exec", ToolCategoryCommand, "shell"},
		{"patch", "", "anything", ToolCategoryFileChange, "apply_patch"},
		{"", "", "apply_patch", ToolCategoryFileChange, "apply_patch"},
		{"", "web", "run", ToolCategoryWebSearch, "web_search"},
		{"", "image_gen", "imagegen", ToolCategoryImageGen, "image_generation"},
		{"", "multi_agent_v1", "spawn_agent", ToolCategoryCollab, "spawn_agent"},
		{"collab", "", "wait", ToolCategoryCollab, "wait_agent"},
		{"", "multi_agent_v1", "stop_agent", ToolCategoryBuiltinHarness, "stop_agent"},
		{"", "clock", "curr_time", ToolCategoryControl, "clock.curr_time"},
		{"", "", "tool_search", ToolCategoryBuiltinHarness, "tool_search"},
		{"function", "", "user_custom_fn", ToolCategoryDynamic, "user_custom_fn"},
	}
	for _, tc := range cases {
		gotCat, gotName := ClassifyObservedTool(tc.kind, tc.ns, tc.name)
		if gotCat != tc.wantCat || gotName != tc.wantName {
			t.Fatalf("ClassifyObservedTool(%q, %q, %q) = (%q, %q), want (%q, %q)",
				tc.kind, tc.ns, tc.name, gotCat, gotName, tc.wantCat, tc.wantName)
		}
	}
}
