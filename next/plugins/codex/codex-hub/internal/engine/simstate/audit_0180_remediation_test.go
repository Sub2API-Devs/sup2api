package simstate

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/kvstore"
)

func TestHotEncColdL1NonShadowMsgHashExclusionPurgeMonotonicAndCodecBounds(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 16, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)

	mgrSeed := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-seed"})
	mgrCold := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-cold"})
	mgrPeer := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-peer"})
	defer func() {
		_ = mgrSeed.Shutdown(ctx)
		_ = mgrCold.Shutdown(ctx)
		_ = mgrPeer.Shutdown(ctx)
	}()

	const acct int64 = 7701
	histFernet := "gAAAAABnHIST_VALKEY_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	hotSpawnFernet := "gAAAAABnHOT_SPAWN___1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	hotRSFernet := "gAAAAABnHOT_RS______1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	histRS := "rs_0e88285508d70202016b0fb874000000000000000000000701"
	hotRS := "rs_0e88285508d70202016b0fb874000000000000000000000702"

	hHist := codexprim.ShortSHA256Hex(histFernet, 16)
	hHotSpawn := codexprim.ShortSHA256Hex(hotSpawnFernet, 16)
	hHotRS := codexprim.ShortSHA256Hex(hotRSFernet, 16)

	// 1. [P0] Seed Valkey cli:enc:7701 on mgrSeed while mgrCold's L1 is 100% cold!
	mgrSeed.RecordAccountEncBindings(ctx, acct, []ReasoningIDBinding{
		{EncHash: hHist, ItemID: histRS},
	}, curNow.UnixMilli())

	if _, warm := mgrCold.Store().PeekL1(KeyAccountEncRing(acct)); warm {
		t.Fatal("mgrCold L1 must start cold before mid-stream hot write")
	}
	// Synchronous 0ms hot update on cold L1 MUST NOT populate/shadow m.store L1 cli:enc:7701!
	mgrCold.RecordAccountEncBindingsHot(acct, []ReasoningIDBinding{
		{EncHash: hHotSpawn},
		{EncHash: hHotRS, ItemID: hotRS},
	}, curNow.UnixMilli())
	if _, warmAfterHot := mgrCold.Store().PeekL1(KeyAccountEncRing(acct)); warmAfterHot {
		t.Fatal("RecordAccountEncBindingsHot must never shadow cold L1 cli:enc:<acct> with partial state")
	}
	// ReasoningIDMapL1 immediately exposes the hot overlay in 0ms even when L1 is cold!
	if hotMap := mgrCold.ReasoningIDMapL1(acct, "subagent-thr-1"); hotMap[hHotRS] != hotRS {
		t.Fatalf("ReasoningIDMapL1 on cold L1 missing hot rs_* ID: %+v", hotMap)
	}
	// PrepareTurnState on mgrCold merges BOTH 0ms hotEnc AND historical Valkey cli:enc:7701!
	outSub, err := mgrCold.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acct,
		LogicalThreadID:       "subagent-thr-1",
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli() + 5),
		PrepareTurnContext: PrepareTurnContext{
			PresentReasoningEncHashes: []string{hHist, hHotSpawn, hHotRS},
		},
	})
	if err != nil {
		t.Fatalf("mgrCold PrepareTurnState: %v", err)
	}
	if outSub.ReasoningIDsByEncHash[hHist] != histRS ||
		outSub.ReasoningIDsByEncHash[hHotRS] != hotRS {
		t.Fatalf("merged hotEnc + Valkey rs_* mismatch: %+v", outSub.ReasoningIDsByEncHash)
	}
	if val, ok := outSub.ReasoningIDsByEncHash[hHotSpawn]; !ok || val != "" {
		t.Fatalf("mid-stream spawn_agent hot hash missing: ok=%v val=%q", ok, val)
	}

	// 2. [P1-2] 32-hex msg_hash anchor MUST NOT be recorded as an encrypted Fernet hash!
	msgPlainHash := codexprim.ShortSHA256Hex("Plaintext assistant message anchor", 16)
	msgRSFernet := "gAAAAABnMSG_RS_OK___1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	msgRSID := "rs_0e88285508d70202016b0fb874000000000000000000000703"
	hMsgRS := codexprim.ShortSHA256Hex(msgRSFernet, 16)

	obsMsgItems := []ReasoningObservedItem{
		{
			AnchorKind: ReasoningAnchorMsgHash,
			Anchor:     msgPlainHash,
			ItemID:     msgRSID,
			RawJSON:    fmt.Sprintf(`{"id":%q,"type":"reasoning","summary":[],"encrypted_content":%q}`, msgRSID, msgRSFernet),
		},
	}
	mgrCold.RecordAccountEncHashes(ctx, acct, obsMsgItems, curNow.UnixMilli()+10)
	mgrCold.MergeReasoningItems(ctx, acct, "msg-hash-thr", obsMsgItems, curNow.UnixMilli()+10)

	mergedMsgMap := mgrCold.ReasoningIDMapL1(acct, "msg-hash-thr")
	if _, polluted := mergedMsgMap[msgPlainHash]; polluted {
		t.Fatalf("[P1-2] plaintext msg_hash anchor %s polluted encrypted hash map: %+v", msgPlainHash, mergedMsgMap)
	}
	if mergedMsgMap[hMsgRS] != msgRSID {
		t.Fatalf("expected valid reasoning Fernet hash %s -> %s, got %+v", hMsgRS, msgRSID, mergedMsgMap)
	}

	// 3. [P1-3] Warm mgrPeer's L1, then PurgeAccountRuntimeState on mgrCold wipes hotEnc, L1, and Valkey!
	_, _ = mgrPeer.PrepareTurnState(ctx, PrepareInput{
		AccountID:          acct,
		LogicalThreadID:    "peer-thr",
		TurnID:             MintUUIDv7WithMinTs(curNow.UnixMilli() + 15),
		PrepareTurnContext: PrepareTurnContext{PresentReasoningEncHashes: []string{hHist}},
	})
	if _, peerWarm := mgrPeer.Store().PeekL1(KeyAccountEncRing(acct)); !peerWarm {
		t.Fatal("expected mgrPeer L1 cli:enc to be warm before purge")
	}

	mgrCold.PurgeAccountRuntimeState(ctx, acct)
	if _, foundKV, _ := host.KV().Get(ctx, Namespace, KeyAccountEncRing(acct)); foundKV {
		t.Fatal("PurgeAccountRuntimeState must delete cli:enc:<acct> from backend KV")
	}
	if _, coldWarm := mgrCold.Store().PeekL1(KeyAccountEncRing(acct)); coldWarm {
		t.Fatal("PurgeAccountRuntimeState must delete cli:enc:<acct> from local L1")
	}
	if hotLeft := mgrCold.ReasoningIDMapL1(acct, ""); len(hotLeft) != 0 {
		t.Fatalf("PurgeAccountRuntimeState must clear in-memory hot overlay, got %+v", hotLeft)
	}
	// Relay the purge invalidation broadcast (Value == nil) to mgrPeer!
	purgeMsg, _ := json.Marshal(kvstore.BroadcastMsg{
		Event:     BroadcastEventAccountEncSync,
		AccountID: acct,
		Key:       KeyAccountEncRing(acct),
	})
	if _, accepted, berr := mgrPeer.Store().HandleBroadcast(BroadcastTopic, purgeMsg); berr != nil || !accepted {
		t.Fatalf("mgrPeer HandleBroadcast purge invalidation: accepted=%v err=%v", accepted, berr)
	}
	if _, peerStillWarm := mgrPeer.Store().PeekL1(KeyAccountEncRing(acct)); peerStillWarm {
		t.Fatal("purge broadcast must evict peer L1 cli:enc:<acct>")
	}

	// 4. [P1-4] Strictly monotonic AccountEncRing.UpdatedAtMs across same-ms MergeBindings, MergeObserved, EvictEncHashes!
	var ring AccountEncRing
	const fixedMs int64 = 1_798_000_000_500
	b1, ok1 := ring.MergeBindings([]ReasoningIDBinding{{EncHash: hHist, ItemID: histRS}}, fixedMs)
	ts1 := ring.UpdatedAtMs
	b2, ok2 := ring.MergeObserved(obsMsgItems, fixedMs)
	ts2 := ring.UpdatedAtMs
	b3, ok3 := ring.EvictEncHashes([]string{hHist}, fixedMs)
	ts3 := ring.UpdatedAtMs
	if !ok1 || !ok2 || !ok3 || !(ts1 == fixedMs && ts2 == fixedMs+1 && ts3 == fixedMs+2) {
		t.Fatalf("UpdatedAtMs not strictly monotonic under same-ms updates: ts=(%d, %d, %d)", ts1, ts2, ts3)
	}
	if AcceptBroadcast(KeyAccountEncRing(acct), b3, b2) || AcceptBroadcast(KeyAccountEncRing(acct), b2, b1) {
		t.Fatal("AcceptBroadcast accepted out-of-order same-ms broadcast payload")
	}
	if !AcceptBroadcast(KeyAccountEncRing(acct), b2, b3) {
		t.Fatal("AcceptBroadcast rejected newer monotonic broadcast payload")
	}

	// 5. [P2] Codec plain-JSON size estimation for 400 rs_* items & corrupt packed base64 bounds checks!
	var packRing AccountEncRing
	bindings400 := make([]ReasoningIDBinding, 400)
	for i := range bindings400 {
		bindings400[i] = ReasoningIDBinding{
			EncHash: fmt.Sprintf("%032x", i+1),
			ItemID:  fmt.Sprintf("rs_0e88285508d70202016b0fb874%024x", i+1),
		}
	}
	raw400, changed400 := packRing.MergeBindings(bindings400, fixedMs)
	if !changed400 || !strings.Contains(string(raw400), `"packed":`) {
		t.Fatalf("expected 400 rs_* bindings (~40 KiB plain) to take direct packed JSON path: len=%d", len(raw400))
	}
	var decoded400 AccountEncRing
	if err := json.Unmarshal(raw400, &decoded400); err != nil || len(decoded400.Bindings) != 400 {
		t.Fatalf("round-trip 400 packed rs_* bindings failed: len=%d err=%v", len(decoded400.Bindings), err)
	}

	corruptPayloads := [][]byte{
		{0x00, 0x01, 0x02},                        // < 17 bytes
		append([]byte{0x01}, make([]byte, 20)...), // tag 1 with < 42 bytes
		append([]byte{0x02}, make([]byte, 42)...), // invalid tag > 1
	}
	for i, badRaw := range corruptPayloads {
		badJSON := fmt.Sprintf(`{"packed":%q,"updated_at_ms":1}`, base64.RawStdEncoding.EncodeToString(badRaw))
		var dst AccountEncRing
		if err := json.Unmarshal([]byte(badJSON), &dst); err == nil {
			t.Fatalf("corrupt packed payload #%d unexpectedly succeeded", i)
		}
	}
}
