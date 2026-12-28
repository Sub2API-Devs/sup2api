package simstate

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/kvstore"
)

// BackfillReasoningContext splices missing cached reasoning.encrypted_content items into rawBody
// using pre-scanned missingCalls and missingMsgs targets without re-scanning rawBody ([P1-3]),
// skipping a duplicate GetFresh RPC when backendAlreadyQueried is true.
func (m *Manager) BackfillReasoningContext(
	ctx context.Context,
	rawBody []byte,
	accountID int64,
	logicalThreadID string,
	backendAlreadyQueried bool,
	missingCalls, missingMsgs []string,
) []byte {
	thr := strings.TrimSpace(logicalThreadID)
	if len(rawBody) == 0 || accountID <= 0 || thr == "" || (len(missingCalls) == 0 && len(missingMsgs) == 0) {
		return rawBody
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := KeyReasoningCache(accountID, thr)
	var cache ThreadReasoningCache
	raw, ok := m.store.PeekL1(key)
	if ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &cache)
	}
	if !backendAlreadyQueried && (!ok || !cache.HasTargets(missingCalls, missingMsgs)) &&
		m.store.Host() != nil && m.store.Host().KV() != nil && !m.shuttingDown.Load() && ctx.Err() == nil {
		if freshRaw, okFresh := m.store.GetFresh(ctx, key, TTLReasoningCache); okFresh && len(freshRaw) > 0 {
			cache = ThreadReasoningCache{}
			_ = json.Unmarshal(freshRaw, &cache)
		}
	}
	if len(cache.Entries) == 0 {
		return rawBody
	}
	if patched, changed := cache.ApplyBackfill(rawBody); changed {
		return patched
	}
	return rawBody
}

// MergeReasoningItems atomically merges observed reasoning items into thr:rs:<acct>:<logical>.
func (m *Manager) MergeReasoningItems(ctx context.Context, accountID int64, logicalThreadID string, items []ReasoningObservedItem, nowMs int64) {
	if accountID <= 0 || strings.TrimSpace(logicalThreadID) == "" || len(items) == 0 {
		return
	}
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, KeyReasoningCache(accountID, logicalThreadID), TTLReasoningCache, kvstore.CASOptions[ThreadReasoningCache]{
		BroadcastEvent:  BroadcastEventThreadStateSync,
		BroadcastAcctID: accountID,
		Marshal:         func(c *ThreadReasoningCache) ([]byte, error) { return c.trimAndMarshal(), nil },
	}, func(c *ThreadReasoningCache, _ bool) (bool, error) {
		_, changed := c.MergeObserved(items, nowMs)
		return changed, nil
	})
}

// MergeReasoningItemsL1Fast merges reasoning items into an already-present L1 reasoning cache
// (or creates one in standalone/in-memory mode) synchronously.
func (m *Manager) MergeReasoningItemsL1Fast(accountID int64, logicalThreadID string, items []ReasoningObservedItem, nowMs int64) {
	if accountID <= 0 || strings.TrimSpace(logicalThreadID) == "" || len(items) == 0 {
		return
	}
	k := KeyReasoningCache(accountID, logicalThreadID)
	raw, ok := m.store.PeekL1(k)
	hasKV := m.store.Host() != nil && m.store.Host().KV() != nil
	if hasKV && (!ok || len(raw) == 0) {
		return
	}
	var cache ThreadReasoningCache
	if len(raw) > 0 && json.Unmarshal(raw, &cache) != nil {
		return
	}
	if b, changed := cache.MergeObserved(items, nowMs); changed {
		m.store.PutL1(k, b, TTLReasoningCache)
	}
}

// EvictEncHashes removes all reasoning items and rs_* ID bindings matching encHashes.
func (c *ThreadReasoningCache) EvictEncHashes(encHashes []string, nowMs int64) ([]byte, bool) {
	if len(encHashes) == 0 || (len(c.Entries) == 0 && len(c.IDBindings) == 0) {
		return nil, false
	}
	bad := normalizeEncHashSet(encHashes)
	if len(bad) == 0 {
		return nil, false
	}
	ids, idChanged := filterReasoningIDBindings(c.IDBindings, bad)
	entries, entryChanged := filterReasoningEntries(c.Entries, bad)
	if !idChanged && !entryChanged {
		return nil, false
	}
	c.IDBindings = ids
	c.Entries = entries
	if nowMs > 0 {
		c.UpdatedAtMs = nowMs
	}
	return c.trimAndMarshal(), true
}

