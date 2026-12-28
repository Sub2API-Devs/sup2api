package simstate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/kvstore"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type ttlClockKV struct {
	pluginsdk.KV
	now   func() time.Time
	mu    sync.Mutex
	expMs map[string]int64
}

func (k *ttlClockKV) nsKey(ns, key string) string { return ns + "\x00" + key }

func (k *ttlClockKV) isExpiredLocked(ns, key string) bool {
	exp, ok := k.expMs[k.nsKey(ns, key)]
	return ok && exp > 0 && k.now().UnixMilli() >= exp
}

func (k *ttlClockKV) recordTTLLocked(ns, key string, ttl time.Duration) {
	if ttl > 0 {
		k.expMs[k.nsKey(ns, key)] = k.now().Add(ttl).UnixMilli()
	} else {
		delete(k.expMs, k.nsKey(ns, key))
	}
}

func (k *ttlClockKV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	k.mu.Lock()
	expired := k.isExpiredLocked(ns, key)
	if expired {
		delete(k.expMs, k.nsKey(ns, key))
	}
	k.mu.Unlock()
	if expired {
		_ = k.KV.Delete(ctx, ns, key)
		return nil, false, nil
	}
	return k.KV.Get(ctx, ns, key)
}

func (k *ttlClockKV) GetMany(ctx context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	out := make([]pluginsdk.KVValue, len(keys))
	for i, key := range keys {
		val, found, err := k.Get(ctx, ns, key)
		if err != nil {
			return nil, err
		}
		out[i] = pluginsdk.KVValue{Value: val, Found: found}
	}
	return out, nil
}

func (k *ttlClockKV) Set(ctx context.Context, ns, key string, val []byte, ttl time.Duration) error {
	k.mu.Lock()
	k.recordTTLLocked(ns, key, ttl)
	k.mu.Unlock()
	return k.KV.Set(ctx, ns, key, val, ttl)
}

func (k *ttlClockKV) Delete(ctx context.Context, ns, key string) error {
	k.mu.Lock()
	delete(k.expMs, k.nsKey(ns, key))
	k.mu.Unlock()
	return k.KV.Delete(ctx, ns, key)
}

func (k *ttlClockKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	k.mu.Lock()
	if k.isExpiredLocked(ns, key) {
		delete(k.expMs, k.nsKey(ns, key))
		_ = k.KV.Delete(ctx, ns, key)
	}
	res, err := pluginsdk.KVCompareAndSwap(ctx, k.KV, ns, key, req)
	if err == nil && res.Swapped {
		if req.Delete {
			delete(k.expMs, k.nsKey(ns, key))
		} else {
			k.recordTTLLocked(ns, key, req.TTL)
		}
	}
	k.mu.Unlock()
	return res, err
}

type ttlClockHost struct {
	pluginsdk.Host
	kv *ttlClockKV
}

func (h *ttlClockHost) KV() pluginsdk.KV { return h.kv }

