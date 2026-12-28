package wiredisguise

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

func sanitizeReplayItem(d *jsonedit.Doc, item gjson.Result, ids TurnIdentity, rect contentRectifyResult) bool {
	typ := strings.TrimSpace(item.Get("type").Str)
	if typ == "reasoning" {
		return sanitizeReasoningReplayItem(d, item, ids)
	}
	if isCompactionReplayItemType(typ) {
		return sanitizeCompactionReplayItem(d, item, ids, rect.strippedEncrypted)
	}
	return sanitizeGeneralReplayItem(d, item, ids, rect)
}

func sanitizeReasoningReplayItem(d *jsonedit.Doc, item gjson.Result, ids TurnIdentity) bool {
	obj := d.Object(item)
	hasValidEnc, hasForeignEnc := false, false
	var encHash string
	enc := item.Get("encrypted_content")
	if enc.Exists() && enc.Type != gjson.Null {
		if enc.Type == gjson.String {
			if trimmed := strings.TrimSpace(enc.Str); codexprim.IsValidOpenAIFernet(trimmed) {
				hasValidEnc = true
				encHash = codexprim.ShortSHA256Hex(trimmed, 16)
			} else {
				hasForeignEnc = true
			}
		} else {
			hasForeignEnc = true
		}
	}
	_, knownInCache := ids.ReasoningIDsByEncHash[encHash]
	untrustedEnc := (ids.ReasoningCacheChecked && encHash != "" && !knownInCache) ||
		(!ids.ReasoningCacheChecked && ids.ForceSalted)
	if ids.EncryptedRectifyDisabled && hasValidEnc {
		untrustedEnc = false
	}
	if untrustedEnc {
		hasValidEnc = false
	}
	if !hasValidEnc && (!enc.Exists() || enc.Type != gjson.Null) {
		obj.Set("encrypted_content", []byte("null"))
	}
	if untrustedEnc && isEmptyReasoningSummaryAndContent(item) {
		return true
	}
	wantID := ""
	if !untrustedEnc {
		wantID = resolveReasoningReplayID(item, hasValidEnc, hasForeignEnc, encHash, ids)
	}
	idRes := item.Get("id")
	switch {
	case wantID == "":
		if idRes.Exists() {
			obj.Delete("id")
		}
	case !idRes.Exists():
		obj.Set("id", []byte(strconv.Quote(wantID)))
	case idRes.Type != gjson.String || idRes.Str != wantID:
		d.Replace(idRes, []byte(strconv.Quote(wantID)))
	}
	if sum := item.Get("summary"); !sum.IsArray() {
		obj.Set("summary", []byte("[]"))
	}
	return false
}

func isEmptyReasoningSummaryAndContent(item gjson.Result) bool {
	if sum := item.Get("summary"); sum.IsArray() && len(sum.Array()) > 0 {
		return false
	}
	return !hasNonEmptyTextOrParts(item.Get("content"))
}

func resolveReasoningReplayID(item gjson.Result, hasValidEnc, hasForeignEnc bool, encHash string, ids TurnIdentity) string {
	if hasForeignEnc {
		return ""
	}
	if hasValidEnc {
		if ids.ReasoningCacheChecked {
			if id := strings.TrimSpace(ids.ReasoningIDsByEncHash[encHash]); isValidReasoningItemID(id) {
				return id
			}
			if !ids.EncryptedRectifyDisabled {
				return ""
			}
		}
		if ids.ForceSalted {
			return ""
		}
		if idRes := item.Get("id"); idRes.Type == gjson.String {
			if rawID := strings.TrimSpace(idRes.Str); codexprim.IsValidOpenAIReasoningID(rawID) {
				return rawID
			}
		}
		return ""
	}
	if ids.ForceSalted {
		return ""
	}
	if idRes := item.Get("id"); idRes.Type == gjson.String {
		if rawID := strings.TrimSpace(idRes.Str); isValidReasoningItemID(rawID) {
			return rawID
		}
	}
	return ""
}

