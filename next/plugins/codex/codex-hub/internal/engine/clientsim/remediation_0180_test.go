package clientsim

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestDim4AP0_1PinnedHandshakeClearsSubagentAndNeverSelfLoopsParentThread(t *testing.T) {
	nowMs := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC).UnixMilli()
	thr := codexprim.NewUUIDv7At(nowMs - 50)
	turn := codexprim.NewUUIDv7At(nowMs)
	borrowedRoot := codexprim.NewUUIDv7At(nowMs - 20)
	borrowedParent := codexprim.NewUUIDv7At(nowMs - 10)

	// 1. Direct unit test: borrowed / self-looping ids cleaned when handshake was a root main-agent session.
	dirty := wiredisguise.TurnIdentity{
		TurnLineageSpec: wiredisguise.TurnLineageSpec{
			ThreadID:           thr,
			SessionID:          thr,
			TurnID:             turn,
			SaltedRootTurn:     borrowedRoot,
			SaltedParentThread: thr, // dangerous self-loop!
			SaltedParentTurn:   borrowedParent,
			Subagent:           "collab_spawn",
		},
	}
	rootHandshakeOV := wiredisguise.LineageOverride{
		LogicalThreadID: thr,
		ThreadID:        thr,
		SessionID:       thr,
		HeaderSessionID: thr,
	}
	cleaned := applyPinnedHandshakeLineage(dirty, rootHandshakeOV, false)
	if cleaned.SaltedParentThread != "" || cleaned.SaltedParentTurn != "" || cleaned.Subagent != "" {
		t.Fatalf("root handshake failed to clear borrowed subagent/parent fields: %+v", cleaned)
	}
	if cleaned.SaltedRootTurn != cleaned.TurnID {
		t.Fatalf("root handshake must align SaltedRootTurn (%q) == TurnID (%q)", cleaned.SaltedRootTurn, cleaned.TurnID)
	}

	// 2. End-to-end Simulator prewarm handshake -> Frame #1 with TurnPoolSize=1 exhausted by another thread.
	ctx := context.Background()
	curNow := time.UnixMilli(nowMs)
	host, _ := newUnitHost(t, "node-ws-root")
	settings := &persona.Settings{
		SessionPoolSize: 4,
		TurnPoolSize:    1,
	}
	sim := New(Config{
		Clock:    func() time.Time { return curNow },
		Settings: func() *persona.Settings { return settings },
		BridgeActive: func() bool {
			return true
		},
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("sim.Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	acc := &pluginv1.Account{Id: 77, Type: "codex"}
	creds := account.Credentials{AccessToken: "at-77", ChatGPTAccountID: "org-77", PlanType: "pro"}

	// Occupy the single turn slot with another root conversation first.
	_, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account: acc, Credentials: creds, AccountID: 77,
		RawBody: []byte(`{"model":"gpt-6.3-astra","input":"occupy slot 0"}`),
	})
	if err != nil {
		t.Fatalf("occupy slot: %v", err)
	}

	// Establish a root prewarm WS handshake.
	var hsLin WSHandshakeLineage
	_, err = sim.SimulateUpstream(ctx, UpstreamInput{
		Account: acc, Credentials: creds, AccountID: 77,
		WebSocket:           true,
		RawBody:             []byte(`{"type":"response.create","model":"gpt-6.3-astra","generate":false,"input":[]}`),
		OutHandshakeLineage: &hsLin,
	})
	if err != nil {
		t.Fatalf("WS prewarm handshake: %v", err)
	}
	if hsLin.ThreadID == "" || hsLin.ParentThreadID != "" || hsLin.Subagent != "" {
		t.Fatalf("unexpected root prewarm WSHandshakeLineage: %+v", hsLin)
	}

	// Dispatch Frame #1 pinned to hsLin.ToLineageOverride(true).
	upFrame1, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:           acc,
		Credentials:       creds,
		AccountID:         77,
		WebSocket:         true,
		WSFrameOnly:       true,
		ReplaceActiveTurn: true,
		RestoredLineage:   hsLin.ToLineageOverride(true),
		RawBody:           []byte(`{"type":"response.create","model":"gpt-6.3-astra","input":"hello from frame 1"}`),
	})
	if err != nil {
		t.Fatalf("WS Frame #1: %v", err)
	}
	builtF1, err := upFrame1.Build()
	if err != nil {
		t.Fatal(err)
	}
	cm := gjson.GetBytes(builtF1.GetBody(), "client_metadata")
	tm := gjson.Parse(cm.Get("x-codex-turn-metadata").Str)
	if cm.Get("thread_id").Str != hsLin.ThreadID {
		t.Fatalf("Frame #1 thread_id=%q, want %q", cm.Get("thread_id").Str, hsLin.ThreadID)
	}
	if cm.Get("x-codex-parent-thread-id").Exists() || tm.Get("parent_thread_id").Exists() ||
		cm.Get("parent_turn_id").Exists() || tm.Get("parent_turn_id").Exists() ||
		cm.Get("x-openai-subagent").Exists() || tm.Get("subagent_kind").Exists() {
		t.Fatalf("Frame #1 leaked borrowed/self-loop parent or subagent lineage: cm=%s tm=%s", cm.Raw, tm.Raw)
	}
	if cm.Get("root_turn_id").Str != cm.Get("turn_id").Str {
		t.Fatalf("Frame #1 root_turn_id (%q) != turn_id (%q)", cm.Get("root_turn_id").Str, cm.Get("turn_id").Str)
	}
}