func TestAccountEncRingCrossThreadSubagentIsolationAndEviction(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	_, baseHost := newTestHost(t)
	ckv := &countingGetManyKV{KV: baseHost.KV()}
	hostA := &countingHost{Host: baseHost, kv: ckv}

	mgrA := NewManager(Config{Host: hostA, Clock: func() time.Time { return curNow }, NodeID: "node-a"})
	mgrB := NewManager(Config{Host: baseHost, Clock: func() time.Time { return curNow }, NodeID: "node-b"})
	defer func() {
		_ = mgrA.Shutdown(ctx)
		_ = mgrB.Shutdown(ctx)
	}()

	const acctA int64 = 1001
	const acctB int64 = 2002

	agentMsgFernet := "gAAAAABnSUBAGENT_MSG_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLM"
	compactionFernet := "gAAAAABnAUX_COMPACT_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	reasoningFernet := "gAAAAABnSUBAGENT_RS_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	validRS := "rs_0e88285508d70202016b0fb8740000000000000000000001aa"

	hAgentMsg := codexprim.ShortSHA256Hex(agentMsgFernet, 16)
	hCompact := codexprim.ShortSHA256Hex(compactionFernet, 16)
	hReasoning := codexprim.ShortSHA256Hex(reasoningFernet, 16)

	// 0-Fernet observation must be a strict no-op (zero KV reads/writes).
	ckv.resetFetched()
	mgrA.RecordAccountEncHashes(ctx, acctA, []ReasoningObservedItem{
		{AnchorKind: ReasoningAnchorMsgHash, Anchor: "no_enc", RawJSON: `{"type":"message","content":[{"type":"output_text","text":"hi"}]}`},
	}, curNow.UnixMilli())
	if len(ckv.snapshotFetched()) != 0 {
		t.Fatalf("expected 0 KV calls when items contain 0 valid Fernet tokens, got %v", ckv.snapshotFetched())
	}

	// Subagent thread_A on Node A produces agent_message + reasoning tokens on acctA,
	// and an isAux turn produces a compaction token on acctA (without touching parent thread_B's thr:rs!).
	mgrA.RecordAccountEncHashes(ctx, acctA, []ReasoningObservedItem{
		{
			AnchorKind: ReasoningAnchorIDBinding,
			ItemID:     "amsg_subagent_1",
			RawJSON:    fmt.Sprintf(`{"id":"amsg_subagent_1","type":"agent_message","content":[{"type":"output_text","text":"done"},{"type":"encrypted_content","encrypted_content":%q}]}`, agentMsgFernet),
		},
		{
			AnchorKind: ReasoningAnchorCallDirect,
			Anchor:     "call_sub_1",
			ItemID:     validRS,
			RawJSON:    fmt.Sprintf(`{"id":%q,"type":"reasoning","summary":[],"encrypted_content":%q}`, validRS, reasoningFernet),
		},
	}, curNow.UnixMilli())
	mgrA.RecordAccountEncHashes(ctx, acctA, []ReasoningObservedItem{
		{
			AnchorKind: ReasoningAnchorIDBinding,
			ItemID:     "cmp_aux_1",
			RawJSON:    fmt.Sprintf(`{"id":"cmp_aux_1","type":"compaction","encrypted_content":%q}`, compactionFernet),
		},
	}, curNow.UnixMilli()+10)

	// Verify compact JSON omits "id" when ItemID == "".
	rawRing, found, err := baseHost.KV().Get(ctx, Namespace, KeyAccountEncRing(acctA))
	if err != nil || !found {
		t.Fatalf("expected cli:enc:%d in Valkey: found=%v err=%v", acctA, found, err)
	}
	if strings.Contains(string(rawRing), `"id":""`) || strings.Contains(string(rawRing), `"id":"1"`) || strings.Contains(string(rawRing), "amsg_subagent_1") {
		t.Fatalf("AccountEncRing must omit non-rs_* ItemIDs from JSON, got %s", rawRing)
	}

	// Requests without PresentReasoningEncHashes must NOT prefetch cli:enc:<acct> from KV.
	ckv.resetFetched()
	if _, err := mgrA.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctA, LogicalThreadID: "thread_no_enc",
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()),
	}); err != nil {
		t.Fatalf("PrepareTurnState no enc: %v", err)
	}
	if slices.Contains(ckv.snapshotFetched(), KeyAccountEncRing(acctA)) {
		t.Fatalf("cli:enc:%d must not be prefetched when PresentReasoningEncHashes is empty: %v", acctA, ckv.snapshotFetched())
	}

	// Parent thread_B on peer Node B (cold L1 for thread_B, zero thr:rs entry for thread_B!)
	// embeds subagent thread_A's agent_message, aux compaction, and reasoning tokens.
	outParentB, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctA,
		LogicalThreadID:       "parent_thread_B",
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli() + 20),
		PrepareTurnContext: PrepareTurnContext{
			PresentReasoningEncHashes: []string{hAgentMsg, hCompact, hReasoning},
		},
	})
	if err != nil {
		t.Fatalf("parent_thread_B PrepareTurnState: %v", err)
	}
	for _, h := range []string{hAgentMsg, hCompact} {
		val, ok := outParentB.ReasoningIDsByEncHash[h]
		if !ok || val != "" {
			t.Fatalf("parent_thread_B missing non-rs hash %s: ok=%v val=%q", h, ok, val)
		}
	}
	if outParentB.ReasoningIDsByEncHash[hReasoning] != validRS {
		t.Fatalf("parent_thread_B rs_* ID = %q, want %q", outParentB.ReasoningIDsByEncHash[hReasoning], validRS)
	}

	// Immediate cross-worker freshness: Node A writes a brand-new subagent hash 5ms later
	// (while Node B's L1 entry for cli:enc:1001 is <20s old and no Pub/Sub broadcast was relayed).
	lateSubFernet := "gAAAAABnLATE_SUBAGENT_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKL"
	hLateSub := codexprim.ShortSHA256Hex(lateSubFernet, 16)
	mgrA.RecordAccountEncHashes(ctx, acctA, []ReasoningObservedItem{
		{
			AnchorKind: ReasoningAnchorIDBinding,
			RawJSON:    fmt.Sprintf(`{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":%q}]}`, lateSubFernet),
		},
	}, curNow.UnixMilli()+25)

	outLateB, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctA,
		LogicalThreadID:       "parent_thread_B",
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli() + 30),
		PrepareTurnContext: PrepareTurnContext{
			PresentReasoningEncHashes: []string{hAgentMsg, hLateSub},
		},
	})
	if err != nil {
		t.Fatalf("parent_thread_B late subagent PrepareTurnState: %v", err)
	}
	if _, ok := outLateB.ReasoningIDsByEncHash[hLateSub]; !ok {
		t.Fatalf("expected missingAnyReasoningID fresh fallback to resolve just-completed subagent hash %s", hLateSub)
	}

	// Different account acctB MUST NOT trust acctA's encrypted hashes!
	outOtherAcct, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctB,
		LogicalThreadID:       "parent_thread_B",
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli() + 40),
		PrepareTurnContext: PrepareTurnContext{
			PresentReasoningEncHashes: []string{hAgentMsg, hCompact, hReasoning, hLateSub},
		},
	})
	if err != nil {
		t.Fatalf("acctB PrepareTurnState: %v", err)
	}
	if len(outOtherAcct.ReasoningIDsByEncHash) != 0 {
		t.Fatalf("cross-account leak: acctB trusted acctA hashes: %+v", outOtherAcct.ReasoningIDsByEncHash)
	}

	// EvictAccountEncHashes removes rectified bad hashes and syncs via BroadcastEventAccountEncSync.
	mgrA.EvictAccountEncHashes(ctx, acctA, []string{hAgentMsg, hReasoning})
	rawAfterEvict, _, _ := baseHost.KV().Get(ctx, Namespace, KeyAccountEncRing(acctA))
	bmsg, _ := json.Marshal(kvstore.BroadcastMsg{
		Event:      BroadcastEventAccountEncSync,
		AccountID:  acctA,
		Key:        KeyAccountEncRing(acctA),
		TTLSeconds: int64(TTLAccountEncRing / time.Second),
		Value:      rawAfterEvict,
	})
	if _, accepted, berr := mgrB.Store().HandleBroadcast(BroadcastTopic, bmsg); berr != nil || !accepted {
		t.Fatalf("HandleBroadcast AccountEncSync: accepted=%v err=%v", accepted, berr)
	}
	// Stale broadcast with older updated_at_ms must be rejected by AcceptBroadcast.
	staleMsg, _ := json.Marshal(kvstore.BroadcastMsg{
		Event:      BroadcastEventAccountEncSync,
		AccountID:  acctA,
		Key:        KeyAccountEncRing(acctA),
		TTLSeconds: int64(TTLAccountEncRing / time.Second),
		Value:      json.RawMessage(`{"updated_at_ms":1}`),
	})
	if _, accepted, _ := mgrB.Store().HandleBroadcast(BroadcastTopic, staleMsg); accepted {
		t.Fatal("expected AcceptBroadcast to reject stale cli:enc broadcast with older updated_at_ms")
	}

	outAfterEvict, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctA,
		LogicalThreadID:       "parent_thread_B",
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli() + 50),
		PrepareTurnContext: PrepareTurnContext{
			PresentReasoningEncHashes: []string{hCompact},
		},
	})
	if err != nil {
		t.Fatalf("PrepareTurnState after evict: %v", err)
	}
	if _, hasEvictedMsg := outAfterEvict.ReasoningIDsByEncHash[hAgentMsg]; hasEvictedMsg {
		t.Fatal("evicted hAgentMsg still present in PrepareOutput")
	}
	if _, hasEvictedRS := outAfterEvict.ReasoningIDsByEncHash[hReasoning]; hasEvictedRS {
		t.Fatal("evicted hReasoning still present in PrepareOutput")
	}
	if _, hasKept := outAfterEvict.ReasoningIDsByEncHash[hCompact]; !hasKept {
		t.Fatal("non-evicted hCompact missing after EvictAccountEncHashes")
	}
}

