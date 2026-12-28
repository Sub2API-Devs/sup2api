package simstate

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/kvstore"
)

const (
	// MaxAccountEncBindings caps the per-account encrypted-token FIFO/LRU hash ring (`cli:enc:<acct>`).
	MaxAccountEncBindings = 2048
	// MaxHotAccountEncBindings caps the synchronous 0ms in-memory per-account hot overlay ring.
	MaxHotAccountEncBindings = 256
	maxHotAccountEncAccounts = 4096
)

// AccountEncRing tracks verified OpenAI Fernet 16-byte SHA-256 digests and optional
// authentic 25-byte Flake rs_* item IDs across all threads, subagents, and auxiliary
// helpers belonging to one GPT account (`cli:enc:<acct>`, TTL 7d).
type AccountEncRing struct {
	Bindings    []ReasoningIDBinding `json:"bindings,omitempty"`
	UpdatedAtMs int64                `json:"updated_at_ms,omitempty"`
}

func (r *AccountEncRing) marshalBounded() []byte {
	if b, err := json.Marshal(*r); err == nil {
		return b
	}
	return []byte(`{}`)
}

// MergeObserved extracts all valid Fernet 32-hex digests and optional authentic rs_* IDs
// from items, upserting them into Bindings with tail refresh and 2048-entry FIFO cap.
func (r *AccountEncRing) MergeObserved(items []ReasoningObservedItem, nowMs int64) ([]byte, bool) {
	if !r.applyObserved(items, nowMs, MaxAccountEncBindings) {
		return nil, false
	}
	return r.marshalBounded(), true
}

// MergeBindings upserts pre-hashed (enc_hash, optional rs_* ID) bindings into Bindings
// with tail refresh, 2048-entry FIFO cap, and strictly monotonic UpdatedAtMs.
func (r *AccountEncRing) MergeBindings(bindings []ReasoningIDBinding, nowMs int64) ([]byte, bool) {
	if !r.applyBindings(bindings, nowMs, MaxAccountEncBindings) {
		return nil, false
	}
	return r.marshalBounded(), true
}

func (r *AccountEncRing) applyObserved(items []ReasoningObservedItem, nowMs int64, capLimit int) bool {
	if len(items) == 0 {
		return false
	}
	changed := false
	for _, obs := range items {
		if r.mergeOneObserved(obs, capLimit) {
			changed = true
		}
	}
	if !changed {
		return false
	}
	r.UpdatedAtMs = max(nowMs, r.UpdatedAtMs+1)
	return true
}

func (r *AccountEncRing) applyBindings(bindings []ReasoningIDBinding, nowMs int64, capLimit int) bool {
	if len(bindings) == 0 {
		return false
	}
	changed := false
	for _, b := range bindings {
		if r.upsertBindingWithCap(b.EncHash, b.ItemID, capLimit) {
			changed = true
		}
	}
	if !changed {
		return false
	}
	r.UpdatedAtMs = max(nowMs, r.UpdatedAtMs+1)
	return true
}

func (r *AccountEncRing) mergeOneObserved(obs ReasoningObservedItem, capLimit int) bool {
	rsID := extractObservedReasoningID(obs)
	changed := false
	for _, h := range extractObservedEncHashes(obs) {
		if r.upsertBindingWithCap(h, rsID, capLimit) {
			changed = true
		}
	}
	return changed
}

func (r *AccountEncRing) upsertBindingWithCap(encHash, rsID string, capLimit int) bool {
	h := strings.ToLower(strings.TrimSpace(encHash))
	if !isLowerHex32(h) {
		return false
	}
	normID := ""
	if trimmedID := strings.TrimSpace(rsID); codexprim.IsValidOpenAIReasoningID(trimmedID) {
		normID = trimmedID
	}
	for i := range r.Bindings {
		if r.Bindings[i].EncHash != h {
			continue
		}
		if normID == "" && codexprim.IsValidOpenAIReasoningID(r.Bindings[i].ItemID) {
			normID = r.Bindings[i].ItemID
		}
		if r.Bindings[i].ItemID == normID && i == len(r.Bindings)-1 {
			return false
		}
		copy(r.Bindings[i:], r.Bindings[i+1:])
		r.Bindings[len(r.Bindings)-1] = ReasoningIDBinding{EncHash: h, ItemID: normID}
		return true
	}
	r.Bindings = append(r.Bindings, ReasoningIDBinding{EncHash: h, ItemID: normID})
	if capLimit > 0 && len(r.Bindings) > capLimit {
		r.Bindings = slices.Clone(r.Bindings[len(r.Bindings)-capLimit:])
	}
	return true
}

