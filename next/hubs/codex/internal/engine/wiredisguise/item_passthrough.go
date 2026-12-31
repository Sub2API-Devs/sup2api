package wiredisguise

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// itemForbidsPassthrough reports ResponseItem variants lacking
// internal_chat_message_metadata_passthrough. Note ([P2] F-4): "context_compaction"
// in codex-rs/protocol/src/models.rs:1420-1431 explicitly carries passthrough and is NOT forbidden.
func itemForbidsPassthrough(typ string) bool {
	switch typ {
	case "additional_tools", "configuration_update", "compaction_trigger":
		return true
	default:
		return false
	}
}

func rewriteInputPassthrough(
	d *jsonedit.Doc,
	item gjson.Result,
	idx int,
	finalItemID, effTurnID string,
	ids TurnIdentity,
	allowCustomBase, responsesLite bool,
	mappableCallIDs map[string]bool,
	rect contentRectifyResult,
) {
	if !item.IsObject() {
		return
	}
	typ := strings.TrimSpace(item.Get("type").Str)
	pt := item.Get("internal_chat_message_metadata_passthrough")
	if itemForbidsPassthrough(typ) {
		if pt.Exists() {
			d.Object(item).Delete("internal_chat_message_metadata_passthrough")
		}
		return
	}
	if pt.Exists() && pt.IsObject() {
		sanitizeExistingPassthrough(d, item, pt, idx, finalItemID, effTurnID, ids, allowCustomBase, responsesLite, mappableCallIDs, rect)
		return
	}
	if !isClientAllocatedInputItem(item) {
		if pt.Exists() {
			d.Object(item).Delete("internal_chat_message_metadata_passthrough")
		}
		if effTurnID != "" && itemSupportsReplayTurnPassthrough(item) {
			d.Object(item).Set("internal_chat_message_metadata_passthrough", []byte(`{"turn_id":`+strconv.Quote(effTurnID)+`}`))
		}
		return
	}

	itemTsMs := itemTimestampMs(finalItemID, ids, idx)
	if toolOutputItemPrefix(typ) != "" {
		d.Object(item).Set("internal_chat_message_metadata_passthrough", buildToolOutputPassthroughJSON(effTurnID, itemTsMs))
		return
	}
	if typ != "" && typ != "message" {
		return
	}
	switch item.Get("role").Str {
	case "user":
		d.Object(item).Set("internal_chat_message_metadata_passthrough", buildUserMessagePassthroughJSON(item.Get("content"), rect.removedContentIdxs, effTurnID, itemTsMs, responsesLite))
	case "developer", "system":
		d.Object(item).Set("internal_chat_message_metadata_passthrough", buildDeveloperMessagePassthroughJSON(item.Get("content"), rect.removedContentIdxs, effTurnID, itemTsMs, responsesLite))
	}
}

type passthroughScanResult struct {
	dropKeys           []string
	rewrittenKinds     []byte
	rewrittenMetas     []byte
	keptCount          int
	hasTurnKey         bool
	fixCreateTime      bool
	clampCreateToNow   bool
	invalidKindsOrMeta bool
}

func scanExistingPassthroughFields(item, pt gjson.Result, rect contentRectifyResult, nowMs int64, allowCustomBase, responsesLite, emptyMsgContent bool) passthroughScanResult {
	var res passthroughScanResult
	pt.ForEach(func(k, v gjson.Result) bool {
		scanOnePassthroughField(&res, item, k.Str, v, rect, nowMs, allowCustomBase, responsesLite, emptyMsgContent)
		return true
	})
	return res
}

func scanOnePassthroughField(res *passthroughScanResult, item gjson.Result, key string, v gjson.Result, rect contentRectifyResult, nowMs int64, allowCustomBase, responsesLite, emptyMsgContent bool) {
	switch key {
	case "turn_id", "cell_id":
		if v.Type == gjson.String && strings.TrimSpace(v.Str) != "" {
			res.keptCount++
			res.hasTurnKey = res.hasTurnKey || key == "turn_id"
		} else {
			res.dropKeys = append(res.dropKeys, key)
		}
	case "create_time":
		res.keptCount++
		f := v.Float()
		if v.Type != gjson.Number || math.IsNaN(f) || math.IsInf(f, 0) || !isPlausibleTimestampMs(int64(f*1000), nowMs) {
			res.fixCreateTime = true
		} else if nowMs >= minPlausibleUUIDv7Ms && f*1000 > float64(nowMs) {
			res.clampCreateToNow = true
		}
	case "content_item_kinds":
		if ok, rw := rectifyPassthroughKinds(item, v, rect, allowCustomBase); ok {
			res.keptCount++
			res.rewrittenKinds = rw
		} else {
			res.dropKeys, res.invalidKindsOrMeta = append(res.dropKeys, key), true
		}
	case "executed_tool_calls":
		if v.IsArray() {
			res.keptCount++
		} else {
			res.dropKeys = append(res.dropKeys, key)
		}
	case "content_item_metadata":
		if ok, rw := rectifyPassthroughMetadata(v, rect, responsesLite, emptyMsgContent); ok {
			res.keptCount++
			res.rewrittenMetas = rw
		} else {
			res.dropKeys = append(res.dropKeys, key)
			res.invalidKindsOrMeta = res.invalidKindsOrMeta || (responsesLite && !emptyMsgContent)
		}
	case "tool_calls_complete":
		if v.Type == gjson.True || v.Type == gjson.False {
			res.keptCount++
		} else {
			res.dropKeys = append(res.dropKeys, key)
		}
	default:
		res.dropKeys = append(res.dropKeys, key)
	}
}