func TestAccountEncRingCapacity2048And7DayPersistenceBeyond2hThreadCache(t *testing.T) {
	if MaxAccountEncBindings != 2048 || TTLAccountEncRing != 7*24*time.Hour {
		t.Fatalf("unexpected AccountEncRing constants: max=%d ttl=%v", MaxAccountEncBindings, TTLAccountEncRing)
	}
	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	_, baseHost := newTestHost(t)
	tkv := &ttlClockKV{KV: baseHost.KV(), now: func() time.Time { return curNow }, expMs: make(map[string]int64)}
	host := &ttlClockHost{Host: baseHost, kv: tkv}

	mgrA := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-cap-a"})
	mgrB := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-cap-b"})
	defer func() {
		_ = mgrA.Shutdown(ctx)
		_ = mgrB.Shutdown(ctx)
	}()

	const acctID int64 = 3030
	const totalInserted = 2100
	allHashes := make([]string, totalInserted)
	batch := make([]ReasoningObservedItem, 0, totalInserted)
	for i := range totalInserted {
		enc := fmt.Sprintf("gAAAAABnRING_CAP_%04d_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKL", i)
		rsID := fmt.Sprintf("rs_0e88285508d70202016b0fb874%024x", i+1)
		allHashes[i] = codexprim.ShortSHA256Hex(enc, 16)
		// First insert index 52 without rs_* ID so we also verify non-rs_* -> rs_* upgrade & tail refresh!
		if i == 52 {
			batch = append(batch, ReasoningObservedItem{
				AnchorKind: ReasoningAnchorIDBinding,
				RawJSON:    fmt.Sprintf(`{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":%q}]}`, enc),
			})
			continue
		}
		batch = append(batch, ReasoningObservedItem{
			AnchorKind: ReasoningAnchorCallDirect,
			Anchor:     fmt.Sprintf("call_cap_%04d", i),
			ItemID:     rsID,
			RawJSON:    fmt.Sprintf(`{"id":%q,"type":"reasoning","summary":[],"encrypted_content":%q}`, rsID, enc),
		})
	}
	mgrA.RecordAccountEncHashes(ctx, acctID, batch[:MaxAccountEncBindings], curNow.UnixMilli())

	// Refresh index 0 (moving it to tail) and upgrade index 52 with a valid rs_* ID before inserting 52 more items!
	upgradedRS52 := fmt.Sprintf("rs_0e88285508d70202016b0fb874%024x", 0x525252)
	mgrA.RecordAccountEncHashes(ctx, acctID, []ReasoningObservedItem{
		{AnchorKind: ReasoningAnchorIDBinding, Anchor: allHashes[0]},
		{AnchorKind: ReasoningAnchorIDBinding, Anchor: allHashes[52], ItemID: upgradedRS52},
	}, curNow.UnixMilli()+10)
	// Insert remaining 52 items (indices 2048..2099): oldest unrefreshed items 1..51 and 53 must be evicted FIFO (52 total)!
	mgrA.RecordAccountEncHashes(ctx, acctID, batch[MaxAccountEncBindings:], curNow.UnixMilli()+20)

	rawVal, found, err := host.KV().Get(ctx, Namespace, KeyAccountEncRing(acctID))
	if err != nil || !found {
		t.Fatalf("cli:enc:%d missing after 2100 inserts: found=%v err=%v", acctID, found, err)
	}
	if len(rawVal) > kvstore.MaxSafeKVValueBytes {
		t.Fatalf("serialized AccountEncRing (%d bytes) exceeded MaxSafeKVValueBytes (%d)", len(rawVal), kvstore.MaxSafeKVValueBytes)
	}
	var decoded AccountEncRing
	if err := json.Unmarshal(rawVal, &decoded); err != nil {
		t.Fatalf("Unmarshal packed 2048 AccountEncRing: %v", err)
	}
	if len(decoded.Bindings) != MaxAccountEncBindings {
		t.Fatalf("len(Bindings) = %d, want %d", len(decoded.Bindings), MaxAccountEncBindings)
	}

	// Also seed thr:rs:<acct>:thr-short (TTL 2h) with a thread-only token AND index 2099.
	mgrA.MergeReasoningItems(ctx, acctID, "thr-short", batch[totalInserted-1:], curNow.UnixMilli()+20)

	// Advance clock by 3 hours: thr:rs (TTL 2h) MUST expire in Valkey & L1, while cli:enc (TTL 7d) MUST survive!
	curNow = curNow.Add(3 * time.Hour)
	if _, thrFound, _ := host.KV().Get(ctx, Namespace, KeyReasoningCache(acctID, "thr-short")); thrFound {
		t.Fatal("expected thr:rs (TTL 2h) to be expired at +3h")
	}

	out3h, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       "thr-short",
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli()),
		PrepareTurnContext: PrepareTurnContext{
			PresentReasoningEncHashes: []string{allHashes[0], allHashes[52], allHashes[totalInserted-1]},
		},
	})
	if err != nil {
		t.Fatalf("PrepareTurnState at +3h: %v", err)
	}
	// Evicted oldest FIFO items (1..51, 53) must be absent; refreshed [0], upgraded [52], and newest [2099] must survive!
	for _, evictedIdx := range []int{1, 51, 53} {
		if _, ok := out3h.ReasoningIDsByEncHash[allHashes[evictedIdx]]; ok {
			t.Fatalf("expected FIFO-evicted hash[%d] to be absent from 2048 ring", evictedIdx)
		}
	}
	if _, ok := out3h.ReasoningIDsByEncHash[allHashes[0]]; !ok {
		t.Fatal("tail-refreshed hash[0] was wrongly evicted")
	}
	if out3h.ReasoningIDsByEncHash[allHashes[52]] != upgradedRS52 {
		t.Fatalf("upgraded hash[52] rs_* ID = %q, want %q", out3h.ReasoningIDsByEncHash[allHashes[52]], upgradedRS52)
	}
	wantLastRS := fmt.Sprintf("rs_0e88285508d70202016b0fb874%024x", totalInserted)
	if out3h.ReasoningIDsByEncHash[allHashes[totalInserted-1]] != wantLastRS {
		t.Fatalf("hash[2099] survived +3h thr:rs expiry with rs=%q, want %q",
			out3h.ReasoningIDsByEncHash[allHashes[totalInserted-1]], wantLastRS)
	}

	// Advance clock past 7 days (+7d + 1h from last write): cli:enc:<acct> expires cleanly.
	curNow = curNow.Add(7 * 24 * time.Hour)
	outExpired, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       "thr-short",
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli()),
		PrepareTurnContext: PrepareTurnContext{
			PresentReasoningEncHashes: []string{allHashes[totalInserted-1]},
		},
	})
	if err != nil {
		t.Fatalf("PrepareTurnState at >7d: %v", err)
	}
	if len(outExpired.ReasoningIDsByEncHash) != 0 {
		t.Fatalf("expected cli:enc:%d to expire after 7d TTL, got %+v", acctID, outExpired.ReasoningIDsByEncHash)
	}
}
