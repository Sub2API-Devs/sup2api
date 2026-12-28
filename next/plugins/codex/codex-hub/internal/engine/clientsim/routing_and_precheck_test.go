package clientsim

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestSimulateUpstreamAppliesRoutingOverrideAndMultiKeyFailover(t *testing.T) {
	ctx := context.Background()
	host, _ := newUnitHost(t, "node-1")
	curNow := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)

	settings := persona.DefaultSettings()
	settings.TelemetryEnabled = false
	sim := New(Config{
		Clock:    func() time.Time { return curNow },
		Settings: func() *persona.Settings { return settings },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()
	sim.Configure(ctx, settings)

	// Seed ClientState L1 with AccountRoutingOverride = "us_cr" for Account 11.
	csRaw, _ := json.Marshal(bgtelemetry.ClientState{
		BootCompleted:          true,
		AccountRoutingOverride: "us_cr",
	})
	sim.svc.Load().Store().PutL1(simstate.KeyClientState(11), csRaw, simstate.TTLClientState)

	acc11 := &pluginv1.Account{
		Id:              11,
		Type:            account.TypeOAuth,
		CredentialsJson: `{"access_token":"tok-11","chatgpt_account_id":"ws-11","installation_id":"550e8400-e29b-41d4-a716-446655440011"}`,
	}
	creds11, err := account.ParseCredentials(acc11.GetCredentialsJson())
	if err != nil {
		t.Fatal(err)
	}
	acc22 := &pluginv1.Account{
		Id:              22,
		Type:            account.TypeOAuth,
		CredentialsJson: `{"access_token":"tok-22","chatgpt_account_id":"ws-22","installation_id":"550e8400-e29b-41d4-a716-446655440022"}`,
	}
	creds22, err := account.ParseCredentials(acc22.GetCredentialsJson())
	if err != nil {
		t.Fatal(err)
	}

	parentUUID := simstate.MintUUIDv7WithMinTs(curNow.UnixMilli() - 50)
	// Step 1 on Account 11 claims parentUUID and emits x-openai-account-routing-override: us_cr.
	up1, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        acc11,
		Credentials:    creds11,
		AccountID:      11,
		ClientProtocol: wiredisguise.ProtocolResponses,
		InboundHeaders: map[string]string{"thread-id": parentUUID},
		RawBody:        []byte(`{"model":"gpt-5.3-codex","input":[{"role":"user","content":"root turn"}]}`),
	})
	if err != nil {
		t.Fatalf("acc11 SimulateUpstream: %v", err)
	}
	built1, err := up1.Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := built1.GetHeaders()["x-openai-account-routing-override"]; got != "us_cr" {
		t.Fatalf("expected x-openai-account-routing-override=\"us_cr\", got %q", got)
	}
	if gotThr := built1.GetHeaders()["thread-id"]; gotThr != parentUUID {
		t.Fatalf("expected Account 11 primary passthrough thread-id=%q, got %q", parentUUID, gotThr)
	}

	// Step 2: Subagent childUUID referencing Account 11's parentUUID lands on Account 22 ->
	// PrecheckRequestFull detects cross-account parent ownership and forces salted non-passthrough child thread-id!
	childUUID := simstate.MintUUIDv7WithMinTs(curNow.UnixMilli())
	up2, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        acc22,
		Credentials:    creds22,
		AccountID:      22,
		ClientProtocol: wiredisguise.ProtocolResponses,
		InboundHeaders: map[string]string{
			"thread-id":                childUUID,
			"x-codex-parent-thread-id": parentUUID,
			"x-openai-subagent":        "collab_spawn",
		},
		RawBody: []byte(`{"model":"gpt-5.3-codex","input":[{"role":"user","content":"subagent turn"}]}`),
	})
	if err != nil {
		t.Fatalf("acc22 subagent SimulateUpstream: %v", err)
	}
	built2, err := up2.Build()
	if err != nil {
		t.Fatal(err)
	}
	if gotChildThr := built2.GetHeaders()["thread-id"]; gotChildThr == childUUID || gotChildThr == parentUUID {
		t.Fatalf("expected cross-account subagent thread-id to be salted away from %q/%q, got %q", childUUID, parentUUID, gotChildThr)
	}
	if _, hasOverride22 := built2.GetHeaders()["x-openai-account-routing-override"]; hasOverride22 {
		t.Fatal("Account 22 without routing override must not emit x-openai-account-routing-override")
	}
}