func normalizeEncHashSet(encHashes []string) map[string]bool {
	bad := make(map[string]bool, len(encHashes))
	for _, raw := range encHashes {
		if h := strings.ToLower(strings.TrimSpace(raw)); h != "" {
			bad[h] = true
		}
	}
	return bad
}

func filterReasoningIDBindings(bindings []ReasoningIDBinding, bad map[string]bool) ([]ReasoningIDBinding, bool) {
	if len(bindings) == 0 {
		return nil, false
	}
	kept := make([]ReasoningIDBinding, 0, len(bindings))
	changed := false
	for _, b := range bindings {
		if bad[strings.ToLower(strings.TrimSpace(b.EncHash))] {
			changed = true
			continue
		}
		kept = append(kept, b)
	}
	if len(kept) == 0 {
		return nil, changed
	}
	return kept, changed
}

func filterCachedReasoningBatch(items []CachedReasoningItem, bad map[string]bool) ([]CachedReasoningItem, bool) {
	if len(items) == 0 {
		return nil, false
	}
	out := make([]CachedReasoningItem, 0, len(items))
	changed := false
	for _, it := range items {
		if bad[strings.ToLower(strings.TrimSpace(it.EncHash))] {
			changed = true
			continue
		}
		out = append(out, it)
	}
	if len(out) == 0 {
		return nil, changed
	}
	return out, changed
}

func filterReasoningOccurrences(occ [][]CachedReasoningItem, bad map[string]bool) ([][]CachedReasoningItem, bool) {
	if len(occ) == 0 {
		return nil, false
	}
	kept := make([][]CachedReasoningItem, 0, len(occ))
	changed := false
	for _, batch := range occ {
		fb, bc := filterCachedReasoningBatch(batch, bad)
		changed = changed || bc
		if len(fb) > 0 {
			kept = append(kept, fb)
		}
	}
	if len(kept) == 0 {
		return nil, changed
	}
	return kept, changed
}

func filterReasoningEntries(entries []ReasoningBindingEntry, bad map[string]bool) ([]ReasoningBindingEntry, bool) {
	if len(entries) == 0 {
		return nil, false
	}
	kept := make([]ReasoningBindingEntry, 0, len(entries))
	changed := false
	for _, e := range entries {
		var preCh, occCh bool
		e.PreMsg, preCh = filterCachedReasoningBatch(e.PreMsg, bad)
		e.Occurrences, occCh = filterReasoningOccurrences(e.Occurrences, bad)
		changed = changed || preCh || occCh
		if len(e.PreMsg) == 0 && len(e.Occurrences) == 0 {
			changed = true
			continue
		}
		kept = append(kept, e)
	}
	return kept, changed
}

// EvictReasoningEncHashes removes undecryptable enc_hash entries from thr:rs:<acct>:<logical>
// after encrypted_rectify strips them, updating local L1 and broadcasting to cluster peers.
func (m *Manager) EvictReasoningEncHashes(ctx context.Context, accountID int64, logicalThreadID string, encHashes []string) {
	thr := strings.TrimSpace(logicalThreadID)
	if accountID <= 0 || thr == "" || len(encHashes) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	nowMs := m.store.Now().UnixMilli()
	k := KeyReasoningCache(accountID, thr)
	if m.store.Host() == nil || m.store.Host().KV() == nil {
		m.evictReasoningEncHashesL1Only(k, encHashes, nowMs)
		return
	}
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, k, TTLReasoningCache, kvstore.CASOptions[ThreadReasoningCache]{
		BroadcastEvent:   BroadcastEventThreadStateSync,
		BroadcastAcctID:  accountID,
		Marshal:          func(c *ThreadReasoningCache) ([]byte, error) { return c.trimAndMarshal(), nil },
		BroadcastPayload: func(c *ThreadReasoningCache) []byte { return c.trimAndMarshal() },
	}, func(c *ThreadReasoningCache, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		_, changed := c.EvictEncHashes(encHashes, nowMs)
		return changed, nil
	})
}

func (m *Manager) evictReasoningEncHashesL1Only(k string, encHashes []string, nowMs int64) {
	raw, ok := m.store.PeekL1(k)
	if !ok || len(raw) == 0 {
		return
	}
	var cache ThreadReasoningCache
	if json.Unmarshal(raw, &cache) != nil {
		return
	}
	if b, changed := cache.EvictEncHashes(encHashes, nowMs); changed {
		m.store.PutL1AndClearDirty(k, b, TTLReasoningCache)
	}
}