func sanitizeExistingPassthrough(
	d *jsonedit.Doc,
	item, pt gjson.Result,
	idx int,
	finalItemID, effTurnID string,
	ids TurnIdentity,
	allowCustomBase, responsesLite bool,
	mappableCallIDs map[string]bool,
	rect contentRectifyResult,
) {
	emptyMsgContent := rect.hasContentParts && rect.finalContentLen == 0
	scan := scanExistingPassthroughFields(item, pt, rect, ids.NowMs, allowCustomBase, responsesLite, emptyMsgContent)

	var reclassifyKinds []string
	var reclassifyMetas []json.RawMessage
	reclassifyMsg := false
	if ids.ForceSalted || scan.invalidKindsOrMeta {
		reclassifyKinds, reclassifyMetas, reclassifyMsg = classifyRectifiedForceSaltedParts(item, rect.removedContentIdxs, responsesLite, allowCustomBase)
	}
	stampMissingTurn := !scan.hasTurnKey && effTurnID != "" && itemSupportsReplayTurnPassthrough(item)
	if scan.keptCount == 0 && !reclassifyMsg && !stampMissingTurn {
		d.Object(item).Delete("internal_chat_message_metadata_passthrough")
		return
	}
	ptObj := d.Object(pt)
	for _, dk := range scan.dropKeys {
		ptObj.Delete(dk)
	}
	if stampMissingTurn {
		ptObj.Set("turn_id", []byte(strconv.Quote(effTurnID)))
	}
	if reclassifyMsg {
		ptObj.Set("content_item_kinds", marshalJSONNoEscape(reclassifyKinds))
		if responsesLite && len(reclassifyMetas) > 0 && !emptyMsgContent {
			ptObj.Set("content_item_metadata", marshalJSONNoEscape(reclassifyMetas))
		} else {
			ptObj.Delete("content_item_metadata")
		}
	} else {
		applyPassthroughRectifiedSlices(ptObj, scan.rewrittenKinds, scan.rewrittenMetas)
	}
	applyPassthroughCreateTimeFix(ptObj, finalItemID, ids, idx, scan.fixCreateTime, scan.clampCreateToNow)
	rewritePassthroughIDs(d, pt, ptObj, ids, mappableCallIDs)
}

func applyPassthroughCreateTimeFix(ptObj jsonedit.Object, finalItemID string, ids TurnIdentity, idx int, fix, clampNow bool) {
	if clampNow {
		ptObj.Set("create_time", []byte(formatUnixMillisAsFloatSec(ids.NowMs)))
		return
	}
	if !fix {
		return
	}
	itemTsMs := itemTimestampMs(finalItemID, ids, idx)
	if itemTsMs <= 0 {
		if ids.NowMs >= minPlausibleUUIDv7Ms {
			itemTsMs = ids.NowMs
		} else {
			itemTsMs = fallbackEpoch2026Ms
		}
	}
	if ids.NowMs >= minPlausibleUUIDv7Ms && itemTsMs > ids.NowMs {
		itemTsMs = ids.NowMs
	}
	ptObj.Set("create_time", []byte(formatUnixMillisAsFloatSec(itemTsMs)))
}

func rewritePassthroughExecutedToolCall(d *jsonedit.Doc, tc gjson.Result, ids TurnIdentity) {
	if !tc.IsObject() {
		return
	}
	tc.ForEach(func(k, v gjson.Result) bool {
		if (k.Str != "call_id" && k.Str != "id") || v.Type != gjson.String {
			return true
		}
		raw := strings.TrimSpace(v.Str)
		if raw == "" {
			return true
		}
		if mapped := saltedHistoricalCallID(raw, ids); v.Str != mapped {
			d.Replace(v, []byte(strconv.Quote(mapped)))
		}
		return true
	})
}

