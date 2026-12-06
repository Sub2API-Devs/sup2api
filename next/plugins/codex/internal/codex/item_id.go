package codex

import (
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

const maxResponsesItemIDLen = 64

// rewriteInputItemID normalizes `input[i].id` (and strips stray `call_id` on
// non-tool items) for both client-allocated items and replayed server items:
//   - Client-allocated items (`user`/`developer`/`system` messages without
//     `encrypted_content`, `additional_tools`, `configuration_update`):
//     missing or null `id` receives a deterministic official ID; valid
//     `<prefix><uuid>` is salted per account; non-standard IDs (e.g.
//     `item_fake_ttft_*`, `chatcmpl-*`, wrong prefix, non-UUID) are
//     deterministically hashed under the account's fixed salt into the
//     item's official prefix (`msg_input_<uuidv7>`, `msg_<uuidv5>`,
//     `at_<uuidv5>`, `cu_<uuidv7>`).
//   - Server/replay items (`assistant` messages, `reasoning`, `function_call`,
//     `custom_tool_call`, `web_search_call`, etc.):
//   - On `reasoning` items, outer `id` is always stripped because `store: false`
//     never looks up server-stored `rs_*` items and OpenAI recovers the
//     authoritative `item_id` directly from inside the Fernet `encrypted_content`
//     token (keeping outer `id` only triggers `400 invalid_encrypted_content`
//     when a downstream relay rewrites or mismatches `rs_*` IDs); foreign or
//     malformed `encrypted_content` is also stripped while ensuring `summary`
//     is a valid JSON array.
//   - On other server items, valid official IDs are kept untouched while
//     fabricated, wrong-prefix, or overlong (`> 64`) IDs are stripped.
func rewriteInputItemID(d *jsonedit.Doc, src []byte, item gjson.Result, idx int, ids turnIdentity) {
	if !item.IsObject() {
		return
	}
	if ptTurn := item.Get("internal_chat_message_metadata_passthrough.turn_id"); ptTurn.Type == gjson.String {
		if rawTurn := strings.TrimSpace(ptTurn.Str); rawTurn != "" {
			saltedTurn := saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, rawTurn, 0, ids.NowMs)
			d.Replace(ptTurn, []byte(strconv.Quote(saltedTurn)))
		}
	}
	if shouldStripNonPairCallID(item) && item.Get("call_id").Exists() {
		d.Object(item).Delete("call_id")
	}
	if !isClientAllocatedInputItem(item) {
		sanitizeReplayItem(d, item)
		return
	}

	idRes := item.Get("id")
	if !idRes.Exists() || idRes.Type == gjson.Null {
		if genID := defaultClientItemID(src, item, idx, ids); genID != "" {
			d.Object(item).Set("id", []byte(strconv.Quote(genID)))
		}
		return
	}
	if idRes.Type != gjson.String {
		if genID := defaultClientItemID(src, item, idx, ids); genID != "" {
			d.Replace(idRes, []byte(strconv.Quote(genID)))
		} else {
			d.Object(item).Delete("id")
		}
		return
	}

	rawID := strings.TrimSpace(idRes.Str)
	if rawID == "" {
		if genID := defaultClientItemID(src, item, idx, ids); genID != "" {
			d.Replace(idRes, []byte(strconv.Quote(genID)))
		} else {
			d.Object(item).Delete("id")
		}
		return
	}

	if prefix, uuidPart, ver, ok := matchOfficialClientItemID(item, rawID); ok {
		var newUUID string
		switch ver {
		case 5:
			newUUID = recomputeClientItemUUIDv5(prefix, uuidPart, item, ids)
		case 7:
			newUUID = saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, uuidPart, 0, ids.NowMs)
		case 4:
			newUUID = saltedUUIDv4(ids.Salt, ids.ApiKeyID, "item", uuidPart)
		}
		if newUUID != "" {
			d.Replace(idRes, []byte(strconv.Quote(prefix+newUUID)))
			return
		}
	}

	if mappedID := saltedNonStandardClientItemID(item, rawID, ids); mappedID != "" {
		d.Replace(idRes, []byte(strconv.Quote(mappedID)))
	}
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
	case "configuration_update":
		if p != "cu_" {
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

func saltedNonStandardClientItemID(item gjson.Result, rawID string, ids turnIdentity) string {
	typ := item.Get("type").Str
	if pfx := toolOutputItemPrefix(typ); pfx != "" {
		return pfx + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, pfx+"id:"+rawID, 0, ids.NowMs)
	}
	switch typ {
	case "additional_tools":
		return "at_" + saltedUUIDv5(ids.Salt, ids.ApiKeyID, "at_id:"+rawID)
	case "configuration_update":
		return "cu_" + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, "cu_id:"+rawID, 0, ids.NowMs)
	case "", "message":
		switch item.Get("role").Str {
		case "developer", "system":
			return "msg_" + saltedUUIDv5(ids.Salt, ids.ApiKeyID, "msg_dev_id:"+rawID)
		case "user":
			return "msg_input_" + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, "msg_input_id:"+rawID, 0, ids.NowMs)
		}
	}
	return ""
}

func sanitizeReplayItem(d *jsonedit.Doc, item gjson.Result) {
	if strings.TrimSpace(item.Get("type").Str) == "reasoning" {
		sanitizeReasoningReplayItem(d, item)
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

func sanitizeReasoningReplayItem(d *jsonedit.Doc, item gjson.Result) {
	obj := d.Object(item)
	if item.Get("id").Exists() {
		obj.Delete("id")
	}
	if enc := item.Get("encrypted_content"); enc.Exists() {
		if enc.Type != gjson.String || !isValidOpenAIEncryptedContent(strings.TrimSpace(enc.Str)) {
			obj.Delete("encrypted_content")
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
		"mcp_tool_call",
		"function_call_output",
		"custom_tool_call_output",
		"mcp_tool_call_output",
		"local_shell_call_output":
		return !strings.HasPrefix(id, "fc")
	case "custom_tool_call":
		return !strings.HasPrefix(id, "ctc")
	case "tool_search_call", "tool_search_output":
		return !strings.HasPrefix(id, "tsc")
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
