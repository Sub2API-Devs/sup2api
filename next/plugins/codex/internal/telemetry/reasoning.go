package telemetry

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

const (
	MaxReasoningCacheEntries = 24
	MaxReasoningCacheBytes   = 48 * 1024 // 48 KiB hard ceiling (well under 64 KiB KV limit)
)

// CachedReasoningItem holds one sanitized reasoning item (without outer rs_* id)
// and the 16-byte SHA-256 hex digest of its encrypted_content.
type CachedReasoningItem struct {
	EncHash string          `json:"enc_hash"`
	Item    json.RawMessage `json:"item"`
}

// ReasoningBindingEntry is one FIFO entry in ThreadReasoningCache.
type ReasoningBindingEntry struct {
	AnchorKind string                `json:"kind"`   // "msg_hash" | "call_id"
	Anchor     string                `json:"anchor"` // 32-char msg hash or tool call_id
	PreMsg     []CachedReasoningItem `json:"pre_msg,omitempty"`
	Direct     []CachedReasoningItem `json:"direct,omitempty"`
}

// ThreadReasoningCache stores up to 24 (<= 48 KiB) reasoning bindings for one
// (account_id, logical_thread_id) in Redis key thr:rs:<acct_id>:<logical_thread_id>.
type ThreadReasoningCache struct {
	Entries     []ReasoningBindingEntry `json:"entries"`
	UpdatedAtMs int64                   `json:"updated_at_ms"`
}

