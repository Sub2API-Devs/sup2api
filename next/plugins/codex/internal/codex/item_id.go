package codex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

const maxResponsesItemIDLen = 64

var (
	provenanceUserJSON     = json.RawMessage(`{"provenance":{"type":"user"}}`)
	provenanceHarnessJSON  = json.RawMessage(`{"provenance":{"type":"harness","hook":false}}`)
	provenanceAgentsMDJSON = json.RawMessage(`{"provenance":{"type":"agents_md"}}`)
	provenanceDevJSON      = json.RawMessage(`{"provenance":{"type":"developer_instructions","from_additional_requirements":false}}`)
)

// rewriteInputItemID normalizes `input[i].id` (and strips stray `call_id` on
// non-tool items) for both client-allocated items and replayed server items,
// returning the resolved outbound item ID for client-allocated items:
//   - Client-allocated items (`user`/`developer`/`system` messages without
//     `encrypted_content`, tool outputs, `additional_tools`, `configuration_update`):
//     missing or null `id` receives a deterministic official ID; valid canonical
//     UUIDv7 client IDs (`msg_input_<uuidv7>`, `fco_<uuidv7>`, `ctco_<uuidv7>`,
//     `mtco_<uuidv7>`, `lsco_<uuidv7>`, `tso_<uuidv7>`, `cu_<uuidv7>`, etc.) are
//     preserved verbatim on the same account (`!ids.ForceSalted`) and salted on
//     cross-account failover (`ids.ForceSalted`); `msg_<uuidv5>` and `at_<uuidv5>`
//     are computed against the final outbound `ids.ThreadID`; non-standard IDs
//     are deterministically hashed under the account's fixed salt.
//   - Server/replay items (`assistant` messages, `reasoning`, `function_call`,
//     `custom_tool_call`, `web_search_call`, etc.):
//   - On `reasoning` items, outer `id` is stripped, foreign/malformed
//     `encrypted_content` is stripped (with optional `ids.BackfillReasoning`
//     recovery), and `summary` is guaranteed to be a JSON array.
//   - On other server items, valid official IDs are kept untouched while
//     fabricated, wrong-prefix, or overlong (`> 64`) IDs are stripped.
func rewriteInputItemID(d *jsonedit.Doc, src []byte, item gjson.Result, idx int, ids turnIdentity) string {
	if !item.IsObject() {
		return ""
	}
	if shouldStripNonPairCallID(item) && item.Get("call_id").Exists() {
		d.Object(item).Delete("call_id")
	}
	if !isClientAllocatedInputItem(item) {
		sanitizeReplayItem(d, item, idx, ids.BackfillReasoning)
		return ""
	}
	if strings.TrimSpace(item.Get("type").Str) == "configuration_update" {
		// ResponseItem::ConfigurationUpdate (protocol/src/models.rs:1415) carries no id field.
		if item.Get("id").Exists() {
			d.Object(item).Delete("id")
		}
		return ""
	}

	idRes := item.Get("id")
	if !idRes.Exists() || idRes.Type == gjson.Null {
		genID := defaultClientItemID(src, item, idx, ids)
		if genID != "" {
			d.Object(item).Set("id", []byte(strconv.Quote(genID)))
		}
		return genID
	}
	if idRes.Type != gjson.String {
		genID := defaultClientItemID(src, item, idx, ids)
		if genID != "" {
			d.Replace(idRes, []byte(strconv.Quote(genID)))
		} else {
			d.Object(item).Delete("id")
		}
		return genID
	}

	rawID := strings.TrimSpace(idRes.Str)
	if rawID == "" {
		genID := defaultClientItemID(src, item, idx, ids)
		if genID != "" {
			d.Replace(idRes, []byte(strconv.Quote(genID)))
		} else {
			d.Object(item).Delete("id")
		}
		return genID
	}

	if prefix, uuidPart, ver, ok := matchOfficialClientItemID(item, rawID); ok {
		var newUUID string
		switch ver {
		case 5:
			newUUID = recomputeClientItemUUIDv5(prefix, uuidPart, item, ids)
		case 7:
			newUUID = resolveEntityUUIDv7(ids.Salt, ids.ApiKeyID, uuidPart, 0, ids.NowMs, ids.ForceSalted)
			newUUID = clampItemUUIDv7ToThread(newUUID, ids)
		case 4:
			newUUID = saltedUUIDv4(ids.Salt, ids.ApiKeyID, "item", uuidPart)
		}
		if newUUID != "" {
			finalID := prefix + newUUID
			if idRes.Str != finalID {
				d.Replace(idRes, []byte(strconv.Quote(finalID)))
			}
			return finalID
		}
	}

	if mappedID := saltedNonStandardClientItemID(item, rawID, idx, ids); mappedID != "" {
		d.Replace(idRes, []byte(strconv.Quote(mappedID)))
		return mappedID
	}
	return rawID
}

