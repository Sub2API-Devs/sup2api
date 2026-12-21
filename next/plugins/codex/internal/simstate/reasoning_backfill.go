package simstate

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

type callReasoningBinding struct {
	preMsg []CachedReasoningItem
	direct []CachedReasoningItem
}

type backfillScanStats struct {
	presentEnc    map[string]bool
	totalMsgOcc   map[string]int
	missingMsgOcc map[string]int
}

// ScanMissingReasoningTargets inspects rawBody's input[] array and returns any tool
// call_ids or assistant message hashes that lack an immediately preceding encrypted reasoning item.
func ScanMissingReasoningTargets(rawBody []byte) (missingCallIDs, missingMsgHashes []string) {
	if len(rawBody) == 0 {
		return nil, nil
	}
	inputRes := gjson.GetBytes(rawBody, "input")
	if !inputRes.IsArray() {
		return nil, nil
	}
	rawItems := inputRes.Array()
	if len(rawItems) == 0 {
		return nil, nil
	}
	stepHasEncrypted := false
	var satisfiedCallIDs map[string]bool
	for _, it := range rawItems {
		scanOneMissingReasoningItem(it, &stepHasEncrypted, &satisfiedCallIDs, &missingCallIDs, &missingMsgHashes)
	}
	return missingCallIDs, missingMsgHashes
}

func appendUniqueTarget(dst []string, v string) []string {
	if v == "" || slices.Contains(dst, v) {
		return dst
	}
	return append(dst, v)
}

func scanOneMissingReasoningItem(
	it gjson.Result,
	stepHasEncrypted *bool,
	satisfiedCallIDs *map[string]bool,
	missingCallIDs, missingMsgHashes *[]string,
) {
	typ := strings.TrimSpace(it.Get("type").Str)
	role := strings.TrimSpace(it.Get("role").Str)
	switch {
	case typ == "reasoning":
		if codexprim.IsValidOpenAIFernet(strings.TrimSpace(it.Get("encrypted_content").Str)) {
			*stepHasEncrypted = true
		}
	case (typ == "" || typ == "message") && strings.EqualFold(role, "assistant"):
		if !*stepHasEncrypted {
			if mhash, ok := codexprim.AssistantContentHash(it.Get("content")); ok {
				*missingMsgHashes = append(*missingMsgHashes, mhash)
			}
		}
		*stepHasEncrypted = false
	case typ == "function_call" || typ == "custom_tool_call":
		callID := strings.TrimSpace(it.Get("call_id").Str)
		if callID == "" {
			return
		}
		if *stepHasEncrypted {
			if *satisfiedCallIDs == nil {
				*satisfiedCallIDs = make(map[string]bool)
			}
			(*satisfiedCallIDs)[callID] = true
			return
		}
		*missingCallIDs = appendUniqueTarget(*missingCallIDs, callID)
	case typ == "function_call_output" || typ == "custom_tool_call_output":
		if callID := strings.TrimSpace(it.Get("call_id").Str); callID != "" && !(*satisfiedCallIDs)[callID] {
			*missingCallIDs = appendUniqueTarget(*missingCallIDs, callID)
		}
		*stepHasEncrypted = false
	default:
		*stepHasEncrypted = false
	}
}

// HasTargets reports whether the cache holds bindings for every callID and enough
// occurrence batches for every message hash.
func (c ThreadReasoningCache) HasTargets(callIDs, msgHashes []string) bool {
	if len(c.Entries) == 0 {
		return len(callIDs) == 0 && len(msgHashes) == 0
	}
	for _, cid := range callIDs {
		if !c.hasCallBinding(cid) {
			return false
		}
	}
	if len(msgHashes) == 0 {
		return true
	}
	needed := make(map[string]int, len(msgHashes))
	for _, mh := range msgHashes {
		if mh != "" {
			needed[mh]++
		}
	}
	for mh, want := range needed {
		if c.countMsgBatches(mh) < want {
			return false
		}
	}
	return true
}

func (c ThreadReasoningCache) hasCallBinding(callID string) bool {
	for _, e := range c.Entries {
		if e.AnchorKind == "call_id" && e.Anchor == callID && (len(e.callDirectItems()) > 0 || len(e.PreMsg) > 0) {
			return true
		}
	}
	return false
}

func (c ThreadReasoningCache) countMsgBatches(msgHash string) int {
	for _, e := range c.Entries {
		if e.AnchorKind == ReasoningAnchorMsgHash && e.Anchor == msgHash {
			return len(e.Occurrences)
		}
	}
	return 0
}