func rewritePassthroughIDs(
	d *jsonedit.Doc,
	pt gjson.Result,
	ptObj jsonedit.Object,
	ids TurnIdentity,
	mappableCallIDs map[string]bool,
) {
	if ptTurn := pt.Get("turn_id"); ptTurn.Type == gjson.String {
		if rawTurn := strings.TrimSpace(ptTurn.Str); rawTurn != "" {
			if mappedTurn := mapPassthroughTurnID(rawTurn, ids); mappedTurn != ptTurn.Str {
				ptObj.Set("turn_id", []byte(strconv.Quote(mappedTurn)))
			}
		}
	}
	if ptCell := pt.Get("cell_id"); ptCell.Type == gjson.String {
		if rawCell := strings.TrimSpace(ptCell.Str); rawCell != "" && (ids.ForceSalted || mappableCallIDs[rawCell]) {
			if mappedCell := saltedHistoricalCallID(rawCell, ids); mappedCell != ptCell.Str {
				ptObj.Set("cell_id", []byte(strconv.Quote(mappedCell)))
			}
		}
	}
	if etc := pt.Get("executed_tool_calls"); etc.IsArray() {
		jsonedit.EachElement(etc, func(tc gjson.Result) {
			if ids.ForceSalted || executedToolCallNeedsMapping(tc, mappableCallIDs) {
				rewritePassthroughExecutedToolCall(d, tc, ids)
			}
		})
	}
}

func executedToolCallNeedsMapping(tc gjson.Result, mappableCallIDs map[string]bool) bool {
	if !tc.IsObject() || len(mappableCallIDs) == 0 {
		return false
	}
	cid := strings.TrimSpace(tc.Get("call_id").Str)
	return cid != "" && mappableCallIDs[cid]
}

func mapPassthroughTurnID(rawTurn string, ids TurnIdentity) string {
	if len(ids.TurnIDMap) > 0 {
		if mapped, ok := ids.TurnIDMap[rawTurn]; ok && strings.TrimSpace(mapped) != "" {
			return strings.TrimSpace(mapped)
		}
		if mapped, ok := ids.TurnIDMap[strings.ToLower(strings.TrimSpace(rawTurn))]; ok && strings.TrimSpace(mapped) != "" {
			return strings.TrimSpace(mapped)
		}
	}
	resolved := ResolveEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, rawTurn, 0, ids.NowMs, ids.ForceSalted)
	return clampItemUUIDv7ToThread(resolved, ids)
}

func itemTimestampMs(finalItemID string, ids TurnIdentity, idx int) int64 {
	if _, uuidPart, ok := splitClientItemID(finalItemID); ok {
		if ms, valid := codexprim.ExtractUUIDv7UnixMs(uuidPart); valid && isPlausibleTimestampMs(ms, ids.NowMs) {
			if ids.NowMs >= minPlausibleUUIDv7Ms && ms > ids.NowMs {
				return ids.NowMs
			}
			return ms
		}
	}
	return threadItemTimestampMs(ids, idx)
}

func formatUnixMillisAsFloatSec(tsMs int64) string {
	if tsMs <= 0 {
		return "0.0"
	}
	sec := tsMs / 1000
	rem := tsMs % 1000
	if rem == 0 {
		return strconv.FormatInt(sec, 10) + ".0"
	}
	frac := strings.TrimRight(fmt.Sprintf("%03d", rem), "0")
	return strconv.FormatInt(sec, 10) + "." + frac
}

func marshalMessagePassthroughJSON(
	effTurnID string,
	itemTsMs int64,
	includeTurnAndTime bool,
	kinds []string,
	metas []json.RawMessage,
	responsesLite bool,
) []byte {
	var buf bytes.Buffer
	buf.Grow(160)
	buf.WriteByte('{')
	needComma := false
	if includeTurnAndTime {
		if effTurnID != "" {
			buf.WriteString(`"turn_id":`)
			buf.WriteString(strconv.Quote(effTurnID))
			needComma = true
		}
		if needComma {
			buf.WriteByte(',')
		}
		buf.WriteString(`"create_time":`)
		buf.WriteString(formatUnixMillisAsFloatSec(itemTsMs))
		needComma = true
	}
	if needComma {
		buf.WriteByte(',')
	}
	buf.WriteString(`"content_item_kinds":`)
	buf.Write(marshalJSONNoEscape(kinds))
	if responsesLite && len(metas) > 0 {
		buf.WriteString(`,"content_item_metadata":`)
		buf.Write(marshalJSONNoEscape(metas))
	}
	buf.WriteByte('}')
	return buf.Bytes()
}