// rewriteInputPassthrough calibrates or synthesizes
// `input[i].internal_chat_message_metadata_passthrough` in place with zero
// duplicate keys (`codex-rs` `0.179.0` `models.rs:1081-1143`, `client.rs:1426-1431`):
//   - Case A (`passthrough` object already exists): preserves distinct historical
//     `turn_id` values (keeping valid UUIDv7 verbatim when `!ids.ForceSalted`, or
//     mapping via `ids.TurnIDMap` / `resolveEntityUUIDv7` on failover / non-UUIDv7),
//     and deletes `content_item_metadata` when `!responsesLite`.
//   - Case B (`passthrough` missing on client-authored tool outputs, `user`, or
//     `developer`/`system` messages; never added to `additional_tools`,
//     `configuration_update`, `compaction_trigger`, or server replay items):
//     synthesizes a single deterministic `passthrough` object via `jsonedit`.
func rewriteInputPassthrough(
	d *jsonedit.Doc,
	item gjson.Result,
	idx int,
	finalItemID, effTurnID string,
	ids turnIdentity,
	responsesLite bool,
) {
	if !item.IsObject() {
		return
	}
	pt := item.Get("internal_chat_message_metadata_passthrough")
	if pt.Exists() && pt.IsObject() {
		sanitizeExistingPassthrough(d, item, pt, idx, finalItemID, ids, responsesLite)
		return
	}

	if !isClientAllocatedInputItem(item) {
		if pt.Exists() {
			d.Object(item).Delete("internal_chat_message_metadata_passthrough")
		}
		return
	}

	typ := strings.TrimSpace(item.Get("type").Str)
	if typ == "additional_tools" || typ == "configuration_update" || typ == "compaction_trigger" {
		if pt.Exists() {
			d.Object(item).Delete("internal_chat_message_metadata_passthrough")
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
		rawPT := buildUserMessagePassthroughJSON(item.Get("content"), effTurnID, itemTsMs, responsesLite)
		d.Object(item).Set("internal_chat_message_metadata_passthrough", rawPT)
	case "developer", "system":
		rawPT := buildDeveloperMessagePassthroughJSON(item.Get("content"), effTurnID, itemTsMs, responsesLite)
		d.Object(item).Set("internal_chat_message_metadata_passthrough", rawPT)
	}
}

func sanitizeExistingPassthrough(
	d *jsonedit.Doc,
	item, pt gjson.Result,
	idx int,
	finalItemID string,
	ids turnIdentity,
	responsesLite bool,
) {
	var dropKeys []string
	keptCount := 0
	fixCreateTime := false

	pt.ForEach(func(k, v gjson.Result) bool {
		switch k.Str {
		case "turn_id":
			if v.Type == gjson.String && strings.TrimSpace(v.Str) != "" {
				keptCount++
			} else {
				dropKeys = append(dropKeys, k.Str)
			}
		case "create_time":
			keptCount++
			if v.Type != gjson.Number || !(v.Float() > 0) || math.IsNaN(v.Float()) || math.IsInf(v.Float(), 0) {
				fixCreateTime = true
			}
		case "content_item_kinds":
			if v.IsArray() {
				keptCount++
			} else {
				dropKeys = append(dropKeys, k.Str)
			}
		case "content_item_metadata":
			if responsesLite && v.IsArray() {
				keptCount++
			} else {
				dropKeys = append(dropKeys, k.Str)
			}
		default:
			dropKeys = append(dropKeys, k.Str)
		}
		return true
	})

	if keptCount == 0 {
		d.Object(item).Delete("internal_chat_message_metadata_passthrough")
		return
	}
	ptObj := d.Object(pt)
	for _, dk := range dropKeys {
		ptObj.Delete(dk)
	}
	if fixCreateTime {
		itemTsMs := itemTimestampMs(finalItemID, ids, idx)
		if itemTsMs <= 0 {
			if ids.NowMs >= minPlausibleUUIDv7Ms {
				itemTsMs = ids.NowMs
			} else {
				itemTsMs = fallbackEpoch2026Ms
			}
		}
		ptObj.Set("create_time", []byte(formatUnixMillisAsFloatSec(itemTsMs)))
	}
	if ptTurn := pt.Get("turn_id"); ptTurn.Type == gjson.String {
		if rawTurn := strings.TrimSpace(ptTurn.Str); rawTurn != "" {
			mappedTurn := mapPassthroughTurnID(rawTurn, ids)
			if mappedTurn != ptTurn.Str {
				ptObj.Set("turn_id", []byte(strconv.Quote(mappedTurn)))
			}
		}
	}
}

func clampItemUUIDv7ToThread(uuidStr string, ids turnIdentity) string {
	b, ver, ok := parseUUIDBytes(uuidStr)
	if !ok || ver != 7 {
		return uuidStr
	}
	pThr, vThr, okThr := parseUUIDBytes(ids.ThreadID)
	if !okThr || vThr != 7 {
		return uuidStr
	}
	thrTs := extractUUIDv7TimestampMs(pThr)
	curTs := extractUUIDv7TimestampMs(b)
	if thrTs >= minPlausibleUUIDv7Ms && curTs < thrTs {
		target := thrTs + 1
		if ids.TurnTimestampMs >= thrTs && target > ids.TurnTimestampMs {
			target = thrTs
		}
		putUUIDv7TimestampMs(&b, target)
		return formatUUIDBytes(b)
	}
	return uuidStr
}

func mapPassthroughTurnID(rawTurn string, ids turnIdentity) string {
	if len(ids.TurnIDMap) > 0 {
		if mapped, ok := ids.TurnIDMap[rawTurn]; ok && strings.TrimSpace(mapped) != "" {
			return strings.TrimSpace(mapped)
		}
		if mapped, ok := ids.TurnIDMap[strings.ToLower(strings.TrimSpace(rawTurn))]; ok && strings.TrimSpace(mapped) != "" {
			return strings.TrimSpace(mapped)
		}
	}
	resolved := resolveEntityUUIDv7(ids.Salt, ids.ApiKeyID, rawTurn, 0, ids.NowMs, ids.ForceSalted)
	return clampItemUUIDv7ToThread(resolved, ids)
}

func itemTimestampMs(finalItemID string, ids turnIdentity, idx int) int64 {
	if _, uuidPart, ok := splitClientItemID(finalItemID); ok {
		if b, ver, valid := parseUUIDBytes(uuidPart); valid && ver == 7 {
			if ms := extractUUIDv7TimestampMs(b); isPlausibleTimestampMs(ms, ids.NowMs) {
				return ms
			}
		}
	}
	return threadItemTimestampMs(ids, idx)
}

// formatUnixMillisAsFloatSec formats a Unix millisecond timestamp as an exact
// decimal fractional-seconds JSON number (e.g. `1796190000000` -> `1796190000.0`,
// `1796190000120` -> `1796190000.12`).
func formatUnixMillisAsFloatSec(tsMs int64) string {
	if tsMs <= 0 {
		return "0.0"
	}
	sec := tsMs / 1000
	rem := tsMs % 1000
	if rem == 0 {
		return strconv.FormatInt(sec, 10) + ".0"
	}
	frac := fmt.Sprintf("%03d", rem)
	frac = strings.TrimRight(frac, "0")
	return strconv.FormatInt(sec, 10) + "." + frac
}

func buildToolOutputPassthroughJSON(effTurnID string, itemTsMs int64) []byte {
	var buf bytes.Buffer
	buf.Grow(96)
	buf.WriteByte('{')
	if effTurnID != "" {
		buf.WriteString(`"turn_id":`)
		buf.WriteString(strconv.Quote(effTurnID))
		buf.WriteByte(',')
	}
	buf.WriteString(`"create_time":`)
	buf.WriteString(formatUnixMillisAsFloatSec(itemTsMs))
	buf.WriteByte('}')
	return buf.Bytes()
}

func buildUserMessagePassthroughJSON(content gjson.Result, effTurnID string, itemTsMs int64, responsesLite bool) []byte {
	kinds, metas := classifyUserContentParts(content, responsesLite)
	return marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, kinds, metas, responsesLite)
}