func isValidReasoningItemID(s string) bool {
	if !strings.HasPrefix(s, "rs_") || len(s) <= 3 || len(s) > maxResponsesItemIDLen {
		return false
	}
	for i := 3; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func shouldStripReplayItemID(item gjson.Result, id string) bool {
	if id == "" || len(id) > maxResponsesItemIDLen {
		return true
	}
	switch strings.TrimSpace(item.Get("type").Str) {
	case "", "message":
		return !strings.HasPrefix(id, "msg_")
	case "agent_message":
		return !strings.HasPrefix(id, "amsg_")
	case "reasoning":
		return true
	case "function_call", "tool_call", "local_shell_call", "mcp_tool_call":
		return !strings.HasPrefix(id, "fc_") && !strings.HasPrefix(id, "lsh_") && !strings.HasPrefix(id, "mtc_")
	case "function_call_output":
		return !strings.HasPrefix(id, "fco_") && !strings.HasPrefix(id, "fc_")
	case "custom_tool_call":
		return !strings.HasPrefix(id, "ctc_")
	case "custom_tool_call_output":
		return !strings.HasPrefix(id, "ctco_") && !strings.HasPrefix(id, "ctc_") && !strings.HasPrefix(id, "fc_")
	case "mcp_tool_call_output":
		return !strings.HasPrefix(id, "mtco_") && !strings.HasPrefix(id, "mtc_") && !strings.HasPrefix(id, "fc_")
	case "local_shell_call_output":
		return !strings.HasPrefix(id, "lsco_") && !strings.HasPrefix(id, "lsh_") && !strings.HasPrefix(id, "fc_")
	case "tool_search_call":
		return !strings.HasPrefix(id, "tsc_")
	case "tool_search_output":
		return !strings.HasPrefix(id, "tso_") && !strings.HasPrefix(id, "tsc_")
	case "web_search_call":
		return !strings.HasPrefix(id, "ws_")
	case "compaction", "compaction_summary", "context_compaction":
		return !strings.HasPrefix(id, "cmp_")
	case "image_generation_call":
		return !strings.HasPrefix(id, "ig_")
	default:
		return strings.HasPrefix(id, "item_fake_")
	}
}

func shouldStripNonPairCallID(item gjson.Result) bool {
	switch strings.TrimSpace(item.Get("type").Str) {
	case "", "message", "reasoning", "image_generation_call":
		return true
	default:
		return false
	}
}

func isGenuineOpenAICallID(cid string) bool {
	if !strings.HasPrefix(cid, "call_") || strings.HasPrefix(cid, "call_legacy_") || len(cid) <= len("call_") || len(cid) > maxResponsesItemIDLen {
		return false
	}
	for i := len("call_"); i < len(cid); i++ {
		c := cid[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func canonicalForeignCallID(apiKeyID int64, rawCallID string) string {
	return canonicalForeignCallIDForCaller(0, apiKeyID, rawCallID)
}

func canonicalForeignCallIDForCaller(userID, apiKeyID int64, rawCallID string) string {
	seed := "sub2api-canon-call:" + callerScopeKey(userID, apiKeyID) + ":" + strings.TrimSpace(rawCallID)
	return "call_" + codexprim.ShortSHA256Hex(seed, 12)
}

func saltedHistoricalCallID(rawCallID string, ids TurnIdentity) string {
	trimmed := strings.TrimSpace(rawCallID)
	if !ids.ForceSalted && !isGenuineOpenAICallID(trimmed) {
		return canonicalForeignCallIDForCaller(ids.UserID, ids.ApiKeyID, trimmed)
	}
	sum := sha256.Sum256([]byte(ids.Salt + ":" + callerScopeKey(ids.UserID, ids.ApiKeyID) + ":call_id:" + trimmed))
	return "call_" + hex.EncodeToString(sum[:12])
}

func collectMappableCallIDs(input gjson.Result, forceSalted bool) map[string]bool {
	var out map[string]bool
	mark := func(cid string) {
		if out == nil {
			out = make(map[string]bool, 4)
		}
		out[cid] = true
	}
	inspect := func(item gjson.Result) {
		if !item.IsObject() || shouldStripNonPairCallID(item) {
			return
		}
		cidRes := item.Get("call_id")
		if cidRes.Type != gjson.String {
			return
		}
		cid := strings.TrimSpace(cidRes.Str)
		if cid == "" {
			return
		}
		if forceSalted || !isGenuineOpenAICallID(cid) {
			mark(cid)
		}
	}
	if input.IsObject() {
		inspect(input)
	} else if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			inspect(item)
			return true
		})
	}
	return out
}
