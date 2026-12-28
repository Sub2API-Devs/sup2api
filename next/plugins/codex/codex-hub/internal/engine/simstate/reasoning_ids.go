package simstate

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/kvstore"
)

const (
	// MaxReasoningIDBindings bounds the lightweight enc_hash -> genuine rs_* ID FIFO ring.
	MaxReasoningIDBindings = 256
	// ReasoningAnchorIDBinding records an enc_hash -> rs_* ID binding without an assistant/call anchor.
	ReasoningAnchorIDBinding = "id_binding"
)

// ReasoningIDBinding pairs a 32-char SHA-256 hex digest of reasoning.encrypted_content
// with the authentic OpenAI server-issued rs_* item ID encrypted inside that token.
type ReasoningIDBinding struct {
	EncHash string `json:"h"`
	ItemID  string `json:"id,omitempty"`
}

func extractObservedReasoningID(obs ReasoningObservedItem) string {
	cand := strings.TrimSpace(obs.ItemID)
	if cand == "" && obs.RawJSON != "" && gjson.Valid(obs.RawJSON) {
		cand = strings.TrimSpace(gjson.Get(obs.RawJSON, "id").Str)
	}
	if !codexprim.IsValidOpenAIReasoningID(cand) {
		return ""
	}
	return cand
}