func buildDeveloperMessagePassthroughJSON(content gjson.Result, effTurnID string, itemTsMs int64, responsesLite bool) []byte {
	n := contentPartCount(content)
	if isBaseInstructionsContent(content) {
		kinds := repeatString("model.base_instructions", n)
		var metas []json.RawMessage
		if responsesLite {
			metas = repeatRawJSON(provenanceHarnessJSON, n)
		}
		return marshalMessagePassthroughJSON("", 0, false, kinds, metas, responsesLite)
	}
	kinds := repeatString("generic.developer_instructions", n)
	var metas []json.RawMessage
	if responsesLite {
		metas = repeatRawJSON(provenanceDevJSON, n)
	}
	return marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, kinds, metas, responsesLite)
}

func buildDeveloperTextPassthroughJSON(text, effTurnID string, itemTsMs int64, responsesLite bool) []byte {
	if strings.HasPrefix(trimLeadingASCIIWhitespace(text), "You are Codex") {
		kinds := []string{"model.base_instructions"}
		var metas []json.RawMessage
		if responsesLite {
			metas = []json.RawMessage{provenanceHarnessJSON}
		}
		return marshalMessagePassthroughJSON("", 0, false, kinds, metas, responsesLite)
	}
	kinds := []string{"generic.developer_instructions"}
	var metas []json.RawMessage
	if responsesLite {
		metas = []json.RawMessage{provenanceDevJSON}
	}
	return marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, kinds, metas, responsesLite)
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
	if responsesLite {
		buf.WriteString(`,"content_item_metadata":`)
		buf.Write(marshalJSONNoEscape(metas))
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

func classifyUserTextKindAndMeta(text string) (string, json.RawMessage) {
	trimmed := trimLeadingASCIIWhitespace(text)
	switch {
	case strings.HasPrefix(trimmed, envContextMarker):
		return "environments.environment_context", provenanceHarnessJSON
	case strings.HasPrefix(trimmed, timeReminderMarker):
		return "current_time.reminder", provenanceHarnessJSON
	case strings.HasPrefix(trimmed, turnAbortedMarker):
		return "generic.turn_aborted", provenanceHarnessJSON
	case strings.HasPrefix(trimmed, agentsMDHeaderMarker),
		strings.HasPrefix(trimmed, instructionsOpenMarker):
		return "agents_md.instructions", provenanceAgentsMDJSON
	case len(trimmed) <= maxPromptScanItemSample && isSyntheticUserContextText(trimmed):
		return "environments.environment_context", provenanceHarnessJSON
	default:
		return "user.text", provenanceUserJSON
	}
}

func classifyUserContentParts(content gjson.Result, includeMeta bool) ([]string, []json.RawMessage) {
	switch {
	case content.Type == gjson.String:
		k, m := classifyUserTextKindAndMeta(content.Str)
		if includeMeta {
			return []string{k}, []json.RawMessage{m}
		}
		return []string{k}, nil
	case content.IsArray():
		kinds := make([]string, 0, 1)
		var metas []json.RawMessage
		if includeMeta {
			metas = make([]json.RawMessage, 0, 1)
		}
		content.ForEach(func(_, part gjson.Result) bool {
			var k string
			var m json.RawMessage
			switch part.Get("type").Str {
			case "input_image":
				k, m = "user.image", provenanceUserJSON
			case "input_audio":
				k, m = "user.audio", provenanceUserJSON
			default:
				k, m = classifyUserTextKindAndMeta(part.Get("text").Str)
			}
			kinds = append(kinds, k)
			if includeMeta {
				metas = append(metas, m)
			}
			return true
		})
		return kinds, metas
	default:
		if includeMeta {
			return []string{}, []json.RawMessage{}
		}
		return []string{}, nil
	}
}

func contentPartCount(content gjson.Result) int {
	switch {
	case content.Type == gjson.String:
		return 1
	case content.IsArray():
		n := 0
		content.ForEach(func(_, _ gjson.Result) bool {
			n++
			return true
		})
		return n
	default:
		return 0
	}
}

func isBaseInstructionsContent(content gjson.Result) bool {
	if content.Type == gjson.String {
		return strings.HasPrefix(trimLeadingASCIIWhitespace(content.Str), "You are Codex")
	}
	return strings.HasPrefix(trimLeadingASCIIWhitespace(sampleMessageText(content)), "You are Codex")
}

func trimLeadingASCIIWhitespace(s string) string {
	i := 0
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return s[i:]
		}
	}
	return ""
}