func TestDim4AP1_1And2InboundCookieAndClaudeParentAgentHeaderNeverLeak(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	host, _ := newUnitHost(t, "node-cookie")
	sim := New(Config{
		Clock: func() time.Time { return now },
		BridgeActive: func() bool {
			return true
		},
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("sim.Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	const targetURL = "https://chatgpt.com/backend-api/codex/responses"
	sim.Service().State().ApplyCookieUpdatesForURL(ctx, 88, "direct", targetURL, []string{
		"cf_clearance=account_jar_cf; Path=/; Domain=.chatgpt.com; Secure; HttpOnly",
	}, now)

	acc := &pluginv1.Account{Id: 88, Type: "codex"}
	creds := account.Credentials{AccessToken: "at-88", ChatGPTAccountID: "org-88", PlanType: "plus"}
	parentUUID := "550e8400-e29b-41d4-a716-446655440000"

	up, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: &pluginv1.ExecuteRequest{
			InboundHeaders: map[string]string{
				"Cookie":                        "caller_gateway_sid=LEAKED_SECRET; __cf_bm=spoofed_caller_bm",
				"x-claude-code-session-id":      parentUUID,
				"x-claude-code-parent-agent-id": parentUUID,
			},
			Body: []byte(fmt.Sprintf(`{"model":"gpt-6.3-astra","input":"subagent task"}`)),
		},
		Account:     acc,
		Credentials: creds,
		AccountID:   88,
		TargetURL:   targetURL,
	})
	if err != nil {
		t.Fatalf("SimulateUpstream: %v", err)
	}
	built, err := up.Build()
	if err != nil {
		t.Fatal(err)
	}
	gotCookie := built.GetHeaders()["cookie"]
	if strings.Contains(gotCookie, "caller_gateway_sid") || strings.Contains(gotCookie, "spoofed_caller_bm") {
		t.Fatalf("inbound caller Cookie leaked to chatgpt.com: %q", gotCookie)
	}
	if gotCookie != "cf_clearance=account_jar_cf" {
		t.Fatalf("expected only AccountCookieJar cookie, got %q", gotCookie)
	}
	if v, ok := built.GetHeaders()["x-claude-code-parent-agent-id"]; !ok || v != "" {
		t.Fatalf("expected empty RemoveHeader tombstone for x-claude-code-parent-agent-id, got ok=%v v=%q", ok, v)
	}
}