func isLowerHex32(h string) bool {
	if len(h) != 32 {
		return false
	}
	for i := 0; i < 32; i++ {
		c := h[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func extractObservedEncHashes(obs ReasoningObservedItem) []string {
	var out []string
	if raw := strings.TrimSpace(obs.RawJSON); raw != "" && gjson.Valid(raw) {
		codexprim.CollectItemEncryptedHashes(gjson.Parse(raw), &out)
	}
	if strings.EqualFold(strings.TrimSpace(obs.AnchorKind), ReasoningAnchorIDBinding) {
		if h := strings.ToLower(strings.TrimSpace(obs.Anchor)); isLowerHex32(h) && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

func (c *ThreadReasoningCache) upsertIDBinding(encHash, itemID string) bool {
	if encHash == "" {
		return false
	}
	normID := sanitizeObservedBindingItemID(itemID)
	for i := range c.IDBindings {
		if c.IDBindings[i].EncHash != encHash {
			continue
		}
		if codexprim.IsValidOpenAIReasoningID(c.IDBindings[i].ItemID) && !codexprim.IsValidOpenAIReasoningID(normID) {
			normID = c.IDBindings[i].ItemID
		}
		if c.IDBindings[i].ItemID == normID && i == len(c.IDBindings)-1 {
			return false
		}
		c.IDBindings[i].ItemID = normID
		entry := c.IDBindings[i]
		c.IDBindings = append(append(c.IDBindings[:i], c.IDBindings[i+1:]...), entry)
		return true
	}
	c.IDBindings = append(c.IDBindings, ReasoningIDBinding{EncHash: encHash, ItemID: normID})
	if len(c.IDBindings) > MaxReasoningIDBindings {
		c.IDBindings = slices.Clone(c.IDBindings[len(c.IDBindings)-MaxReasoningIDBindings:])
	}
	return true
}

func sanitizeObservedBindingItemID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if codexprim.IsValidOpenAIReasoningID(trimmed) {
		return trimmed
	}
	if trimmed != "" && len(trimmed) <= 64 {
		return trimmed
	}
	return "1"
}

// KnownEncryptedHashes returns the set of all verified encrypted token digests
// observed on this account's thread across reasoning and non-reasoning items.
func (c ThreadReasoningCache) KnownEncryptedHashes() map[string]bool {
	idMap := c.IDMap()
	if len(idMap) == 0 {
		return nil
	}
	out := make(map[string]bool, len(idMap))
	for h := range idMap {
		out[h] = true
	}
	return out
}

func mergeBindingsIntoIDMap(dst map[string]string, bindings []ReasoningIDBinding) {
	for _, b := range bindings {
		if !isLowerHex32(b.EncHash) {
			continue
		}
		if codexprim.IsValidOpenAIReasoningID(b.ItemID) {
			dst[b.EncHash] = b.ItemID
		} else if _, exists := dst[b.EncHash]; !exists {
			dst[b.EncHash] = ""
		}
	}
}

// IDMap returns the verified enc_hash -> genuine OpenAI rs_* item ID table
// for all encrypted items observed on this account's thread (value is "" when
// the item has no outer 50-hex Flake rs_* ID, such as compaction or tool args).
func (c ThreadReasoningCache) IDMap() map[string]string {
	if len(c.Entries) == 0 && len(c.IDBindings) == 0 {
		return nil
	}
	out := make(map[string]string, len(c.IDBindings)+len(c.Entries))
	for _, e := range c.Entries {
		seedReasoningEntryHashes(out, e)
	}
	mergeBindingsIntoIDMap(out, c.IDBindings)
	if len(out) == 0 {
		return nil
	}
	return out
}

func seedCachedBatchHashes(out map[string]string, batch []CachedReasoningItem) {
	for _, it := range batch {
		if _, exists := out[it.EncHash]; it.EncHash != "" && !exists {
			out[it.EncHash] = ""
		}
	}
}

func seedReasoningEntryHashes(out map[string]string, e ReasoningBindingEntry) {
	seedCachedBatchHashes(out, e.PreMsg)
	for _, batch := range e.Occurrences {
		seedCachedBatchHashes(out, batch)
	}
}

// ReasoningIDMapL1 returns the current merged in-memory hot overlay + L1 cli:enc:<acct> +
// L1 thr:rs:<acct>:<logical> verified enc_hash -> rs_* ID map.
func (m *Manager) ReasoningIDMapL1(accountID int64, logicalThreadID string) map[string]string {
	if accountID <= 0 {
		return nil
	}
	rawAcct, _ := m.store.PeekL1(KeyAccountEncRing(accountID))
	var rawThread []byte
	if thr := strings.TrimSpace(logicalThreadID); thr != "" {
		rawThread, _ = m.store.PeekL1(KeyReasoningCache(accountID, thr))
	}
	out := m.decodeMergedReasoningIDMap(accountID, rawAcct, rawThread)
	if len(out) == 0 {
		return nil
	}
	return out
}

func (m *Manager) resolveTurnReasoningIDs(
	ctx context.Context,
	accountID int64,
	kReasoning string,
	prefetchedRaw []byte,
	kAcctEnc string,
	prefetchedAcctEnc []byte,
	presentEncHashes []string,
) (map[string]string, bool) {
	if accountID <= 0 {
		return map[string]string{}, true
	}
	rawAcct := prefetchedAcctEnc
	if len(rawAcct) == 0 {
		rawAcct, _ = m.store.PeekL1(KeyAccountEncRing(accountID))
	}
	idMap := m.decodeMergedReasoningIDMap(accountID, rawAcct, prefetchedRaw)
	if len(presentEncHashes) > 0 && missingAnyReasoningID(idMap, presentEncHashes) && m.canQueryKV(ctx) {
		rawAcct, prefetchedRaw = m.refreshMissingReasoningCaches(ctx, accountID, kAcctEnc, rawAcct, kReasoning, prefetchedRaw)
		idMap = m.decodeMergedReasoningIDMap(accountID, rawAcct, prefetchedRaw)
	}
	return idMap, true
}

func (m *Manager) canQueryKV(ctx context.Context) bool {
	return m.store.Host() != nil && m.store.Host().KV() != nil && !m.shuttingDown.Load() && (ctx == nil || ctx.Err() == nil)
}

func (m *Manager) refreshMissingReasoningCaches(
	ctx context.Context,
	accountID int64,
	kAcctEnc string,
	_ []byte,
	kReasoning string,
	curThread []byte,
) ([]byte, []byte) {
	effAcct := cmp.Or(kAcctEnc, KeyAccountEncRing(accountID))
	keys := []string{effAcct}
	ttls := map[string]time.Duration{effAcct: TTLAccountEncRing}
	ages := map[string]time.Duration{effAcct: kvstore.AlwaysRevalidate}
	if kReasoning != "" && len(curThread) > 0 {
		keys = append(keys, kReasoning)
		ttls[kReasoning] = TTLReasoningCache
		ages[kReasoning] = kvstore.AlwaysRevalidate
	}
	fresh := m.store.GetManyWithSoftMaxAge(ctx, keys, ttls, ages)
	if kReasoning != "" && len(curThread) > 0 {
		curThread = fresh[kReasoning]
	}
	return fresh[effAcct], curThread
}

func (m *Manager) decodeMergedReasoningIDMap(accountID int64, rawAcct, rawThread []byte) map[string]string {
	out := make(map[string]string)
	if len(rawThread) > 0 {
		var cache ThreadReasoningCache
		if json.Unmarshal(rawThread, &cache) == nil {
			for _, e := range cache.Entries {
				seedReasoningEntryHashes(out, e)
			}
			mergeBindingsIntoIDMap(out, cache.IDBindings)
		}
	}
	if len(rawAcct) > 0 {
		var ring AccountEncRing
		if json.Unmarshal(rawAcct, &ring) == nil {
			mergeBindingsIntoIDMap(out, ring.Bindings)
		}
	}
	m.mergeHotAccountEncIntoMap(accountID, out)
	return out
}

func missingAnyReasoningID(idMap map[string]string, hashes []string) bool {
	for _, h := range hashes {
		if h == "" {
			continue
		}
		if _, ok := idMap[h]; !ok {
			return true
		}
	}
	return false
}