func repeatString(val string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = val
	}
	return out
}

func repeatRawJSON(val json.RawMessage, n int) []json.RawMessage {
	out := make([]json.RawMessage, n)
	for i := range out {
		out[i] = val
	}
	return out
}

func matchOfficialClientItemID(item gjson.Result, raw string) (prefix, uuidPart string, ver byte, ok bool) {
	p, rest, matched := splitClientItemID(raw)
	if !matched {
		return "", "", 0, false
	}
	_, v, validUUID := parseUUIDBytes(rest)
	if !validUUID || (v != 4 && v != 5 && v != 7) {
		return "", "", 0, false
	}
	typ := item.Get("type").Str
	if wantPfx := toolOutputItemPrefix(typ); wantPfx != "" {
		if p != wantPfx {
			return "", "", 0, false
		}
		return p, rest, v, true
	}
	switch typ {
	case "additional_tools":
		if p != "at_" {
			return "", "", 0, false
		}
	case "", "message":
		switch item.Get("role").Str {
		case "developer", "system":
			if p != "msg_" {
				return "", "", 0, false
			}
		case "user":
			if p != "msg_input_" && p != "msg_" {
				return "", "", 0, false
			}
		default:
			return "", "", 0, false
		}
	default:
		return "", "", 0, false
	}
	return p, rest, v, true
}

