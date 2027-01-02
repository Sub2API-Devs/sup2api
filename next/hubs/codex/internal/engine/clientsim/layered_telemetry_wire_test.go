package clientsim

import (
	"context"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestSimulateUpstreamAnalyticsEnabledFollowsAccountTelemetryModeAndConfigureKeepsOwners(t *testing.T) {
	ctx := context.Background()
	host, _ := newUnitHost(t, "node-sim-tele")
	curNow := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)

	settings := persona.DefaultSettings()
	settings.TelemetryEnabled = true
	sim := New(Config{
		Clock:    func() time.Time { return curNow },
		Settings: func() *persona.Settings { return settings },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	mkAcc := func(id int64, settingsJSON string) (*pluginv1.Account, account.Credentials) {
		acc := &pluginv1.Account{
			Id:              id,
			Type:            account.TypeOAuth,
			CredentialsJson: `{"access_token":"tok-tele","chatgpt_account_id":"ws-tele","installation_id":"550e8400-e29b-41d4-a716-446655440099"}`,
			SettingsJson:    settingsJSON,
		}
		creds, err := account.ParseCredentials(acc.GetCredentialsJson())
		if err != nil {
			t.Fatal(err)
		}
		return acc, creds
	}

	// Downstream tries to spoof analytics_enabled=true on an "off" account and analytics_enabled=false on an "on" account.
	spoofTrueBody := []byte(`{"model":"gpt-6.3-astra","input":"hi","client_metadata":{"x-codex-turn-metadata":"{\"analytics_enabled\":true}"}}`)
	spoofFalseBody := []byte(`{"model":"gpt-6.3-astra","input":"hi","client_metadata":{"x-codex-turn-metadata":"{\"analytics_enabled\":false}"}}`)

	checkAnalyticsFlag := func(acc *pluginv1.Account, creds account.Credentials, body []byte, want bool) {
		t.Helper()
		up, err := sim.SimulateUpstream(ctx, UpstreamInput{
			Account:        acc,
			Credentials:    creds,
			AccountID:      acc.GetId(),
			ClientProtocol: wiredisguise.ProtocolResponses,
			EmulateClient:  true,
			RawBody:        body,
		})
		if err != nil {
			t.Fatalf("SimulateUpstream: %v", err)
		}
		built, err := up.Build()
		if err != nil {
			t.Fatal(err)
		}
		hdrTM := built.GetHeaders()["x-codex-turn-metadata"]
		bodyTM := gjson.GetBytes(built.GetBody(), "client_metadata.x-codex-turn-metadata").Str
		if hdrTM == "" || bodyTM == "" {
			t.Fatalf("turn metadata skeleton must never be stripped when telemetry is off: hdr=%q body=%s", hdrTM, built.GetBody())
		}
		if gjson.Get(hdrTM, "analytics_enabled").Bool() != want || gjson.Get(bodyTM, "analytics_enabled").Bool() != want {
			t.Fatalf("analytics_enabled mismatch (want %v): hdr=%s body=%s", want, hdrTM, bodyTM)
		}
	}

	accInherit, credsInherit := mkAcc(41, `{"telemetry_mode":"inherit"}`)
	accOff, credsOff := mkAcc(42, `{"telemetry_mode":"off"}`)
	accOn, credsOn := mkAcc(43, `{"telemetry_mode":"on"}`)

	// Global = true -> inherit: true, off: false, on: true (ignoring downstream spoofed values).
	checkAnalyticsFlag(accInherit, credsInherit, spoofFalseBody, true)
	checkAnalyticsFlag(accOff, credsOff, spoofTrueBody, false)
	checkAnalyticsFlag(accOn, credsOn, spoofFalseBody, true)
	if err := sim.WaitAsync(ctx); err != nil {
		t.Fatal(err)
	}

	// Switching global TelemetryEnabled = false via Configure MUST NOT stop active OwnerSupervisors!
	settings.TelemetryEnabled = false
	sim.Configure(ctx, settings)
	if active, _ := sim.AccountLiveStatus(ctx, 41); !active {
		t.Fatal("Simulator.Configure(telemetry_enabled=false) stopped active mandatory lifecycle OwnerSupervisor!")
	}
	checkAnalyticsFlag(accInherit, credsInherit, spoofTrueBody, false)
	checkAnalyticsFlag(accOff, credsOff, spoofTrueBody, false)
	checkAnalyticsFlag(accOn, credsOn, spoofFalseBody, true)
}