// ApplyBackfill idempotently splices missing cached reasoning items into a Responses JSON body.
// Flattened to <= 3 levels of control nesting via focused per-item helpers.
func (c ThreadReasoningCache) ApplyBackfill(body []byte) ([]byte, bool) {
	if len(body) == 0 || len(c.Entries) == 0 {
		return body, false
	}
	inputRes := gjson.GetBytes(body, "input")
	if !inputRes.IsArray() {
		return body, false
	}
	rawItems := inputRes.Array()
	byMsg, byCall := c.indexBindings()
	if len(rawItems) == 0 || (len(byMsg) == 0 && len(byCall) == 0) {
		return body, false
	}

	stats := scanInputOccurrences(rawItems, byMsg)
	out := make([]json.RawMessage, 0, len(rawItems)+4)
	backfilled := 0
	prevAsstReplayed := false
	seenTotal := make(map[string]int)
	seenMissing := make(map[string]int)

	for _, it := range rawItems {
		rawBytes := []byte(it.Raw)
		typ := strings.TrimSpace(it.Get("type").Str)
		role := strings.TrimSpace(it.Get("role").Str)
		switch {
		case (typ == "" || typ == "message") && strings.EqualFold(role, "assistant"):
			var added int
			out, added = backfillAssistantMessage(out, rawBytes, byMsg, stats, seenTotal, seenMissing)
			backfilled += added
			prevAsstReplayed = true
		case typ == "function_call" || typ == "custom_tool_call":
			var added int
			out, added = backfillToolCall(out, rawBytes, strings.TrimSpace(it.Get("call_id").Str), byCall, prevAsstReplayed, stats.presentEnc)
			backfilled += added
			prevAsstReplayed = false
		default:
			if (typ == "" || typ == "message") && strings.EqualFold(role, "user") {
				prevAsstReplayed = false
			}
			out = append(out, json.RawMessage(rawBytes))
		}
	}

	if backfilled == 0 || inputRes.Index <= 0 || inputRes.Index+len(inputRes.Raw) > len(body) {
		return body, false
	}
	newInputJSON, err := json.Marshal(out)
	if err != nil {
		return body, false
	}
	var buf bytes.Buffer
	buf.Grow(len(body) - len(inputRes.Raw) + len(newInputJSON))
	buf.Write(body[:inputRes.Index])
	buf.Write(newInputJSON)
	buf.Write(body[inputRes.Index+len(inputRes.Raw):])
	return buf.Bytes(), true
}

func (c ThreadReasoningCache) indexBindings() (map[string][][]CachedReasoningItem, map[string]callReasoningBinding) {
	byMsg := make(map[string][][]CachedReasoningItem)
	byCall := make(map[string]callReasoningBinding)
	for _, e := range c.Entries {
		switch e.AnchorKind {
		case ReasoningAnchorMsgHash:
			if len(e.Occurrences) > 0 {
				byMsg[e.Anchor] = e.Occurrences
			}
		case "call_id":
			byCall[e.Anchor] = callReasoningBinding{preMsg: e.PreMsg, direct: e.callDirectItems()}
		}
	}
	return byMsg, byCall
}

func scanInputOccurrences(rawItems []gjson.Result, byMsg map[string][][]CachedReasoningItem) backfillScanStats {
	st := backfillScanStats{
		presentEnc:    make(map[string]bool),
		totalMsgOcc:   make(map[string]int),
		missingMsgOcc: make(map[string]int),
	}
	scanEnc := false
	for _, it := range rawItems {
		typ := strings.TrimSpace(it.Get("type").Str)
		role := strings.TrimSpace(it.Get("role").Str)
		switch {
		case typ == "reasoning":
			enc := strings.TrimSpace(it.Get("encrypted_content").Str)
			if codexprim.IsValidOpenAIFernet(enc) {
				st.presentEnc[codexprim.ShortSHA256Hex(enc, 16)] = true
				scanEnc = true
			}
		case (typ == "" || typ == "message") && strings.EqualFold(role, "assistant"):
			if mh, ok := AssistantMessageHash([]byte(it.Raw)); ok && len(byMsg[mh]) > 0 {
				st.totalMsgOcc[mh]++
				if !scanEnc {
					st.missingMsgOcc[mh]++
				}
			}
			scanEnc = false
		case typ == "function_call" || typ == "custom_tool_call":
		default:
			scanEnc = false
		}
	}
	return st
}