func saltedNonStandardClientItemID(item gjson.Result, rawID string, idx int, ids turnIdentity) string {
	typ := item.Get("type").Str
	itemTs := threadItemTimestampMs(ids, idx)
	if pfx := toolOutputItemPrefix(typ); pfx != "" {
		return pfx + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, pfx+"id:"+rawID, itemTs, ids.NowMs)
	}
	switch typ {
	case "additional_tools":
		return "at_" + saltedUUIDv5(ids.Salt, ids.ApiKeyID, "at_id:"+rawID)
	case "", "message":
		switch item.Get("role").Str {
		case "developer", "system":
			return "msg_" + saltedUUIDv5(ids.Salt, ids.ApiKeyID, "msg_dev_id:"+rawID)
		case "user":
			return "msg_input_" + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, "msg_input_id:"+rawID, itemTs, ids.NowMs)
		}
	}
	return ""
}

func sanitizeReplayItem(d *jsonedit.Doc, item gjson.Result, idx int, backfill func(item gjson.Result, idx int) string) {
	if strings.TrimSpace(item.Get("type").Str) == "reasoning" {
		sanitizeReasoningReplayItem(d, item, idx, backfill)
		return
	}
	idRes := item.Get("id")
	if !idRes.Exists() {
		return
	}
	if idRes.Type != gjson.String {
		d.Object(item).Delete("id")
		return
	}
	if shouldStripReplayItemID(item, strings.TrimSpace(idRes.Str)) {
		d.Object(item).Delete("id")
	}
}