// EvictEncHashes removes matching Fernet hashes from the account ring.
func (r *AccountEncRing) EvictEncHashes(encHashes []string, nowMs int64) ([]byte, bool) {
	if !r.applyEvict(encHashes, nowMs) {
		return nil, false
	}
	return r.marshalBounded(), true
}

func (r *AccountEncRing) applyEvict(encHashes []string, nowMs int64) bool {
	if len(encHashes) == 0 || len(r.Bindings) == 0 {
		return false
	}
	bad := normalizeEncHashSet(encHashes)
	kept, changed := filterReasoningIDBindings(r.Bindings, bad)
	if !changed {
		return false
	}
	r.Bindings = kept
	r.UpdatedAtMs = max(nowMs, r.UpdatedAtMs+1)
	return true
}

// IDMap returns enc_hash -> genuine OpenAI rs_* ID (or "" for non-reasoning encrypted tokens).
func (r AccountEncRing) IDMap() map[string]string {
	if len(r.Bindings) == 0 {
		return nil
	}
	out := make(map[string]string, len(r.Bindings))
	mergeBindingsIntoIDMap(out, r.Bindings)
	if len(out) == 0 {
		return nil
	}
	return out
}

func hasAnyObservedEncHashes(items []ReasoningObservedItem) bool {
	for _, obs := range items {
		if len(extractObservedEncHashes(obs)) > 0 {
			return true
		}
	}
	return false
}

func hasAnyValidEncBindings(bindings []ReasoningIDBinding) bool {
	for _, b := range bindings {
		if isLowerHex32(strings.ToLower(strings.TrimSpace(b.EncHash))) {
			return true
		}
	}
	return false
}

func (m *Manager) casUpdateAccountEncRing(
	ctx context.Context,
	accountID int64,
	mutate func(r *AccountEncRing, exists bool) (bool, error),
) {
	if ctx == nil {
		ctx = context.Background()
	}
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, KeyAccountEncRing(accountID), TTLAccountEncRing, kvstore.CASOptions[AccountEncRing]{
		BroadcastEvent:  BroadcastEventAccountEncSync,
		BroadcastAcctID: accountID,
		Marshal:         func(r *AccountEncRing) ([]byte, error) { return r.marshalBounded(), nil },
	}, mutate)
}

// RecordAccountEncHashes atomically merges observed Fernet hashes into cli:enc:<acct>.
func (m *Manager) RecordAccountEncHashes(ctx context.Context, accountID int64, items []ReasoningObservedItem, nowMs int64) {
	if accountID <= 0 || !hasAnyObservedEncHashes(items) {
		return
	}
	if nowMs <= 0 {
		nowMs = m.store.NowMs()
	}
	m.casUpdateAccountEncRing(ctx, accountID, func(r *AccountEncRing, _ bool) (bool, error) {
		_, changed := r.MergeObserved(items, nowMs)
		return changed, nil
	})
}

// RecordAccountEncBindings atomically merges pre-hashed Fernet bindings into cli:enc:<acct>.
func (m *Manager) RecordAccountEncBindings(ctx context.Context, accountID int64, bindings []ReasoningIDBinding, nowMs int64) {
	if accountID <= 0 || !hasAnyValidEncBindings(bindings) {
		return
	}
	if nowMs <= 0 {
		nowMs = m.store.NowMs()
	}
	m.casUpdateAccountEncRing(ctx, accountID, func(r *AccountEncRing, _ bool) (bool, error) {
		_, changed := r.MergeBindings(bindings, nowMs)
		return changed, nil
	})
}

// RecordAccountEncBindingsHot synchronously records mid-stream encrypted bindings into the 0ms
// in-memory hot overlay (even on cold L1) and updates L1 if L1 is already warm.
func (m *Manager) RecordAccountEncBindingsHot(accountID int64, bindings []ReasoningIDBinding, nowMs int64) {
	if accountID <= 0 || !hasAnyValidEncBindings(bindings) {
		return
	}
	if nowMs <= 0 {
		nowMs = m.store.NowMs()
	}
	m.mutateHotAccountEnc(accountID, nowMs, func(r *AccountEncRing) {
		r.applyBindings(bindings, nowMs, MaxHotAccountEncBindings)
	})
	m.updateWarmAccountEncL1(accountID, func(r *AccountEncRing) ([]byte, bool) {
		return r.MergeBindings(bindings, nowMs)
	})
}