// Clone returns a deep copy of ThreadReasoningCache.
func (c ThreadReasoningCache) Clone() ThreadReasoningCache {
	if len(c.Entries) == 0 {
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

// IsValidOpenAIFernet checks whether s is a plausible OpenAI Fernet token ("gAAAA...").
func IsValidOpenAIFernet(s string) bool {
	if len(s) < 64 || !strings.HasPrefix(s, "gAAAA") {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		isAlnum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if !isAlnum && b != '-' && b != '_' && b != '+' && b != '/' && b != '=' {
			return false
		}
	}
	return true
}

// ShortSHA256Hex returns the 32-char lowercase hex encoding of the first 16 bytes
// of SHA-256(data), matching reasoning_cache.rs:short_sha256_hex.
func ShortSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

// AssistantMessageHash computes the 32-char hex anchor of an assistant message's
// trimmed text/refusal content, matching reasoning_cache.rs:assistant_message_hash.
func AssistantMessageHash(rawItem []byte) (string, bool) {
	content := gjson.GetBytes(rawItem, "content")
	if !content.Exists() {
		return "", false
	}
	var sb strings.Builder
	switch {
	case content.Type == gjson.String:
		sb.WriteString(content.Str)
	case content.IsArray():
		content.ForEach(func(_, part gjson.Result) bool {
			if t := part.Get("text"); t.Type == gjson.String {
				sb.WriteString(t.Str)
			} else if r := part.Get("refusal"); r.Type == gjson.String {
				sb.WriteString(r.Str)
			}
			return true
		})
	default:
		return "", false
	}
	trimmed := strings.TrimSpace(sb.String())
	if trimmed == "" {
		return "", false
	}
	return ShortSHA256Hex([]byte(trimmed)), true
}

// SanitizeReasoningItemJSON validates a raw reasoning JSON item, strips any outer
// "id" ("rs_*"), and returns a clean {"type":"reasoning","summary":...,"encrypted_content":...}.
func SanitizeReasoningItemJSON(rawJSON string) (CachedReasoningItem, bool) {
	raw := strings.TrimSpace(rawJSON)
	if raw == "" || !gjson.Valid(raw) {
		return CachedReasoningItem{}, false
	}
	parsed := gjson.Parse(raw)
	enc := strings.TrimSpace(parsed.Get("encrypted_content").Str)
	if !IsValidOpenAIFernet(enc) {
		return CachedReasoningItem{}, false
	}
	summaryRaw := json.RawMessage(`[]`)
	if sum := parsed.Get("summary"); sum.IsArray() {
		summaryRaw = json.RawMessage(sum.Raw)
	}
	clean, err := json.Marshal(struct {
		Type             string          `json:"type"`
		Summary          json.RawMessage `json:"summary"`
		EncryptedContent string          `json:"encrypted_content"`
	}{
		Type:             "reasoning",
		Summary:          summaryRaw,
		EncryptedContent: enc,
	})
	if err != nil {
		return CachedReasoningItem{}, false
	}
	return CachedReasoningItem{
		EncHash: ShortSHA256Hex([]byte(enc)),
		Item:    clean,
	}, true
}

// MergeObserved appends new reasoning items from a completed turn into ThreadReasoningCache
// and enforces <= 24 entries and <= 48 KiB serialized JSON via FIFO eviction.
func (c *ThreadReasoningCache) MergeObserved(items []ReasoningObservedItem, nowMs int64) ([]byte, bool) {
	if len(items) == 0 {
		return nil, false
	}
	changed := false
	for _, obs := range items {
		anchor := strings.TrimSpace(obs.Anchor)
		if anchor == "" {
			continue
		}
		clean, ok := SanitizeReasoningItemJSON(obs.RawJSON)
		if !ok {
			continue
		}
		kind := normalizeReasoningAnchorKind(obs.AnchorKind)
		switch kind {
		case ReasoningAnchorMsgHash:
			c.upsertEntry(ReasoningAnchorMsgHash, anchor, nil, []CachedReasoningItem{clean})
			changed = true
		case ReasoningAnchorCallPreFallback:
			c.upsertEntry("call_id", anchor, []CachedReasoningItem{clean}, nil)
			changed = true
		case ReasoningAnchorCallDirect:
			c.upsertEntry("call_id", anchor, nil, []CachedReasoningItem{clean})
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	c.UpdatedAtMs = nowMs
	return c.trimAndMarshal(), true
}

func normalizeReasoningAnchorKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "msg_hash", "msg", "message", "assistant", "assistant_msg", "assistant_message":
		return ReasoningAnchorMsgHash
	case "call_pre_msg_fallback", "pre_msg_fallback", "call_fallback", "fallback":
		return ReasoningAnchorCallPreFallback
	case "call_direct", "direct", "call_id", "call", "function_call", "custom_tool_call":
		return ReasoningAnchorCallDirect
	default:
		return ""
	}
}

func (c *ThreadReasoningCache) upsertEntry(kind, anchor string, preMsg, direct []CachedReasoningItem) {
	for i := range c.Entries {
		if c.Entries[i].AnchorKind == kind && c.Entries[i].Anchor == anchor {
			c.Entries[i].PreMsg = appendUniqueReasoning(c.Entries[i].PreMsg, preMsg)
			c.Entries[i].Direct = appendUniqueReasoning(c.Entries[i].Direct, direct)
			// Move updated entry to the tail (most recent).
			entry := c.Entries[i]
			c.Entries = append(c.Entries[:i], c.Entries[i+1:]...)
			c.Entries = append(c.Entries, entry)
			return
		}
	}
	c.Entries = append(c.Entries, ReasoningBindingEntry{
		AnchorKind: kind,
		Anchor:     anchor,
		PreMsg:     appendUniqueReasoning(nil, preMsg),
		Direct:     appendUniqueReasoning(nil, direct),
	})
}

func appendUniqueReasoning(dst, src []CachedReasoningItem) []CachedReasoningItem {
	for _, it := range src {
		exists := false
		for _, cur := range dst {
			if cur.EncHash == it.EncHash {
				exists = true
				break
			}
		}
		if !exists {
			dst = append(dst, it)
		}
	}
	return dst
}

func (c *ThreadReasoningCache) trimAndMarshal() []byte {
	if len(c.Entries) > MaxReasoningCacheEntries {
		c.Entries = append([]ReasoningBindingEntry(nil), c.Entries[len(c.Entries)-MaxReasoningCacheEntries:]...)
	}
	for {
		b, err := json.Marshal(c)
		if err != nil {
			c.Entries = nil
			return []byte(`{"entries":null}`)
		}
		if len(b) <= MaxReasoningCacheBytes || len(c.Entries) == 0 {
			return b
		}
		c.Entries = c.Entries[1:]
	}
}

// ApplyBackfill splices missing cached reasoning items into a Responses JSON request body
// before their anchored assistant message or function_call / custom_tool_call.
// It is strictly idempotent: if an identical encrypted_content already precedes the target
// (or exists anywhere in input[]), it is skipped and never duplicated.
func (c ThreadReasoningCache) ApplyBackfill(body []byte) ([]byte, bool) {
	if len(body) == 0 || len(c.Entries) == 0 {
		return body, false
	}
	inputRes := gjson.GetBytes(body, "input")
	if !inputRes.IsArray() {
		return body, false
	}

	byMsg := make(map[string][]CachedReasoningItem)
	type callBinding struct {
		preMsg []CachedReasoningItem
		direct []CachedReasoningItem
	}
	byCall := make(map[string]callBinding)
	for _, e := range c.Entries {
		switch e.AnchorKind {
		case ReasoningAnchorMsgHash:
			byMsg[e.Anchor] = e.Direct
		case "call_id":
			byCall[e.Anchor] = callBinding{preMsg: e.PreMsg, direct: e.Direct}
		}
	}
	if len(byMsg) == 0 && len(byCall) == 0 {
		return body, false
	}

	rawItems := inputRes.Array()
	if len(rawItems) == 0 {
		return body, false
	}

	presentEnc := make(map[string]bool)
	for _, it := range rawItems {
		if strings.TrimSpace(it.Get("type").Str) == "reasoning" {
			enc := strings.TrimSpace(it.Get("encrypted_content").Str)
			if IsValidOpenAIFernet(enc) {
				presentEnc[ShortSHA256Hex([]byte(enc))] = true
			}
		}
	}

	out := make([]json.RawMessage, 0, len(rawItems)+4)
	backfilled := 0
	prevAsstReplayed := false

	for _, it := range rawItems {
		rawBytes := []byte(it.Raw)
		typ := strings.TrimSpace(it.Get("type").Str)
		role := strings.TrimSpace(it.Get("role").Str)

		if (typ == "" || typ == "message") && strings.EqualFold(role, "assistant") {
			if mhash, ok := AssistantMessageHash(rawBytes); ok {
				if cached := byMsg[mhash]; len(cached) > 0 {
					out = popTrailingUnencryptedReasoning(out, cached, presentEnc)
					for _, ci := range cached {
						if !presentEnc[ci.EncHash] && !precedingHasEncryptedHash(out, ci.EncHash) {
							presentEnc[ci.EncHash] = true
							out = append(out, ci.Item)
							backfilled++
						}
					}
				}
			}
			prevAsstReplayed = true
			out = append(out, json.RawMessage(rawBytes))
			continue
		}

		if typ == "function_call" || typ == "custom_tool_call" {
			callID := strings.TrimSpace(it.Get("call_id").Str)
			if callID != "" {
				if binding, ok := byCall[callID]; ok {
					var candidates []CachedReasoningItem
					if !prevAsstReplayed {
						candidates = append(candidates, binding.preMsg...)
					}
					candidates = append(candidates, binding.direct...)
					out = popTrailingUnencryptedReasoning(out, candidates, presentEnc)
					for _, ci := range candidates {
						if !presentEnc[ci.EncHash] && !precedingHasEncryptedHash(out, ci.EncHash) {
							presentEnc[ci.EncHash] = true
							out = append(out, ci.Item)
							backfilled++
						}
					}
				}
			}
			prevAsstReplayed = false
			out = append(out, json.RawMessage(rawBytes))
			continue
		}

		if (typ == "" || typ == "message") && strings.EqualFold(role, "user") {
			prevAsstReplayed = false
		}
		out = append(out, json.RawMessage(rawBytes))
	}

	if backfilled == 0 {
		return body, false
	}

	newInputJSON, err := json.Marshal(out)
	if err != nil {
		return body, false
	}
	// Replace the top-level "input" array slice in-place without reordering any other top-level keys!
	if inputRes.Index > 0 && inputRes.Index+len(inputRes.Raw) <= len(body) {
		var buf bytes.Buffer
		buf.Grow(len(body) - len(inputRes.Raw) + len(newInputJSON))
		buf.Write(body[:inputRes.Index])
		buf.Write(newInputJSON)
		buf.Write(body[inputRes.Index+len(inputRes.Raw):])
		return buf.Bytes(), true
	}
	return body, false
}

func precedingHasEncryptedHash(out []json.RawMessage, targetHash string) bool {
	for i := len(out) - 1; i >= 0; i-- {
		p := gjson.ParseBytes(out[i])
		if strings.TrimSpace(p.Get("type").Str) != "reasoning" {
			return false
		}
		enc := strings.TrimSpace(p.Get("encrypted_content").Str)
		if enc != "" && ShortSHA256Hex([]byte(enc)) == targetHash {
			return true
		}
	}
	return false
}

func popTrailingUnencryptedReasoning(
	out []json.RawMessage,
	candidates []CachedReasoningItem,
	presentEnc map[string]bool,
) []json.RawMessage {
	willInsert := false
	for _, c := range candidates {
		if !presentEnc[c.EncHash] {
			willInsert = true
			break
		}
	}
	if !willInsert {
		return out
	}
	for len(out) > 0 {
		last := gjson.ParseBytes(out[len(out)-1])
		isUnenc := strings.TrimSpace(last.Get("type").Str) == "reasoning" &&
			strings.TrimSpace(last.Get("encrypted_content").Str) == ""
		if !isUnenc {
			break
		}
		out = out[:len(out)-1]
	}
	return out
}