func sanitizeReasoningReplayItem(d *jsonedit.Doc, item gjson.Result, idx int, backfill func(item gjson.Result, idx int) string) {
	obj := d.Object(item)
	if item.Get("id").Exists() {
		obj.Delete("id")
	}
	hasValidEnc := false
	if enc := item.Get("encrypted_content"); enc.Exists() {
		if enc.Type == gjson.String && isValidOpenAIEncryptedContent(strings.TrimSpace(enc.Str)) {
			hasValidEnc = true
		} else {
			obj.Delete("encrypted_content")
		}
	}
	if !hasValidEnc && backfill != nil {
		if filled := strings.TrimSpace(backfill(item, idx)); isValidOpenAIEncryptedContent(filled) {
			obj.Set("encrypted_content", []byte(strconv.Quote(filled)))
		}
	}
	if sum := item.Get("summary"); !sum.IsArray() {
		obj.Set("summary", []byte("[]"))
	}
}

// isValidOpenAIEncryptedContent validates that `s` is an OpenAI Fernet token
// (`0x80` version byte + 64-bit big-endian timestamp -> `"gAAAA..."` base64/base64url),
// filtering out empty strings and foreign provider thinking signatures (e.g.
// Anthropic protobuf `Eqgf...`, `sup2api-anthropic-thinking-v1:...`, or Volcengine blobs).
func isValidOpenAIEncryptedContent(s string) bool {
	if len(s) < 64 || !strings.HasPrefix(s, "gAAAA") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' && c != '+' && c != '/' && c != '=' {
			return false
		}
	}
	return true
}

func shouldStripReplayItemID(item gjson.Result, id string) bool {
	if id == "" || len(id) > maxResponsesItemIDLen {
		return true
	}
	typ := strings.TrimSpace(item.Get("type").Str)
	switch typ {
	case "", "message":
		return !strings.HasPrefix(id, "msg")
	case "reasoning":
		return true
	case "function_call",
		"tool_call",
		"local_shell_call",
		"mcp_tool_call":
		return !strings.HasPrefix(id, "fc") && !strings.HasPrefix(id, "lsc") && !strings.HasPrefix(id, "mtc")
	case "function_call_output":
		return !strings.HasPrefix(id, "fco") && !strings.HasPrefix(id, "fc")
	case "custom_tool_call":
		return !strings.HasPrefix(id, "ctc")
	case "custom_tool_call_output":
		return !strings.HasPrefix(id, "ctco") && !strings.HasPrefix(id, "ctc") && !strings.HasPrefix(id, "fc")
	case "mcp_tool_call_output":
		return !strings.HasPrefix(id, "mtco") && !strings.HasPrefix(id, "mtc") && !strings.HasPrefix(id, "fc")
	case "local_shell_call_output":
		return !strings.HasPrefix(id, "lsco") && !strings.HasPrefix(id, "lsc") && !strings.HasPrefix(id, "fc")
	case "tool_search_call":
		return !strings.HasPrefix(id, "tsc")
	case "tool_search_output":
		return !strings.HasPrefix(id, "tso") && !strings.HasPrefix(id, "tsc")
	case "web_search_call":
		return !strings.HasPrefix(id, "ws")
	case "compaction", "compaction_summary":
		return !strings.HasPrefix(id, "cmp")
	case "image_generation_call":
		return !strings.HasPrefix(id, "ig")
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