func backfillAssistantMessage(
	out []json.RawMessage,
	rawBytes []byte,
	byMsg map[string][][]CachedReasoningItem,
	stats backfillScanStats,
	seenTotal, seenMissing map[string]int,
) ([]json.RawMessage, int) {
	mhash, ok := AssistantMessageHash(rawBytes)
	batches := byMsg[mhash]
	if !ok || len(batches) == 0 {
		return append(out, json.RawMessage(rawBytes)), 0
	}
	totIdx := seenTotal[mhash]
	seenTotal[mhash] = totIdx + 1
	if precedingHasAnyEncrypted(out) {
		return append(out, json.RawMessage(rawBytes)), 0
	}
	missIdx := seenMissing[mhash]
	seenMissing[mhash] = missIdx + 1
	cached := selectMsgOccurrenceBatch(batches, stats.totalMsgOcc[mhash], stats.missingMsgOcc[mhash], totIdx, missIdx)
	var added int
	out, added = spliceReasoningCandidates(out, cached, stats.presentEnc)
	return append(out, json.RawMessage(rawBytes)), added
}

func selectMsgOccurrenceBatch(batches [][]CachedReasoningItem, totalOcc, missingOcc, totIdx, missIdx int) []CachedReasoningItem {
	switch {
	case len(batches) >= totalOcc && totalOcc > 0:
		return batches[len(batches)-totalOcc+totIdx]
	case missingOcc > 0 && missingOcc <= len(batches):
		return batches[len(batches)-missingOcc+missIdx]
	case totIdx < len(batches):
		return batches[totIdx]
	default:
		return nil
	}
}

func backfillToolCall(
	out []json.RawMessage,
	rawBytes []byte,
	callID string,
	byCall map[string]callReasoningBinding,
	prevAsstReplayed bool,
	presentEnc map[string]bool,
) ([]json.RawMessage, int) {
	binding, ok := byCall[callID]
	if callID == "" || !ok {
		return append(out, json.RawMessage(rawBytes)), 0
	}
	var candidates []CachedReasoningItem
	if !prevAsstReplayed {
		candidates = append(candidates, binding.preMsg...)
	}
	candidates = append(candidates, binding.direct...)
	var added int
	out, added = spliceReasoningCandidates(out, candidates, presentEnc)
	return append(out, json.RawMessage(rawBytes)), added
}

func spliceReasoningCandidates(out []json.RawMessage, candidates []CachedReasoningItem, presentEnc map[string]bool) ([]json.RawMessage, int) {
	if len(candidates) == 0 {
		return out, 0
	}
	out = popTrailingUnencryptedReasoning(out, candidates, presentEnc)
	added := 0
	for _, ci := range candidates {
		if !presentEnc[ci.EncHash] && !precedingHasEncryptedHash(out, ci.EncHash) {
			presentEnc[ci.EncHash] = true
			out = append(out, ci.Item)
			added++
		}
	}
	return out, added
}

func precedingHasAnyEncrypted(out []json.RawMessage) bool {
	for i := len(out) - 1; i >= 0; i-- {
		p := gjson.ParseBytes(out[i])
		if strings.TrimSpace(p.Get("type").Str) != "reasoning" {
			return false
		}
		if codexprim.IsValidOpenAIFernet(strings.TrimSpace(p.Get("encrypted_content").Str)) {
			return true
		}
	}
	return false
}

func precedingHasEncryptedHash(out []json.RawMessage, targetHash string) bool {
	for i := len(out) - 1; i >= 0; i-- {
		p := gjson.ParseBytes(out[i])
		if strings.TrimSpace(p.Get("type").Str) != "reasoning" {
			return false
		}
		enc := strings.TrimSpace(p.Get("encrypted_content").Str)
		if enc != "" && codexprim.ShortSHA256Hex(enc, 16) == targetHash {
			return true
		}
	}
	return false
}

func popTrailingUnencryptedReasoning(out []json.RawMessage, candidates []CachedReasoningItem, presentEnc map[string]bool) []json.RawMessage {
	if !slices.ContainsFunc(candidates, func(c CachedReasoningItem) bool { return !presentEnc[c.EncHash] }) {
		return out
	}
	for len(out) > 0 {
		last := gjson.ParseBytes(out[len(out)-1])
		if strings.TrimSpace(last.Get("type").Str) != "reasoning" || strings.TrimSpace(last.Get("encrypted_content").Str) != "" {
			break
		}
		out = out[:len(out)-1]
	}
	return out
}
