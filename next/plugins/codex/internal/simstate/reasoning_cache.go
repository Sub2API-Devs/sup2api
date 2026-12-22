package simstate

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

const (
	MaxReasoningCacheEntries     = 24
	MaxReasoningCacheBytes       = 56 * 1024
	maxReasoningSummaryKeepBytes = 8 * 1024

	ReasoningAnchorMsgHash         = "msg_hash"
	ReasoningAnchorCallDirect      = "call_direct"
	ReasoningAnchorCallPreFallback = "call_pre_msg_fallback"
)

// ReasoningObservedItem binds a sanitized reasoning item to an assistant message hash or tool call_id.
type ReasoningObservedItem struct {
	AnchorKind string `json:"anchor_kind"`
	Anchor     string `json:"anchor"`
	RawJSON    string `json:"raw_json"`
	ItemID     string `json:"item_id,omitempty"`
}

// UnmarshalJSON accepts raw_json encoded either as a JSON string or as an inline JSON object.
func (r *ReasoningObservedItem) UnmarshalJSON(data []byte) error {
	var wire struct {
		AnchorKind string          `json:"anchor_kind"`
		Anchor     string          `json:"anchor"`
		RawJSON    json.RawMessage `json:"raw_json"`
		ItemID     string          `json:"item_id"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	r.AnchorKind = strings.TrimSpace(wire.AnchorKind)
	r.Anchor = strings.TrimSpace(wire.Anchor)
	r.ItemID = strings.TrimSpace(wire.ItemID)
	trimmed := bytes.TrimSpace(wire.RawJSON)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		r.RawJSON = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		r.RawJSON = strings.TrimSpace(s)
		return nil
	}
	var compact bytes.Buffer
	if json.Compact(&compact, trimmed) == nil {
		r.RawJSON = compact.String()
	} else {
		r.RawJSON = string(trimmed)
	}
	return nil
}

// CachedReasoningItem holds one sanitized reasoning item (without outer rs_* id)
// and the 16-byte SHA-256 hex digest of its encrypted_content.
type CachedReasoningItem struct {
	EncHash string          `json:"enc_hash"`
	Item    json.RawMessage `json:"item"`
}

// ReasoningBindingEntry is one FIFO entry in ThreadReasoningCache.
// Legacy Direct field is completely removed (AGENTS.md Rule #2):
//   - "msg_hash": Occurrences holds ordered per-step reasoning batches;
//   - "call_id": PreMsg holds pre-message fallback items and Occurrences[0] holds call_direct items.
type ReasoningBindingEntry struct {
	AnchorKind  string                  `json:"kind"`
	Anchor      string                  `json:"anchor"`
	PreMsg      []CachedReasoningItem   `json:"pre_msg,omitempty"`
	Occurrences [][]CachedReasoningItem `json:"occurrences,omitempty"`
}

func (e ReasoningBindingEntry) callDirectItems() []CachedReasoningItem {
	if len(e.Occurrences) == 0 {
		return nil
	}
	return e.Occurrences[0]
}

// ThreadReasoningCache stores up to 24 (<= 56 KiB) reasoning bindings at thr:rs:<acct>:<logical>.
type ThreadReasoningCache struct {
	Entries     []ReasoningBindingEntry `json:"entries"`
	IDBindings  []ReasoningIDBinding    `json:"id_bindings,omitempty"`
	UpdatedAtMs int64                   `json:"updated_at_ms"`
}

// Clone returns a deep copy of ThreadReasoningCache.
func (c ThreadReasoningCache) Clone() ThreadReasoningCache {
	if len(c.Entries) == 0 && len(c.IDBindings) == 0 {
		return ThreadReasoningCache{UpdatedAtMs: c.UpdatedAtMs}
	}
	b, err := json.Marshal(c)
	if err != nil {
		return ThreadReasoningCache{UpdatedAtMs: c.UpdatedAtMs}
	}
	var cp ThreadReasoningCache
	_ = json.Unmarshal(b, &cp)
	return cp
}

// AssistantMessageHash computes the 32-char hex anchor of an assistant message's trimmed text/refusal.
func AssistantMessageHash(rawItem []byte) (string, bool) {
	return codexprim.AssistantMessageHash(rawItem)
}

// SanitizeReasoningItemJSON validates a raw reasoning JSON item, strips any outer "id" ("rs_*"),
// strips non-empty "summary" to [] when item exceeds 8 KiB, and returns a CachedReasoningItem.
func SanitizeReasoningItemJSON(rawJSON string) (CachedReasoningItem, bool) {
	raw := strings.TrimSpace(rawJSON)
	if raw == "" || !gjson.Valid(raw) {
		return CachedReasoningItem{}, false
	}
	parsed := gjson.Parse(raw)
	enc := strings.TrimSpace(parsed.Get("encrypted_content").Str)
	if !codexprim.IsValidOpenAIFernet(enc) {
		return CachedReasoningItem{}, false
	}
	summaryRaw := json.RawMessage(`[]`)
	hasSummary := false
	if sum := parsed.Get("summary"); sum.IsArray() && len(sum.Array()) > 0 {
		hasSummary = true
		if len(raw) <= maxReasoningSummaryKeepBytes {
			summaryRaw = json.RawMessage(sum.Raw)
		}
	}
	type cleanItem struct {
		Type             string          `json:"type"`
		Summary          json.RawMessage `json:"summary"`
		EncryptedContent string          `json:"encrypted_content"`
	}
	clean, err := json.Marshal(cleanItem{Type: "reasoning", Summary: summaryRaw, EncryptedContent: enc})
	if err != nil {
		return CachedReasoningItem{}, false
	}
	if len(clean) > maxReasoningSummaryKeepBytes && hasSummary && !bytes.Equal(summaryRaw, []byte(`[]`)) {
		clean, err = json.Marshal(cleanItem{Type: "reasoning", Summary: json.RawMessage(`[]`), EncryptedContent: enc})
		if err != nil {
			return CachedReasoningItem{}, false
		}
	}
	return CachedReasoningItem{
		EncHash: codexprim.ShortSHA256Hex(enc, 16),
		Item:    clean,
	}, true
}

// MergeObserved appends new reasoning items into ThreadReasoningCache enforcing <= 24 entries and <= 56 KiB.
func (c *ThreadReasoningCache) MergeObserved(items []ReasoningObservedItem, nowMs int64) ([]byte, bool) {
	if len(items) == 0 {
		return nil, false
	}
	changed := false
	var msgBatchOrder []string
	msgBatchesByAnchor := make(map[string][]CachedReasoningItem)

	for _, obs := range items {
		kind := normalizeReasoningAnchorKind(obs.AnchorKind)
		candID := extractObservedReasoningID(obs)
		if kind == ReasoningAnchorIDBinding {
			if c.upsertIDBinding(extractObservedEncHash(obs), candID) {
				changed = true
			}
			continue
		}
		anchor := strings.TrimSpace(obs.Anchor)
		clean, ok := SanitizeReasoningItemJSON(obs.RawJSON)
		if !ok {
			continue
		}
		if c.upsertIDBinding(clean.EncHash, candID) {
			changed = true
		}
		if anchor == "" {
			continue
		}
		switch kind {
		case ReasoningAnchorMsgHash:
			if _, seen := msgBatchesByAnchor[anchor]; !seen {
				msgBatchOrder = append(msgBatchOrder, anchor)
			}
			msgBatchesByAnchor[anchor] = appendUniqueReasoning(msgBatchesByAnchor[anchor], []CachedReasoningItem{clean})
		case ReasoningAnchorCallPreFallback:
			pre := []CachedReasoningItem{clean}
			if !singleEntryExceedsLimit("call_id", anchor, pre, nil, nowMs) && c.upsertCallEntryBounded(anchor, pre, nil, nowMs) {
				changed = true
			}
		case ReasoningAnchorCallDirect:
			occ := [][]CachedReasoningItem{{clean}}
			if !singleEntryExceedsLimit("call_id", anchor, nil, occ, nowMs) && c.upsertCallEntryBounded(anchor, nil, []CachedReasoningItem{clean}, nowMs) {
				changed = true
			}
		}
	}
	for _, anchor := range msgBatchOrder {
		if batch := msgBatchesByAnchor[anchor]; len(batch) > 0 && c.upsertMsgBatchBounded(anchor, batch, nowMs) {
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	c.UpdatedAtMs = nowMs
	return c.trimAndMarshal(), true
}

func singleEntryExceedsLimit(kind, anchor string, preMsg []CachedReasoningItem, occurrences [][]CachedReasoningItem, nowMs int64) bool {
	probe := ThreadReasoningCache{
		Entries:     []ReasoningBindingEntry{{AnchorKind: kind, Anchor: anchor, PreMsg: preMsg, Occurrences: occurrences}},
		UpdatedAtMs: nowMs,
	}
	b, err := json.Marshal(probe)
	return err != nil || len(b) > MaxReasoningCacheBytes
}

func normalizeReasoningAnchorKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "msg_hash", "msg", "message", "assistant", "assistant_msg", "assistant_message":
		return ReasoningAnchorMsgHash
	case "call_pre_msg_fallback", "pre_msg_fallback", "call_fallback", "fallback":
		return ReasoningAnchorCallPreFallback
	case "call_direct", "direct", "call_id", "call", "function_call", "custom_tool_call":
		return ReasoningAnchorCallDirect
	case ReasoningAnchorIDBinding, "id_only", "rs_id":
		return ReasoningAnchorIDBinding
	default:
		return ""
	}
}

func (c *ThreadReasoningCache) upsertMsgBatchBounded(anchor string, batch []CachedReasoningItem, nowMs int64) bool {
	cleanBatch := appendUniqueReasoning(nil, batch)
	if len(cleanBatch) == 0 || singleEntryExceedsLimit(ReasoningAnchorMsgHash, anchor, nil, [][]CachedReasoningItem{cleanBatch}, nowMs) {
		return false
	}
	for i := range c.Entries {
		if c.Entries[i].AnchorKind != ReasoningAnchorMsgHash || c.Entries[i].Anchor != anchor {
			continue
		}
		curBatches := slices.Clone(c.Entries[i].Occurrences)
		if batchAlreadyRecorded(curBatches, cleanBatch) {
			return false
		}
		candOcc := append(curBatches, cleanBatch)
		if len(candOcc) > MaxReasoningCacheEntries {
			candOcc = slices.Clone(candOcc[len(candOcc)-MaxReasoningCacheEntries:])
		}
		for len(candOcc) > 1 && singleEntryExceedsLimit(ReasoningAnchorMsgHash, anchor, nil, candOcc, nowMs) {
			candOcc = candOcc[1:]
		}
		if singleEntryExceedsLimit(ReasoningAnchorMsgHash, anchor, nil, candOcc, nowMs) {
			return false
		}
		c.Entries[i].Occurrences = candOcc
		entry := c.Entries[i]
		c.Entries = append(append(c.Entries[:i], c.Entries[i+1:]...), entry)
		return true
	}
	c.Entries = append(c.Entries, ReasoningBindingEntry{
		AnchorKind: ReasoningAnchorMsgHash, Anchor: anchor, Occurrences: [][]CachedReasoningItem{cleanBatch},
	})
	return true
}

func (c *ThreadReasoningCache) upsertCallEntryBounded(anchor string, preMsg, direct []CachedReasoningItem, nowMs int64) bool {
	const kind = "call_id"
	toOcc := func(d []CachedReasoningItem) [][]CachedReasoningItem {
		if len(d) == 0 {
			return nil
		}
		return [][]CachedReasoningItem{d}
	}
	for i := range c.Entries {
		if c.Entries[i].AnchorKind != kind || c.Entries[i].Anchor != anchor {
			continue
		}
		curDir := c.Entries[i].callDirectItems()
		candPre := appendUniqueReasoning(slices.Clone(c.Entries[i].PreMsg), preMsg)
		candDir := appendUniqueReasoning(slices.Clone(curDir), direct)
		if len(candPre) == len(c.Entries[i].PreMsg) && len(candDir) == len(curDir) {
			return false
		}
		if singleEntryExceedsLimit(kind, anchor, candPre, toOcc(candDir), nowMs) {
			candPre, candDir = appendUniqueReasoning(nil, preMsg), appendUniqueReasoning(nil, direct)
			if singleEntryExceedsLimit(kind, anchor, candPre, toOcc(candDir), nowMs) {
				return false
			}
		}
		c.Entries[i].PreMsg, c.Entries[i].Occurrences = candPre, toOcc(candDir)
		entry := c.Entries[i]
		c.Entries = append(append(c.Entries[:i], c.Entries[i+1:]...), entry)
		return true
	}
	c.Entries = append(c.Entries, ReasoningBindingEntry{
		AnchorKind: kind, Anchor: anchor,
		PreMsg:      appendUniqueReasoning(nil, preMsg),
		Occurrences: toOcc(appendUniqueReasoning(nil, direct)),
	})
	return true
}

func batchAlreadyRecorded(existing [][]CachedReasoningItem, cand []CachedReasoningItem) bool {
	for _, b := range existing {
		if slices.EqualFunc(b, cand, func(a, x CachedReasoningItem) bool { return a.EncHash == x.EncHash }) {
			return true
		}
	}
	return len(cand) == 0
}

func appendUniqueReasoning(dst, src []CachedReasoningItem) []CachedReasoningItem {
	for _, it := range src {
		if !slices.ContainsFunc(dst, func(cur CachedReasoningItem) bool { return cur.EncHash == it.EncHash }) {
			dst = append(dst, it)
		}
	}
	return dst
}

func (c *ThreadReasoningCache) trimAndMarshal() []byte {
	if len(c.Entries) > MaxReasoningCacheEntries {
		c.Entries = slices.Clone(c.Entries[len(c.Entries)-MaxReasoningCacheEntries:])
	}
	if len(c.IDBindings) > MaxReasoningIDBindings {
		c.IDBindings = slices.Clone(c.IDBindings[len(c.IDBindings)-MaxReasoningIDBindings:])
	}
	for {
		b, err := json.Marshal(c)
		if err != nil {
			c.Entries, c.IDBindings = nil, nil
			return []byte(`{"entries":null}`)
		}
		if len(b) <= MaxReasoningCacheBytes || (len(c.Entries) == 0 && len(c.IDBindings) == 0) {
			return b
		}
		if len(c.Entries) > 0 {
			c.Entries = c.Entries[1:]
		} else {
			c.IDBindings = c.IDBindings[1:]
		}
	}
}