// RecordAccountEncHashesHot synchronously records turn_done encrypted hashes into the 0ms
// in-memory hot overlay (even on cold L1) and updates L1 if L1 is already warm.
func (m *Manager) RecordAccountEncHashesHot(accountID int64, items []ReasoningObservedItem, nowMs int64) {
	if accountID <= 0 || !hasAnyObservedEncHashes(items) {
		return
	}
	if nowMs <= 0 {
		nowMs = m.store.NowMs()
	}
	m.mutateHotAccountEnc(accountID, nowMs, func(r *AccountEncRing) {
		r.applyObserved(items, nowMs, MaxHotAccountEncBindings)
	})
	m.updateWarmAccountEncL1(accountID, func(r *AccountEncRing) ([]byte, bool) {
		return r.MergeObserved(items, nowMs)
	})
}

func (m *Manager) updateWarmAccountEncL1(accountID int64, mutate func(*AccountEncRing) ([]byte, bool)) {
	k := KeyAccountEncRing(accountID)
	raw, ok := m.store.PeekL1(k)
	if m.store.Host() != nil && m.store.Host().KV() != nil && (!ok || len(raw) == 0) {
		return
	}
	var ring AccountEncRing
	if len(raw) > 0 && json.Unmarshal(raw, &ring) != nil {
		return
	}
	if b, changed := mutate(&ring); changed {
		m.store.PutL1(k, b, TTLAccountEncRing)
	}
}

func (m *Manager) mutateHotAccountEnc(accountID, nowMs int64, fn func(*AccountEncRing)) {
	m.hotEncMu.Lock()
	defer m.hotEncMu.Unlock()
	if m.hotEnc == nil {
		m.hotEnc = make(map[int64]*AccountEncRing)
	}
	ring := m.hotEnc[accountID]
	if ring == nil {
		if len(m.hotEnc) >= maxHotAccountEncAccounts {
			pruneHotAccountEncLocked(m.hotEnc, nowMs)
		}
		ring = &AccountEncRing{}
		m.hotEnc[accountID] = ring
	}
	fn(ring)
}

func pruneHotAccountEncLocked(hot map[int64]*AccountEncRing, nowMs int64) {
	ttlMs := int64(TTLAccountEncRing / time.Millisecond)
	for acct, r := range hot {
		if r == nil || len(r.Bindings) == 0 || (nowMs > 0 && r.UpdatedAtMs > 0 && nowMs-r.UpdatedAtMs >= ttlMs) {
			delete(hot, acct)
		}
	}
	if len(hot) >= maxHotAccountEncAccounts {
		clear(hot)
	}
}

// ClearAccountHotEnc removes accountID's in-memory hot encrypted-hash overlay.
func (m *Manager) ClearAccountHotEnc(accountID int64) {
	if accountID <= 0 {
		return
	}
	m.hotEncMu.Lock()
	delete(m.hotEnc, accountID)
	m.hotEncMu.Unlock()
}

func (m *Manager) evictHotAccountEnc(accountID int64, encHashes []string, nowMs int64) {
	m.hotEncMu.Lock()
	if ring := m.hotEnc[accountID]; ring != nil {
		ring.applyEvict(encHashes, nowMs)
		if len(ring.Bindings) == 0 {
			delete(m.hotEnc, accountID)
		}
	}
	m.hotEncMu.Unlock()
}

func (m *Manager) mergeHotAccountEncIntoMap(accountID int64, dst map[string]string) {
	if accountID <= 0 {
		return
	}
	nowMs := m.store.NowMs()
	ttlMs := int64(TTLAccountEncRing / time.Millisecond)
	m.hotEncMu.RLock()
	if ring := m.hotEnc[accountID]; ring != nil && len(ring.Bindings) > 0 {
		if nowMs <= 0 || ring.UpdatedAtMs <= 0 || nowMs-ring.UpdatedAtMs < ttlMs {
			mergeBindingsIntoIDMap(dst, ring.Bindings)
		}
	}
	m.hotEncMu.RUnlock()
}

// EvictAccountEncHashes removes rectified undecryptable Fernet hashes from hot overlay and cli:enc:<acct>.
func (m *Manager) EvictAccountEncHashes(ctx context.Context, accountID int64, encHashes []string) {
	if accountID <= 0 || len(encHashes) == 0 {
		return
	}
	nowMs := m.store.NowMs()
	m.evictHotAccountEnc(accountID, encHashes, nowMs)
	m.casUpdateAccountEncRing(ctx, accountID, func(r *AccountEncRing, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		_, changed := r.EvictEncHashes(encHashes, nowMs)
		return changed, nil
	})
}
