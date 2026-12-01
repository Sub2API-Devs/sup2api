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
//     `custom_tool_call`, `web_search_call`, etc.): valid official IDs are
//     kept untouched, while fabricated, wrong-prefix, unencrypted `rs_*`, or
//     overlong (`> 64`) IDs are stripped so `store: false` requests never 400
//     or 404 upstream.
func rewriteInputItemID(d *jsonedit.Doc, src []byte, item gjson.Result, idx int, ids turnIdentity) {
	if !item.IsObject() {
		return
	}
	if shouldStripNonPairCallID(item) && item.Get("call_id").Exists() {
		d.Object(item).Delete("call_id")
	}
	if !isClientAllocatedInputItem(item) {
		sanitizeReplayItemID(d, item)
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
	switch item.Get("type").Str {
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
	switch item.Get("type").Str {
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

func sanitizeReplayItemID(d *jsonedit.Doc, item gjson.Result) {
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

func shouldStripReplayItemID(item gjson.Result, id string) bool {
	if id == "" || len(id) > maxResponsesItemIDLen {
		return true
	}
	typ := strings.TrimSpace(item.Get("type").Str)
	switch typ {
	case "", "message":
		return !strings.HasPrefix(id, "msg")
	case "reasoning":
		if !strings.HasPrefix(id, "rs") {
			return true
		}
		enc := item.Get("encrypted_content")
		if !enc.Exists() || enc.Type == gjson.Null {
			return true
		}
		if enc.Type == gjson.String && strings.TrimSpace(enc.Str) == "" {
			return true
		}
		return false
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
