package clientsim

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestH2EndToEndConcurrentIdenticalPromptAndProactiveEncryptedStrip(t *testing.T) {
	ctx := context.Background()
	host, _ := newUnitHost(t, "node-e2e-h2")
	// Background goroutines read the clock too.
	var curNowNs atomic.Int64
	curNowNs.Store(time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC).UnixNano())
	settings := persona.DefaultSettings()

	sim := New(Config{
		Clock:        func() time.Time { return time.Unix(0, curNowNs.Load()).UTC() },
		Settings:     func() *persona.Settings { return settings },
		BridgeActive: func() bool { return true },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	acc := &pluginv1.Account{
		Id:              91,
		Type:            account.TypeOAuth,
		CredentialsJson: `{"access_token":"at-91","chatgpt_account_id":"org-91","installation_id":"550e8400-e29b-41d4-a716-446655440091"}`,
	}
	creds, err := account.ParseCredentials(acc.GetCredentialsJson())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Two concurrent Turn-1 /v1/responses requests with identical prompt under the same API key & SessionFingerprint.
	sameTurn1 := []byte(`{"model":"gpt-6.3-astra","input":"Explain distributed consensus"}`)
	mkReq := func(body []byte) *pluginv1.ExecuteRequest {
		return &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{
				ApiKeyId:           15,
				UserId:             500,
				ClientProtocol:     wiredisguise.ProtocolResponses,
				SessionFingerprint: "shared-nat-fp",
			},
			Body: body,
		}
	}

	up1, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: mkReq(sameTurn1), Account: acc, Credentials: creds, AccountID: 91, EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("up1: %v", err)
	}
	b1, _ := up1.Build()

	curNowNs.Add(int64(5 * time.Millisecond))
	up2, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: mkReq(sameTurn1), Account: acc, Credentials: creds, AccountID: 91, EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("up2: %v", err)
	}
	b2, _ := up2.Build()

	thr1, thr2 := b1.GetHeaders()["thread-id"], b2.GetHeaders()["thread-id"]
	turn1 := gjson.Get(b1.GetHeaders()["x-codex-turn-metadata"], "turn_id").Str
	turn2 := gjson.Get(b2.GetHeaders()["x-codex-turn-metadata"], "turn_id").Str
	if thr1 == "" || thr2 == "" || thr1 == thr2 || turn1 == turn2 {
		t.Fatalf("concurrent identical Turn-1 requests collided: thr=(%s, %s) turn=(%s, %s)", thr1, thr2, turn1, turn2)
	}

	// Complete Stream 1 and emit an observed compaction id_binding token on Stream 1's thread!
	obs1, _ := simstate.ParseObsContext(b1.GetHeaders()[wiredisguise.ObsCtxHeader])
	verifiedCmpFernet := "gAAAAABnVERIFIED_91_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	foreignCmpFernet := "gAAAAABnFOREIGN__99_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	foreignArgFernet := "gAAAAABnFOREIGN_ARG_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	dur := int64(120)
	doneBytes, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:            bgtelemetry.ObsKindTurnDone,
		Transport:       "http",
		Status:          200,
		AccountID:       91,
		ThreadID:        obs1.ThreadID,
		LogicalThreadID: obs1.LogicalThreadID,
		TurnID:          obs1.TurnID,
		TurnState:       "ts-stream1-done",
		ResponseID:      "resp_11111111111111111111111111111111",
		CompletedStatus: "completed",
		ObsTimingWire:   bgtelemetry.ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			ReasoningItems: []simstate.ReasoningObservedItem{
				{
					AnchorKind: "id_binding",
					Anchor:     codexprim.ShortSHA256Hex(verifiedCmpFernet, 16),
					ItemID:     "cmp_91_ok",
				},
			},
		},
	})
	sim.ObserveBridgeLine(doneBytes)
	if err := sim.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// 2. Step 2 tool continuation of Stream 1 carries verifiedCmpFernet + unverified foreignCmpFernet & foreignArgFernet (without ForceSalted!):
	//    - Must hit Stream 1's thr1, preserve turn1, and replay x-codex-turn-state="ts-stream1-done";
	//    - Must keep verifiedCmpFernet while 100% stripping foreignCmpFernet and foreignArgFernet!
	curNowNs.Add(int64(50 * time.Millisecond))
	step2ContBody := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "user", "content": "Explain distributed consensus"},
			{"type": "compaction", "id": "cmp_91_ok", "encrypted_content": %q},
			{"type": "compaction", "id": "cmp_foreign_bad", "encrypted_content": %q},
			{"type": "function_call", "id": "fc_foreign_bad", "call_id": "call_Foreign01", "name": "sh", "arguments": %q, "encrypted_function_args": ["secret"]},
			{"type": "function_call_output", "call_id": "call_Foreign01", "output": "ok"}
		]
	}`, verifiedCmpFernet, foreignCmpFernet, fmt.Sprintf(`{"secret":%q}`, foreignArgFernet)))

	upStep2, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: mkReq(step2ContBody), Account: acc, Credentials: creds, AccountID: 91, EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("upStep2: %v", err)
	}
	bStep2, _ := upStep2.Build()
	if bStep2.GetHeaders()["thread-id"] != thr1 || bStep2.GetHeaders()["x-codex-turn-state"] != "ts-stream1-done" {
		t.Fatalf("Step 2 continuation failed to hit Stream 1 slot/turn-state: hdrs=%v", bStep2.GetHeaders())
	}
	shapedStr := string(bStep2.GetBody())
	if !strings.Contains(shapedStr, verifiedCmpFernet) {
		t.Fatalf("Step 2 stripped verified same-account compaction fernet:\n%s", shapedStr)
	}
	for _, leaked := range []string{foreignCmpFernet, foreignArgFernet, "cmp_foreign_bad", "fc_foreign_bad"} {
		if strings.Contains(shapedStr, leaked) {
			t.Fatalf("Step 2 leaked unverified cross-account token %q:\n%s", leaked, shapedStr)
		}
	}

	// 3. Turn 2 follow-up user message ALSO hits Stream 1's thr1!
	curNowNs.Add(int64(50 * time.Millisecond))
	turn2FollowupBody := []byte(`{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "user", "content": "Explain distributed consensus"},
			{"role": "assistant", "content": [{"type": "output_text", "text": "Consensus summary."}]},
			{"role": "user", "content": "Now compare Paxos"}
		]
	}`)
	upTurn2, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: mkReq(turn2FollowupBody), Account: acc, Credentials: creds, AccountID: 91, EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("upTurn2: %v", err)
	}
	bTurn2, _ := upTurn2.Build()
	if bTurn2.GetHeaders()["thread-id"] != thr1 {
		t.Fatalf("Turn 2 follow-up failed to hit Stream 1 thr1 (%s): got %s", thr1, bTurn2.GetHeaders()["thread-id"])
	}
}
